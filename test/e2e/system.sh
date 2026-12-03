#!/bin/bash
# The whole program, used only through its web API, with real containers.
# Needs: lab.sh up, and an image in $IMG (default tim:full). Usage:
#   LAB_DIR=... WORK=... ./test/e2e/system.sh
set -u
: "${LAB_DIR:?}" "${WORK:?}"
. "$(dirname "$0")/common.sh"
IMG=${IMG:-tim:full}; U=http://127.0.0.1:18420
fresh run state data ctl out
mkdir -p $WORK/run $WORK/state $WORK/data $WORK/ctl $WORK/out
docker network create --internal -o com.docker.network.bridge.gateway_mode_ipv4=isolated tim-core >/dev/null
docker network create tim-web >/dev/null
RUN="--user $(id -u):$(id -g)"
docker run -d --name tim-helper --network none --cap-drop ALL --cap-add CHOWN --cap-add DAC_OVERRIDE --cap-add FOWNER --read-only \
 -v /var/run/docker.sock:/var/run/docker.sock -v $WORK/run:/run/tim -v $WORK/state:$WORK/state -v $WORK/data:$WORK/data \
 -e TIM_STATE=$WORK/state -e TIM_STORAGE=tank=$WORK/data -e TIM_IMAGE=$IMG -e TIM_UID=$(id -u) -e TIM_GID=$(id -g) \
 -e TIM_ECHO_HOST=11-22-33-30.sslip.io -e TIM_TEST_MODE=i-understand-this-is-unsafe $IMG helper >/dev/null
for i in $(seq 30); do [ -S $WORK/run/helper.sock ] && break; sleep 1; done
docker create --name tim-controller $RUN --cap-drop ALL --read-only --tmpfs /tmp --network tim-web -p 127.0.0.1:18420:8420 \
 -v $WORK/run:/run/tim -v $WORK/ctl:/data -e TIM_HOME_IP=203.0.113.77 -e TIM_TEST_MODE=i-understand-this-is-unsafe $IMG serve >/dev/null
docker network connect --alias tim tim-core tim-controller; docker start tim-controller >/dev/null
for i in $(seq 30); do curl -sf -o /dev/null $U/api/session && break; sleep 1; done
C=$WORK/out/cookies; rm -f $C
api(){ curl -sS --max-time 400 -b $C -c $C -H 'X-TIM: 1' -H 'Content-Type: application/json' -X $1 ${3:+-d "$3"} $U$2; }
code(){ curl -sS --max-time 60 -o /dev/null -w '%{http_code}' -b $C -X $1 ${4:-} ${3:+-d "$3"} $U$2; }
echo "== login"
ok "page is served"           200 "$(curl -s -o /dev/null -w '%{http_code}' $U/)"
ok "not logged in"            401 "$(curl -s -o /dev/null -w '%{http_code}' $U/api/overview)"
ok "first set up"             "{}" "$(api POST /api/setup '{"password":"a long test password"}' | tr -d '[:space:]')"
ok "set up only once"         no "$(rm -f $C.x; curl -s -b $C.x -c $C.x -H 'X-TIM: 1' -d '{"password":"another long password"}' $U/api/setup | grep -q '"error"' && echo no)"
ok "no X-TIM header refused"  403 "$(curl -s -o /dev/null -w '%{http_code}' -b $C -d '{}' $U/api/stop-all)"
echo "== silos"
silo(){ cat <<X
{"slug":"$1","name":"$1","domains":["$2"],"vpn":{"VPN_SERVICE_PROVIDER":"custom","VPN_TYPE":"wireguard","WIREGUARD_PRIVATE_KEY":"$(cat $LAB_DIR/$3.cli)","WIREGUARD_ADDRESSES":"10.66.0.2/32","WIREGUARD_PUBLIC_KEY":"$(cat $LAB_DIR/$3.srv.pub)","WIREGUARD_ENDPOINT_IP":"$GW","WIREGUARD_ENDPOINT_PORT":"$4"},"web":{"kind":"vpn"},"timezone":"Asia/Tokyo","lang":"en_US.UTF-8","storage":["tank"],"rules":{},"indexers":[]}
X
}
ok "make alpha"     alpha "$(api POST /api/silos "$(silo alpha 11-22-33-10.sslip.io a 51871)" | tee $WORK/out/alpha.json | J silo.slug)"
ok "key not shown"  0 "$(grep -cF "$(cat $LAB_DIR/a.cli)" $WORK/out/alpha.json)"
ok "same key refused"    yes "$(api POST /api/silos "$(silo beta 11-22-33-20.sslip.io a 51871)" | grep -q '"error"' && echo yes)"
ok "same domain refused" yes "$(api POST /api/silos "$(silo beta 11-22-33-10.sslip.io b 51872)" | grep -q '"error"' && echo yes)"
ok "make beta"      beta "$(api POST /api/silos "$(silo beta 11-22-33-20.sslip.io b 51872)" | J silo.slug)"
wait_phase(){ for i in $(seq 100); do p=$(api GET /api/silos/$1 | J state.phase); [ "$p" = "$2" ] && break; sleep 3; done; echo "$p"; }
echo "== start"
for s in alpha beta; do api POST /api/silos/$s/start '{}' >$WORK/out/$s.start; done
ok "alpha runs" running "$(wait_phase alpha running)"
ok "beta runs"  running "$(wait_phase beta running)"
ok "alpha client up" true "$(docker inspect -f '{{.State.Running}}' tim-alpha-qbit 2>/dev/null)"
api GET /api/overview > $WORK/out/overview.json
cat > $WORK/out/torrent.py <<'P'
import sys,hashlib
def b(x):
    if isinstance(x,int): return b"i%de"%x
    if isinstance(x,str): x=x.encode()
    if isinstance(x,bytes): return b"%d:"%len(x)+x
    if isinstance(x,list): return b"l"+b"".join(map(b,x))+b"e"
    return b"d"+b"".join(b(k)+b(x[k]) for k in sorted(x))+b"e"
