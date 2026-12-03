#!/bin/bash
# Automatic Prowlarr and "Add tracker", used only through TIM's web API: the real
# compose.yml, a fresh Prowlarr, and a tracker of the lab.
# Needs: box.sh dns, lab.sh up (with a fake tracker that answers on https), and an
# image in $IMG (default tim:full). Usage:
#   LAB_DIR=... WORK=... ./test/e2e/prowlarr.sh
#
# It uses the real internet for two things: the lab's names (sslip.io), and
# Prowlarr's list of tracker kinds. It never contacts a real tracker.
#
# Set STOP_AFTER=exits to run only the part that needs no silo.
# Set OLD_DNS=1 to take away the line that keeps the name "prowlarr" out of the home
# DNS, as with an old compose.yml. Then TIM itself must refuse the wrong machine.
set -u
: "${LAB_DIR:?}" "${WORK:?}"
. "$(dirname "$0")/common.sh"
REPO=$(cd "$(dirname "$0")/../.." && pwd)
IMG=${IMG:-tim:full}; U=http://127.0.0.1:18420; P=http://127.0.0.1:19697
SITE=11-22-33-10.sslip.io; OTHER=11-22-33-20.sslip.io
T=$WORK/tim
docker ps -aq --filter label=com.docker.compose.project=timt | xargs -r docker rm -f >/dev/null
docker volume rm timt_run >/dev/null 2>&1
fresh tim tank music out
mkdir -p $T/state $T/data $T/prowlarr $WORK/tank $WORK/music $WORK/out
cat > $WORK/.env <<E
TIM_IMAGE=$IMG
TIM_HOME=$T
TIM_TANK=$WORK/tank
TIM_MUSIC=$WORK/music
TIM_UID=$(id -u)
TIM_GID=$(id -g)
TIM_PORT=18420
TIM_PROWLARR_PORT=19697
TIM_HOME_IP=203.0.113.77
TIM_ECHO_HOST=11-22-33-30.sslip.io
E
# A kind of tracker like most real ones: a definition file with a fixed address.
mkdir -p $T/prowlarr/Definitions/Custom
cat > $T/prowlarr/Definitions/Custom/labsite.yml <<E
---
id: labsite
name: Lab Site
description: A pretend tracker
language: en-US
type: private
encoding: UTF-8
links: [https://$SITE/]
caps:
  categorymappings: [{id: 1, cat: TV/HD, desc: TV}]
  modes: {search: [q], tv-search: [q, season, ep]}
settings:
  - {name: apikey, type: password, label: API key}
search:
  paths: [{path: json, response: {type: json}}]
  inputs: {q: "{{ .Keywords }}"}
  headers: {X-Key: ["{{ .Config.apikey }}"]}
  rows: {selector: data}
  fields:
    category: {text: 1}
    title: {selector: title}
    details: {selector: link}
    download: {selector: link}
    size: {selector: size}
    date: {text: now}
    seeders: {text: 5}
    leechers: {text: 1}
    downloadvolumefactor: {text: 0}
    uploadvolumefactor: {text: 1}
E
# The only change to the real file: the lab's VPN server has a private address.
cat > $WORK/lab.yml <<E
services:
  helper: { environment: { TIM_TEST_MODE: i-understand-this-is-unsafe } }
E
[ -n "${OLD_DNS:-}" ] && echo '  controller: { dns_opt: !reset [] }' >>$WORK/lab.yml
dc(){ docker compose -p timt --env-file $WORK/.env -f $REPO/compose.yml -f $WORK/lab.yml "$@"; }
finish(){ dc logs --no-color >$WORK/out/compose.log 2>&1; [ -n "${KEEP:-}" ] && return; dc down -v >/dev/null 2>&1; docker ps -aq --filter name=^tim- | xargs -r docker rm -f >/dev/null; }
trap 'finish; at_home' EXIT

# Same program, other name: saves a download inside the box.
WANT=$(dc config --images | grep /prowlarr:)
docker image inspect "$WANT" >/dev/null 2>&1 || docker tag "lscr.io/${WANT#ghcr.io/}" "$WANT" 2>/dev/null

echo "== start"
dc create >/dev/null 2>$WORK/out/create.log || { cat $WORK/out/create.log; exit 1; }
# Prowlarr must trust the fake tracker's certificate before its first start.
curl -sf --max-time 5 http://172.30.77.21/cert >$WORK/out/cert.pem && grep -q BEGIN $WORK/out/cert.pem || {
  echo "The fake tracker is too old. Build it: CGO_ENABLED=0 go build -o LAB_DIR/fake ./test/e2e/fake"; exit 1; }
