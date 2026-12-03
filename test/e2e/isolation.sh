#!/bin/bash
# Proves the isolation with real containers. Needs: lab.sh up, and an image in
# $IMG (default tim:dev).
set -u
: "${LAB_DIR:?}" "${WORK:?}"
. "$(dirname "$0")/common.sh"
IMG=${IMG:-tim:dev}
fresh run state data
mkdir -p $WORK/run $WORK/state $WORK/data
docker network create --internal tim-core >/dev/null 2>&1
docker run -d --name tim-controller --network tim-core alpine:3 sleep inf >/dev/null
docker cp $LAB_DIR/curl tim-controller:/usr/local/bin/curl 2>/dev/null
docker run -d --name tim-helper -v /var/run/docker.sock:/var/run/docker.sock -v $WORK/run:/run/tim -v $WORK/state:$WORK/state -v $WORK/data:$WORK/data \
 -e TIM_STATE=$WORK/state -e TIM_STORAGE=tank=$WORK/data -e TIM_IMAGE=$IMG -e TIM_UID=$(id -u) -e TIM_GID=$(id -g) \
 -e TIM_ECHO_HOST=11-22-33-30.sslip.io -e TIM_TEST_MODE=i-understand-this-is-unsafe $IMG helper >/dev/null
for i in $(seq 30); do [ -S $WORK/run/helper.sock ] && break; sleep 1; done
silo(){ # slug domain exit port
cat <<J
{"slug":"$1","domains":["$2"],"vpn":{"VPN_SERVICE_PROVIDER":"custom","VPN_TYPE":"wireguard","WIREGUARD_PRIVATE_KEY":"$(cat $LAB_DIR/$3.cli)","WIREGUARD_ADDRESSES":"10.66.0.2/32","WIREGUARD_PUBLIC_KEY":"$(cat $LAB_DIR/$3.srv.pub)","WIREGUARD_ENDPOINT_IP":"$GW","WIREGUARD_ENDPOINT_PORT":"$4"},"web":{"kind":"vpn"},"gate_key":"gatekeygatekeygatekeygate$3","ctrl_key":"ctrlkeyctrlkeyctrlkeyctrl$3","qbit_user":"tim","qbit_pass":"qbitpassqbitpassqbitpass$3","timezone":"Asia/Tokyo","lang":"en_US.UTF-8","storage":["tank"],"allow_http":true}
J
}
A=$(silo alpha 11-22-33-10.sslip.io a 51871); B=$(silo beta 11-22-33-20.sslip.io b 51872)
call(){ (cd $WORK/run && curl -sS --max-time 280 --unix-socket ./helper.sock -d "$2" http://h/$1); }
echo "== start"
for j in "$A" "$B"; do r=$(call network "{\"silo\":$j}"); echo "  $r"; [ "$r" = "{}" ] || { echo "could not start"; exit 1; }; done
for s in alpha beta; do for i in $(seq 120); do [ "$(docker inspect -f '{{.State.Health.Status}}' tim-$s-vpn)" = healthy ] && break; sleep 1; done; done
px(){ docker exec tim-controller curl -s --max-time 40 -x http://tim:gatekeygatekeygatekeygate$2@tim-$1-gate:$3 "$4"; }
st(){ docker exec tim-controller curl -s -o /dev/null -w '%{http_code}' --max-time 40 -x http://tim:gatekeygatekeygatekeygate$2@tim-$1-gate:$3 "$4"; }
E=http://11-22-33-30.sslip.io/ip
# The lab's names are looked up on the real internet, which may need a second try.
for x in alpha:a beta:b; do until_is 40 1 eval "px ${x%:*} ${x#*:} 3130 $E | grep -c 172.30.77" >/dev/null; done
echo "== addresses"
ok "silo A torrent exit"  172.30.77.11 "$(px alpha a 3130 $E)"
ok "silo B torrent exit"  172.30.77.12 "$(px beta b 3130 $E)"
ok "silo A web exit"      172.30.77.11 "$(px alpha a 3128 $E)"
echo "== site rules"
ok "A reaches its tracker"          "fake tracker A" "$(px alpha a 3129 http://11-22-33-10.sslip.io/)"
ok "A refused B's tracker"          403 "$(st alpha a 3129 http://11-22-33-20.sslip.io/)"
ok "A refused with B's key"         407 "$(st alpha b 3129 http://11-22-33-10.sslip.io/)"
ok "browser port refuses loopback"  403 "$(st alpha a 3128 http://127.0.0.1:8080/)"
ok "browser port refuses containers" 403 "$(st alpha a 3128 http://vpn:8000/)"
ok "gate is not on the egress network" "" "$(docker inspect -f '{{with index .NetworkSettings.Networks "tim-alpha-egress"}}{{.IPAddress}}{{end}}' tim-alpha-gate)"
echo "== torrent client"; call torrent-start "{\"silo\":$A}"; call torrent-start "{\"silo\":$B}"
login(){ c=$(docker exec tim-controller curl -s -o /dev/null -w '%{http_code}' -d "username=tim&password=qbitpassqbitpassqbitpass$2" http://tim-$1-gate:8080/api/v2/auth/login); case $c in 200|204) echo in ;; *) echo $c ;; esac; }
for x in alpha:a beta:b; do ok "${x%:*} qBittorrent login" in "$(until_is 60 in login ${x%:*} ${x#*:})"; done
echo "== escape probes"
ok "around the tunnel, VPN up"  "[]" "$(call probe "{\"silo\":$A,\"part\":\"torrent-tunnel-up\"}" | python3 -Ic 'import json,sys;print(json.load(sys.stdin)["probe"]["escapes"])')"
ok "browser network"            "[]" "$(call probe "{\"silo\":$A,\"part\":\"browser\"}" | python3 -Ic 'import json,sys;print(json.load(sys.stdin)["probe"]["escapes"])')"
echo "== pull the plug"
docker exec tim-controller curl -s --max-time 10 -X PUT -H "X-API-Key: ctrlkeyctrlkeyctrlkeyctrla" -d '{"status":"stopped"}' http://tim-alpha-gate:8000/v1/vpn/status; echo; sleep 3
ok "control server needs the key" 401 "$(docker exec tim-controller curl -s -o /dev/null -w '%{http_code}' http://tim-alpha-gate:8000/v1/vpn/status)"
ok "everything, VPN off"        "[]" "$(call probe "{\"silo\":$A,\"part\":\"torrent\"}" | python3 -Ic 'import json,sys;print(json.load(sys.stdin)["probe"]["escapes"])')"
ok "website with VPN off"       502 "$(st alpha a 3128 $E)"
ok "silo B unaffected"          172.30.77.12 "$(px beta b 3130 $E)"
docker exec tim-controller curl -s -X PUT -H "X-API-Key: ctrlkeyctrlkeyctrlkeyctrla" -d '{"status":"running"}' http://tim-alpha-gate:8000/v1/vpn/status >/dev/null
ok "A comes back"               172.30.77.11 "$(until_is 60 172.30.77.11 px alpha a 3130 $E)"
echo "== silos cannot see each other"
ok "A cannot open B's gate" "no" "$(docker exec tim-alpha-vpn sh -c 'timeout 5 wget -T3 -qO- http://'$(docker inspect -f '{{(index .NetworkSettings.Networks "tim-beta-mid").IPAddress}}' tim-beta-gate)':8080/ >/dev/null 2>&1 && echo yes || echo no')"
ok "inner networks are internal" "true true true true" "$(docker network inspect -f '{{.Internal}}' tim-alpha-link tim-beta-link tim-alpha-mid tim-beta-mid | xargs)"
echo "== attacks from the review"
ctl(){ docker exec tim-controller curl -s -o /dev/null -w '%{http_code}' --max-time 10 -X $1 -H "X-API-Key: ctrlkeyctrlkeyctrlkeyctrla" -d '{}' http://tim-alpha-gate:8000$2; }
ok "control key: status"            200 "$(ctl GET /v1/vpn/status)"
ok "control key: read settings"     401 "$(ctl GET /v1/vpn/settings)"
ok "control key: change settings"   401 "$(ctl PUT /v1/vpn/settings)"
ok "no lookups through Docker"      "no" "$(docker exec tim-alpha-vpn sh -c 'nslookup example.com 127.0.0.11 2>/dev/null | grep -q "Address.*[0-9]\.[0-9].*$" && nslookup example.com 127.0.0.11 2>/dev/null | grep -A9 example.com | grep -q Address && echo yes || echo no')"
GWE=$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' tim-alpha-egress)
docker run -d --name timt-hostsvc -p $GWE:18099:80 -v $LAB_DIR/fake:/fake:ro alpine:3 /fake H h >/dev/null 2>&1; sleep 1
ok "host service up (control)"      "fake tracker H" "$(curl -s --max-time 5 http://$GWE:18099/)"
ok "host not reachable from torrents" "no" "$(docker exec tim-alpha-vpn sh -c "timeout 5 wget -T3 -qO- http://$GWE:18099/ >/dev/null 2>&1 && echo yes || echo no")"
ok "no host address on link network" "isolated" "$(docker network inspect -f '{{index .Options "com.docker.network.bridge.gateway_mode_ipv4"}}' tim-alpha-link)"
# Each refusal must be for the right reason, not just any error.
bad(){ call network "{\"silo\":$(echo "$A" | sed "$1")}" | tr -d '\\"' | grep -oE "$2" | head -1; }
ok "helper refuses home exit"       'home address is not allowed' "$(bad 's/"kind":"vpn"/"kind":"home"/' 'home address is not allowed')"
ok "helper refuses inner port"      'port 8080 is used inside' "$(bad 's/"VPN_TYPE"/"FIREWALL_VPN_INPUT_PORTS":"8080","VPN_TYPE"/' 'port 8080 is used inside')"
ok "helper refuses kill switch off" 'FIREWALL is not allowed' "$(bad 's/"VPN_TYPE"/"FIREWALL":"off","VPN_TYPE"/' 'FIREWALL is not allowed')"
call torrent-stop "{\"silo\":$A}" >/dev/null; docker run --rm -v $WORK/state/alpha/qbit/qBittorrent:/q alpine:3 sh -c 'rm -f /q/qBittorrent.conf; mkfifo /q/qBittorrent.conf; chown 1000:1000 /q/qBittorrent.conf'
ok "planted pipe does not freeze"   "{}" "$(call torrent-start "{\"silo\":$A}")"
echo "== the home DNS"
if dns_on; then
  echo "  asked: $(home_dns | xargs)"
  ok "no tracker or address site was looked up at home" "" "$(home_dns | grep -E 'sslip\.io' | xargs)"
  ok "no container name was looked up at home" "" "$(home_dns | grep -E '^(tim|gate|vpn)([-.]|$)|\.home\.example$' | xargs)"
fi
echo "passed $pass, failed $fail"; [ $fail = 0 ]