tr,priv,name,out=sys.argv[1:]
open(out,"wb").write(b({"announce":tr,"info":{"name":name,"length":5,"piece length":16384,"pieces":hashlib.sha1(b"hello").digest(),**({"private":1} if priv=="1" else {})}}))
P
mk(){ python3 -I $WORK/out/torrent.py "$@"; }
mk http://11-22-33-10.sslip.io/announce 1 good $WORK/out/good.torrent
mk http://11-22-33-20.sslip.io/announce 1 other $WORK/out/other.torrent
mk http://11-22-33-10.sslip.io/announce 0 public $WORK/out/public.torrent
up(){ curl -sS --max-time 60 -o $WORK/out/up.json -w '%{http_code}' -b $C -H 'X-TIM: 1' -F "file=@$2" $U/api/silos/$1/torrents; }
echo "== torrents"
ok "right tracker accepted"   200 "$(up alpha $WORK/out/good.torrent)"
ok "other silo's tracker refused" 422 "$(up alpha $WORK/out/other.torrent)"
ok "not private refused"      422 "$(up alpha $WORK/out/public.torrent)"
count(){ api GET /api/silos/$1/torrents | python3 -Ic 'import json,sys;print(len(json.load(sys.stdin)["torrents"]))'; }
ok "alpha lists one" 1 "$(until_is 20 1 count alpha)"
ok "beta lists none" 0 "$(count beta)"
for i in $(seq 40); do curl -s http://172.30.77.21/log | grep -q /announce && break; sleep 3; done
curl -s http://172.30.77.21/log >$WORK/out/siteA.log; curl -s http://172.30.77.22/log >$WORK/out/siteB.log
ok "tracker A got announces"   yes "$(grep -q /announce $WORK/out/siteA.log && echo yes)"
ok "all from alpha's VPN exit" "172.30.77.11" "$(grep /announce $WORK/out/siteA.log | grep -oE '172\.[0-9.]+' | sort -u | xargs)"
ok "B never heard of alpha"    0 "$(grep -c /announce $WORK/out/siteB.log)"
echo "== speed limits"
put(){ curl -sS --max-time 60 -o $WORK/out/put.json -w '%{http_code}' -b $C -X PUT -H 'X-TIM: 1' -H 'Content-Type: application/json' -d "$2" $U/api/silos/$1; }
conf(){ grep -aoE "^Session.$1=[0-9]+" $WORK/state/alpha/qbit/qBittorrent/qBittorrent.conf | cut -d= -f2; }
began(){ docker inspect -f '{{.State.StartedAt}}' tim-alpha-qbit; }
B0=$(began)
ok "no limit at first"         0.0 "$(api GET /api/silos/alpha | python3 -Ic 'import json,sys;l=json.load(sys.stdin)["silo"]["limits"];print("%d.%d"%(l["down_kib"],l["up_kib"]))')"
ok "limits are accepted"       200 "$(put alpha '{"limits":{"down_kib":2048,"up_kib":512}}')"
ok "still running straight after" running "$(api GET /api/silos/alpha | J state.phase)"
ok "the client has the download limit" 2048 "$(until_is 60 2048 conf GlobalDLSpeedLimit)"
ok "the client has the upload limit"    512 "$(until_is 60 512 conf GlobalUPSpeedLimit)"
ok "a save without limits keeps them"   2048 "$(put alpha '{"name":"alpha"}' >/dev/null; api GET /api/silos/alpha | J silo.limits.down_kib)"
ok "below zero refused"        400 "$(put alpha '{"limits":{"down_kib":-1,"up_kib":0}}')"
ok "too high refused"          400 "$(put alpha '{"limits":{"down_kib":12000001,"up_kib":0}}')"
ok "0 takes the limit away"    0 "$(put alpha '{"limits":{"down_kib":0,"up_kib":0}}' >/dev/null; until_is 60 0 conf GlobalDLSpeedLimit)"
ok "the client was never restarted" "$B0" "$(began)"
ok "still alpha's exit only"   "172.30.77.11" "$(curl -s http://172.30.77.21/log | grep /announce | grep -oE '172\.[0-9.]+' | sort -u | xargs)"
echo "== pull the plug, from the page"
ok "refused while downloading" yes "$(api POST /api/silos/alpha/plugtest '{}' | grep -q 'is downloading' && echo yes)"
H=$(api GET /api/silos/alpha/torrents | J torrents.0.hash)
ok "torrent can be paused" 200 "$(curl -sS -o /dev/null -w '%{http_code}' -b $C -H 'X-TIM: 1' -d '{}' $U/api/silos/alpha/torrents/$H/pause)"; sleep 5
ok "plug test holds" True "$(api POST /api/silos/alpha/plugtest '{}' | tee $WORK/out/plug.json | J plug_test.ok)"
ok "alpha runs again" running "$(wait_phase alpha running)"
echo "== VPN dies by itself"
docker stop -t 1 timt-exit-b >/dev/null
ok "beta is blocked" blocked "$(api POST /api/silos/beta/check '{}' >/dev/null; wait_phase beta blocked)"
ok "beta client is stopped" false "$(docker inspect -f '{{.State.Running}}' tim-beta-qbit)"
ok "upload to blocked silo refused" 409 "$(up beta $WORK/out/other.torrent)"
ok "alpha not touched" running "$(wait_phase alpha running)"
echo "== browser"
api POST /api/silos/alpha/browser-start '{}' >$WORK/out/browser.json
for i in $(seq 40); do
  T=$(api POST /api/silos/alpha/browser-ticket '{}' | J path); seen=$(curl -s -o /dev/null -w '%{http_code}' $U$T)
  [ "$seen" = 200 ] && [ -n "$T" ] && break; sleep 2