docker cp -q tim-prowlarr:/etc/ssl/certs/ca-certificates.crt $WORK/out/ca.crt
cat $WORK/out/cert.pem >>$WORK/out/ca.crt; docker cp -q $WORK/out/ca.crt tim-prowlarr:/etc/ssl/certs/ca-certificates.crt
[ -f "$DNSLOG" ] && : > "$DNSLOG"
# At first Prowlarr cannot get its list of trackers: TIM goes to no home address.
at_home indexers.prowlarr.com $GW
dc up -d --wait --wait-timeout 180 >/dev/null 2>$WORK/out/up.log || { tail -5 $WORK/out/up.log; exit 1; }
ok "all four containers run" 4 "$(dc ps -q | wc -l)"
ok "Prowlarr's folder is read-only for TIM" yes "$(docker exec tim-controller sh -c 'touch /prowlarr/x 2>&1' | grep -q 'Read-only' && echo yes)"
ok "TIM can read the key file" yes "$(docker exec tim-controller sh -c 'test -r /prowlarr/config.xml && echo yes')"

C=$WORK/out/cookies
api(){ curl -sS --max-time 400 -b $C -c $C -H 'X-TIM: 1' -H 'Content-Type: application/json' -X $1 ${3:+-d "$3"} $U$2; }
status(){ curl -sS --max-time 400 -o $WORK/out/last.json -w '%{http_code}' -b $C -H 'X-TIM: 1' -H 'Content-Type: application/json' -X $1 ${3:+-d "$3"} $U$2; }
py(){ python3 -Ic "import json,sys;d=json.load(sys.stdin);$1" 2>/dev/null; }
api POST /api/setup '{"password":"a long test password"}' >/dev/null

echo "== no way out for Prowlarr"
inside(){ docker exec tim-prowlarr "$@"; }
no(){ "$@" >/dev/null 2>&1 && echo "got out" || echo no; }
ok "no route to the outside"     "" "$(inside ip route | grep '^default')"
ok "no web page by name"         no "$(no inside curl -sS -m 6 https://example.com)"
ok "no web page by address"      no "$(no inside curl -sS -m 6 -k https://1.1.1.1)"
ok "no direct way to the tracker" no "$(no inside curl -sS -m 6 http://172.30.77.21/)"
ok "no direct way to the tracker's public address" no "$(no inside curl -sS -m 6 http://11.22.33.10/)"
ok "no way to this computer"     no "$(no inside curl -sS -m 6 http://$GW:18420/)"
ok "no outside names"            no "$(no inside nslookup -type=a $SITE)"
ok "TIM's page is closed to it"  no "$(no inside curl -sS -m 6 -f http://tim:8420/api/session)"
ok "TIM's proxy wants a login"   407 "$(inside curl -s -o /dev/null -w '%{http_connect}' -m 6 -x http://tim:8422 https://$SITE/)"
ok "a wrong login is refused"    407 "$(inside curl -s -o /dev/null -w '%{http_connect}' -m 6 -x http://general:wrong@tim:8422 https://$SITE/)"

echo "== the page while Prowlarr is stopped"
if dns_on; then
  docker pause tim-controller >/dev/null # it may ask for Prowlarr itself
  docker stop -t 5 tim-prowlarr >/dev/null; N=$(wc -l <$DNSLOG)
  curl -s -o /dev/null --max-time 20 $P/
  ok "the page asks no name server" "" "$(tail -n +$((N+1)) $DNSLOG | cut -d' ' -f2 | sort -u | xargs)"
  docker start tim-prowlarr >/dev/null; docker unpause tim-controller >/dev/null
  ok "it works again by itself" 200 "$(until_is 120 200 curl -s -o /dev/null -w '%{http_code}' --max-time 20 $P/ping)"
fi
[ "${STOP_AFTER:-}" = exits ] && { echo "passed $pass, failed $fail"; [ $fail = 0 ]; exit; }

ready(){ api GET /api/prowlarr | tee $WORK/out/prowlarr.json | J ready; }
W(){ J $1 <$WORK/out/prowlarr.json; }
# plain WORDS TEXT: is it a sentence for a person, about Prowlarr, with one of the
# words (a pattern)? The exact wording does not matter.
DOWN='running|stopped|reach' LIST='list|download'
plain(){ case "$2" in
  *"dial tcp"*|*lookup*|*://*|*"no such host"*|*[0-9].[0-9]*|*'{'*) echo "not plain: $2" ;;
  *[Pp]rowlarr*) grep -qiE "$1" <<<"$2" && echo plain || echo "another reason: $2" ;;
  *) echo "not about Prowlarr: $2" ;; esac; }