done
ok "ticket opens the browser" 200 "${T:+$seen}"
ok "wrong ticket refused" no "$(c=$(curl -s -o /dev/null -w '%{http_code}' $U/silo/alpha/browser/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA/); [ "$c" -ge 400 ] && echo no)"
ok "page is boxed in" yes "$(curl -s -D- -o /dev/null $U$T | grep -i '^content-security-policy' | grep -q 'sandbox' && echo yes)"
echo "== controller ports"
probe_port(){ docker run --rm --network $1 alpine:3 sh -c "nc -z -w3 $2 $3 && echo open || echo closed" 2>/dev/null; }
ip_on(){ docker inspect -f "{{(index .NetworkSettings.Networks \"$1\").IPAddress}}" tim-controller; }
# It may pick up, but must hang up without an answer.
answers(){ docker run --rm --network $1 alpine:3 sh -c "timeout 8 wget -T4 -qO- http://$2:$3/api/session 2>/dev/null | grep -q set_up && echo yes || echo no"; }
ok "page answers on its own network (control)" yes "$(answers tim-web $(ip_on tim-web) 8420)"
ok "page silent on a silo's network" no "$(answers tim-alpha-link $(ip_on tim-alpha-link) 8420)"
ok "page silent on the core network" no "$(answers tim-core tim 8420)"
ok "guard closed on a silo's network" closed "$(probe_port tim-alpha-link $(ip_on tim-alpha-link) 8421)"
ok "guard open on the core network" open "$(probe_port tim-core tim 8421)"
echo "== secrets"
docker logs tim-controller >$WORK/out/controller.log 2>&1; docker logs tim-helper >$WORK/out/helper.log 2>&1
ok "no keys in logs" 0 "$(cat $WORK/out/controller.log $WORK/out/helper.log | grep -cF -e "$(cat $LAB_DIR/a.cli)" -e 'a long test password')"
ok "no keys in the database" 0 "$(cat $WORK/ctl/* 2>/dev/null | grep -acF "$(cat $LAB_DIR/a.cli)")"
echo "== the home DNS"
if dns_on; then
  echo "  asked: $(home_dns | xargs)"
  ok "no tracker or address site was looked up at home" "" "$(home_dns | grep -E 'sslip\.io|ipify|amazonaws|ipinfo|ifconfig\.co|ip2location|speed\.cloudflare|raw\.githubusercontent|db-ip' | xargs)"
  ok "no container name was looked up at home" "" "$(home_dns | grep -E '^(tim|gate|vpn)([-.]|$)|\.home\.example$' | xargs)"
fi
echo "== stop and delete"
ok "stop everything" "{}" "$(api POST /api/stop-all '{}' | tr -d '[:space:]')"
ok "alpha stopped" stopped "$(wait_phase alpha stopped)"
ok "alpha client stopped" false "$(docker inspect -f '{{.State.Running}}' tim-alpha-qbit)"
ok "delete needs the name" yes "$(api DELETE /api/silos/alpha '{"confirm":"wrong"}' | grep -q '"error"' && echo yes)"
api DELETE /api/silos/alpha '{"confirm":"alpha"}' >$WORK/out/delete.json
ok "containers are gone" 0 "$(docker ps -aq --filter name=^tim-alpha- | wc -l)"
ok "networks are gone"   0 "$(docker network ls -q --filter name=^tim-alpha- | wc -l)"
ok "downloads are kept"  yes "$([ -d $WORK/data/silos/alpha/torrents ] && echo yes)"
echo "passed $pass, failed $fail"; [ $fail = 0 ]