last_error(){ J error <$WORK/out/last.json; }
# refused WORDS METHOD PATH [BODY]: it is refused, with such a reason.
refused(){ c=$(status "${@:2}"); [ "${c#4}" != $c -o $c = 502 -o $c = 503 ] && plain "$1" "$(last_error)" || echo "answer $c"; }
api_key(){ grep -oE '<ApiKey>[0-9a-f]{32}' $T/prowlarr/config.xml | cut -d'>' -f2; }
prow(){ curl -sS --max-time 90 -H "X-Api-Key: $KEY" "$P$1"; }
made(){ prow /api/v1/indexer | py 'print(len(d),*[x["name"] for x in d])'; }

echo "== before Prowlarr has its list of trackers"
SILO=$(cat <<J
{"slug":"alpha","name":"alpha","domains":["$SITE"],"vpn":{"VPN_SERVICE_PROVIDER":"custom","VPN_TYPE":"wireguard","WIREGUARD_PRIVATE_KEY":"$(cat $LAB_DIR/a.cli)","WIREGUARD_ADDRESSES":"10.66.0.2/32","WIREGUARD_PUBLIC_KEY":"$(cat $LAB_DIR/a.srv.pub)","WIREGUARD_ENDPOINT_IP":"$GW","WIREGUARD_ENDPOINT_PORT":"51871"},"web":{"kind":"vpn"},"timezone":"Asia/Tokyo","lang":"en_US.UTF-8","storage":["tank"],"rules":{},"indexers":[]}
J
)
ok "make alpha" alpha "$(api POST /api/silos "$SILO" | J silo.slug)"
SECRET=0123456789abcdefSECRET
new(){ python3 -Ic 'import json,sys
d,n,u,k=sys.argv[1:]
print(json.dumps({"definition":d,"name":n,"url":u,"fields":{"apikey":k} if d=="labsite" else {"user":"u","passkey":k}}))' "$1" "$2" "$3" $SECRET; }
if dns_on; then
  ok "its site is away (control)" yes "$(docker run --rm --network timt-inet alpine:3 nslookup -type=a indexers.prowlarr.com 2>&1 | grep -q "$GW" && echo yes || echo 'no: run box.sh dns again')"
  # Prowlarr answers, TIM knows its key, and only the list is missing.
  asks(){ status GET /api/trackers; }
  until_is 240 200 asks >/dev/null; KEY=$(api_key)
  why(){ ready >/dev/null; W problem | grep -qiE "$LIST" && echo list; }
  ok "Prowlarr is not ready, because of its list" "list False" "$(until_is 240 list why) $(ready)"
  ok "the problem is plain"    plain "$(plain "$LIST" "$(W problem)")"
  ok "Prowlarr does answer (control)" 200 "$(asks)"
  ok "adding a tracker is refused" plain "$(refused "$LIST" POST /api/silos/alpha/trackers "$(new labsite Lab https://$SITE/)")"
  echo "  reason: $(last_error)"
  ok "no key in the answer"    0 "$(grep -cF $SECRET $WORK/out/last.json)"
  ok "nothing was made in Prowlarr" 0 "$(made)"
  ok "nothing is in the silo"  "[]" "$(api GET /api/silos/alpha | py 'print(d["silo"]["indexers"])')"
  ok "no tracker was looked up at home" "" "$(home_dns | grep -E 'labsite|sslip' | xargs)"
fi
at_home

echo "== Prowlarr sets itself up"
ok "ready by itself" True "$(until_is 420 True ready)"
ok "automatic"        True "$(W auto)"
ok "no problem"       ""   "$(W problem)"
ok "TIM made the login" "True tim" "$(W own_login) $(W page_user)"
ok "the login has a password" yes "$([ "$(W page_pass | tr -d '\n' | wc -c)" -ge 16 ] && echo yes)"
PASS=$(W page_pass); KEY=$(api_key)
login(){ curl -s -o /dev/null -w '%{redirect_url}' --max-time 20 --data-urlencode "username=$1" --data-urlencode "password=$2" "$P/login?returnUrl=%2F"; }
ok "Prowlarr's page asks for it"   yes "$(curl -s -o /dev/null -w '%{redirect_url}' $P/ | grep -q '/login' && echo yes)"
ok "Prowlarr accepts it"           yes "$(login tim "$PASS" | grep -qv -i 'loginFailed' && echo yes)"
ok "Prowlarr refuses another"      yes "$(login tim wrong-password | grep -qi 'loginFailed' && echo yes)"
prow /api/v1/config/host >$WORK/out/host.json
H(){ J $1 <$WORK/out/host.json; }
ok "no statistics"                 False "$(H analyticsEnabled)"
ok "the general proxy is TIM"      "True tim 8422 general" "$(H proxyEnabled) $(H proxyHostname) $(H proxyPort) $(H proxyUsername)"
ok "a second run changes nothing"  "[] " "$(api POST /api/prowlarr/setup '{}' | py 'print(d["changes"],d["problem"])')"
ok "Connections says automatic"    True "$(api GET /api/arr | J prowlarr.auto)"
ok "its key is not shown"          0 "$(for p in /api/prowlarr /api/arr /api/overview; do api GET $p; done | grep -cF "$KEY")"
ok "Prowlarr has no trackers"      "[]" "$(prow /api/v1/indexer | tr -d '[:space:]')"
hits(){ curl -s http://172.30.77.21/log | grep -c .; }
ok "the tracker heard nothing yet" 0 "$(hits)"
if dns_on; then
  echo "  asked: $(home_dns | xargs)"
  # And ghcr.io: the helper downloads images that are not in the box.
  ok "only Prowlarr's own sites were looked up" "" "$(home_dns | grep -vxE 'seen\.example\.org|(prowlarr|indexers)\.(servarr|prowlarr)\.com|ghcr\.io|pkg-containers\.githubusercontent\.com' | xargs)"
fi

echo "== kinds of trackers"
api GET /api/trackers/definitions >$WORK/out/defs.json
echo "  size of the list: $(wc -c <$WORK/out/defs.json) bytes"
ok "there are many"                yes "$(py 'print("yes" if len(d["definitions"])>50 else len(d["definitions"]))' <$WORK/out/defs.json)"
ok "none is public"                "" "$(py 'print(*sorted({x["privacy"] for x in d["definitions"]}-{"private","semiPrivate"}))' <$WORK/out/defs.json)"
id_of(){ py "print(next(x['id'] for x in d['definitions'] if x['name']=='$1'))" <$WORK/out/defs.json; }
ID=$(id_of "Lab Site"); FREE=$(id_of TorrentPotato) # the second one takes any address
ok "the lab's kind is there"       yes "${ID:+yes}"
ok "and one that takes any address" yes "${FREE:+yes}"
ok "none that is asked while it is added" "" "$(py 'print(*[x["name"] for x in d["definitions"] if "torznab" in x["name"].lower()])' <$WORK/out/defs.json)"
[ -n "$ID" ] || { echo "Cannot go on without it."; exit 1; }
api GET /api/trackers/definitions/$ID >$WORK/out/def.json
ok "it has a field for the key, empty and secret" "password True" "$(py 'f=next(x for x in d["fields"] if x["name"].lower()=="apikey");print(f["type"],f["secret"],end="");print(f["value"] or "")' <$WORK/out/def.json)"
ok "its address is the lab's"      "https://$SITE/" "$(py 'print(*d["definition"]["urls"])' <$WORK/out/def.json)"

echo "== add a tracker to a stopped silo"
for d in $ID $FREE; do
  ok "$d: another site is refused" 400 "$(status POST /api/silos/alpha/trackers "$(new $d Lab https://$OTHER/)")"
  ok "$d: http is refused"         400 "$(status POST /api/silos/alpha/trackers "$(new $d Lab http://$SITE/)")"
  ok "$d: a look-alike is refused" 400 "$(status POST /api/silos/alpha/trackers "$(new $d Lab https://$SITE.example.org/)")"
done
ok "nothing was made"              "[]" "$(prow /api/v1/indexer | tr -d '[:space:]')"
ok "the tracker is added"          200 "$(status POST /api/silos/alpha/trackers "$(new $ID Lab https://$SITE/)")"
cp $WORK/out/last.json $WORK/out/add.json
TID=$(J tracker.id <$WORK/out/add.json)
ok "it is off, with a note"        "False False yes" "$(py 'print(d["enabled"],d["tracker"]["enabled"],"yes" if d["note"] else "no")' <$WORK/out/add.json)"
ok "it belongs to alpha"           "alpha $TID" "$(api GET /api/trackers | py 'print(*[str(x["slug"])+" "+str(x["id"]) for x in d["trackers"]])')"
ok "it is in the silo"             "[$TID]" "$(api GET /api/silos/alpha | py 'print(d["silo"]["indexers"])')"
ok "nothing is unsafe about it"    "" "$(api GET /api/trackers | J trackers.0.problem)"
ok "the same name is refused"      yes "$(c=$(status POST /api/silos/alpha/trackers "$(new $ID Lab https://$SITE/)"); [ $c = 400 -o $c = 409 ] && echo yes || echo $c)"
ok "its key is never shown"        0 "$(for p in /api/trackers /api/silos/alpha /api/events; do api GET $p; done | cat - $WORK/out/add.json | grep -cF $SECRET)"
ok "enable needs a running silo"   409 "$(status POST /api/silos/alpha/trackers/$TID/enable '{}')"
ok "test needs a running silo"     409 "$(status POST /api/silos/alpha/trackers/$TID/test '{}')"
search(){ prow "/api/v1/search?query=test&indexerIds=$TID&type=search" | py 'print(len(d))'; }
search >/dev/null
ok "the tracker still heard nothing" 0 "$(hits)"

echo "== the silo starts"
on(){ api GET /api/trackers | J trackers.0.enabled; }
phase(){ api GET /api/silos/alpha | J state.phase; }
api POST /api/silos/alpha/start '{}' >/dev/null
ok "alpha runs"                    running "$(until_is 300 running phase)"
ok "the tracker turns on by itself" True "$(until_is 400 True on)"
ok "the test passes"               200 "$(status POST /api/silos/alpha/trackers/$TID/test '{}')"
ok "a search finds something"      1 "$(until_is 60 1 search)"
curl -s http://172.30.77.21/log >$WORK/out/site.log
ok "the tracker was asked"         yes "$([ -s $WORK/out/site.log ] && grep -q . $WORK/out/site.log && echo yes)"
ok "only from alpha's exit"        172.30.77.11 "$(grep . $WORK/out/site.log | cut -d' ' -f1 | sort -u | xargs)"
ok "the other tracker heard nothing" 0 "$(curl -s http://172.30.77.22/log | grep -c .)"
if dns_on; then ok "its name was never looked up at home" "" "$(home_dns | grep -F sslip.io | xargs)"; fi

echo "== off stays off"
ok "turn it off"                   200 "$(status POST /api/silos/alpha/trackers/$TID/disable '{}')"
api POST /api/prowlarr/setup '{}' >/dev/null; sleep 25
ok "it stays off"                  False "$(on)"
ok "turn it on"                    "200 True" "$(status POST /api/silos/alpha/trackers/$TID/enable '{}') $(on)"

echo "== the VPN dies"
docker stop -t 1 timt-exit-a >/dev/null
api POST /api/silos/alpha/check '{}' >/dev/null
ok "alpha is blocked"              blocked "$(until_is 120 blocked phase)"
N=$(hits); search >/dev/null
ok "a search reaches nobody"       "$N" "$(hits)"
ok "a test is refused"             409 "$(status POST /api/silos/alpha/trackers/$TID/test '{}')"
ok "turning it off works"          200 "$(status POST /api/silos/alpha/trackers/$TID/disable '{}')"
ok "removing it works"             200 "$(status DELETE /api/silos/alpha/trackers/$TID)"
ok "it is gone from Prowlarr"      "[]" "$(prow /api/v1/indexer | tr -d '[:space:]')"
ok "it is gone from the silo"      "[]" "$(api GET /api/silos/alpha | py 'print(d["silo"]["indexers"])')"
ok "none of that reached the tracker" "$N" "$(hits)"
if dns_on; then
  echo "  asked: $(home_dns | xargs)"
  ok "no tracker or address site was looked up at home" "" "$(home_dns | grep -E 'sslip\.io|ipify|amazonaws' | xargs)"
  ok "no container name was looked up at home" "" "$(home_dns | grep -E '^(tim|gate|vpn)([-.]|$)|\.home\.example$' | xargs)"
fi

echo "== a key that cannot be read"
mv $T/prowlarr/config.xml $WORK/out/config.keep; ln -s /etc/passwd $T/prowlarr/config.xml
api POST /api/prowlarr/setup '{}' >/dev/null; ready >/dev/null
ok "TIM says so"                   yes "$([ -n "$(W problem)" ] && echo yes)"
ok "and keeps the key it has"      True "$(api GET /api/arr | J prowlarr.has_key)"
rm $T/prowlarr/config.xml; cp $WORK/out/config.keep $T/prowlarr/config.xml
api POST /api/prowlarr/setup '{}' >/dev/null
ok "fine again after that"         "" "$(ready >/dev/null; W problem)"

echo "== Prowlarr is stopped, and another machine has its name"
if dns_on; then
  HEARD=$WORK/out/other.log; : >$HEARD
  python3 -I $REPO/test/e2e/listener.py $GW 9696 $HEARD 2>$WORK/out/other.err & OTHER_PID=$!
  trap 'kill $OTHER_PID 2>/dev/null; finish; at_home' EXIT
  heard(){ sort -u $HEARD | xargs; }
  at_home prowlarr $GW
  docker stop -t 5 tim-prowlarr >/dev/null; N=$(wc -l <$DNSLOG)
  # Everything a person can press, and the loop: a change of the apps wakes it.
  ok "setting it up says so"     plain "$(plain "$DOWN" "$(api POST /api/prowlarr/setup '{}' | J problem)")"
  ok "listing trackers says so"  plain "$(refused "$DOWN" GET /api/trackers)"
  ok "adding a tracker is refused" plain "$(refused "$DOWN" POST /api/silos/alpha/trackers "$(new $ID Lab2 https://$SITE/)")"
  ok "no key in the answer"      0 "$(grep -cF -e $SECRET -e "$KEY" -e "$PASS" $WORK/out/last.json)"
  ok "applying settings is refused" plain "$(refused "$DOWN" POST /api/arr/sync '{}')"
  for c in "GET /api/arr/indexers" "POST /api/arr/audit {}" "GET /api/trackers/definitions" "GET /api/trackers/definitions/$ID" "POST /api/cross/alpha/run {}"; do status $c >/dev/null; done
  api PUT /api/arr '{"apps":[]}' >/dev/null; sleep 40
  ready >/dev/null
  ok "the page says it is not ready" False "$(W ready)"
  ok "with a plain problem"      plain "$(plain "$DOWN" "$(W problem)")"
  echo "  problem: $(W problem)"
  ok "the other machine heard nothing" "" "$(heard)"
  N2=$(tail -n +$((N+1)) $DNSLOG | cut -d' ' -f2 | grep -cx prowlarr)
  echo "  its name was looked up at home: $N2 times"
  if [ -n "${OLD_DNS:-}" ]; then FROM="docker exec tim-controller"
  else ok "its name was not looked up at home" 0 "$N2"; FROM="docker run --rm --network tim-web alpine:3"; fi
  # Last, so that it disturbs nothing: the other machine could really be reached.
  $FROM wget -q -T 10 -O /dev/null http://prowlarr.:9696/control
  ok "it could be reached (control)" "GET /control" "$(grep -x 'GET /control' $HEARD | head -1)"
  # Apps may be given in three ways: the container, a full name, and a number.
  docker run -d --name timt-app --network tim-core alpine:3 nc -lk -p 8989 -e true >/dev/null
  at_home myserver.example $GW
  ok "the controller reaches timt-app" yes "$(docker exec tim-controller nc -w 5 -z timt-app 8989 && echo yes)"
  for a in myserver.example $GW; do
    ok "the controller reaches $a" yes "$(docker exec tim-controller wget -q -T 10 -O /dev/null http://$a:9696/control && echo yes)"
  done
  docker rm -f timt-app >/dev/null; at_home
  docker start tim-prowlarr >/dev/null
  ok "TIM goes on by itself"     True "$(until_is 420 True ready)"
  ok "its tracker list answers"  200 "$(status GET /api/trackers)"
  ok "the other machine still heard nothing" "" "$(heard | sed 's|GET /control||')"
  at_home; kill $OTHER_PID
fi

echo "== secrets"
dc logs --no-color controller helper >$WORK/out/tim.log 2>&1
ok "no keys or passwords in logs"  0 "$(grep -cF -e "$KEY" -e "$PASS" -e "$SECRET" -e "$(cat $LAB_DIR/a.cli)" $WORK/out/tim.log)"
ok "none in the database"          0 "$(cat $T/data/* 2>/dev/null | grep -acF -e "$KEY" -e "$PASS" -e "$SECRET" -e "$(cat $LAB_DIR/a.cli)")"
echo "passed $pass, failed $fail"; [ $fail = 0 ]
