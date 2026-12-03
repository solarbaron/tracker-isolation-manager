#!/bin/bash
# An install of an older version, then the new one on top of it.
# Needs: lab.sh up, images $OLD_IMG and $IMG, and the old compose file. Usage:
#   OLD_IMG=... OLD_COMPOSE=... IMG=... LAB_DIR=... WORK=... ./test/e2e/update.sh
set -u
: "${LAB_DIR:?}" "${WORK:?}" "${OLD_IMG:?}" "${OLD_COMPOSE:?}" "${IMG:?}"
. "$(dirname "$0")/common.sh"
REPO=$(cd "$(dirname "$0")/../.." && pwd)
U=http://127.0.0.1:18420; P=http://127.0.0.1:19697; T=$WORK/tim
docker ps -aq --filter label=com.docker.compose.project=timt | xargs -r docker rm -f >/dev/null
docker volume rm timt_run >/dev/null 2>&1
fresh tim tank music out
mkdir -p $T/state $T/data $T/prowlarr $WORK/tank $WORK/music $WORK/out
printf '%s\n' TIM_HOME=$T TIM_TANK=$WORK/tank TIM_MUSIC=$WORK/music TIM_UID=$(id -u) TIM_GID=$(id -g) \
  TIM_PORT=18420 TIM_PROWLARR_PORT=19697 TIM_HOME_IP=203.0.113.77 TIM_ECHO_HOST=11-22-33-30.sslip.io >$WORK/.env
cat > $WORK/lab.yml <<E
services:
  helper: { environment: { TIM_TEST_MODE: i-understand-this-is-unsafe, TIM_ECHO_HOST: 11-22-33-30.sslip.io } }
E
# dc IMAGE COMPOSE_FILE ...
dc(){ TIM_IMAGE=$1 docker compose -p timt --env-file $WORK/.env -f $2 -f $WORK/lab.yml "${@:3}"; }
finish(){ dc $IMG $REPO/compose.yml logs --no-color >$WORK/out/compose.log 2>&1; [ -n "${KEEP:-}" ] && return; dc $IMG $REPO/compose.yml down -v >/dev/null 2>&1; docker ps -aq --filter name=^tim- | xargs -r docker rm -f >/dev/null; }
trap finish EXIT
for f in $OLD_COMPOSE $REPO/compose.yml; do
  w=$(dc $IMG $f config --images | grep /prowlarr:); docker image inspect "$w" >/dev/null 2>&1 && have=$w || need=$w
done
[ -z "${need:-}" ] || docker tag "$have" "$need"
C=$WORK/out/cookies
api(){ curl -sS --max-time 400 -b $C -c $C -H 'X-TIM: 1' -H 'Content-Type: application/json' -X $1 ${3:+-d "$3"} $U$2; }
phase(){ api GET /api/silos/alpha | J state.phase; }
up(){ dc $1 $2 up -d --wait --wait-timeout 240 >/dev/null 2>$WORK/out/up.log || { tail -5 $WORK/out/up.log; return 1; }; }
login(){ curl -s -o /dev/null -w '%{redirect_url}' --max-time 20 --data-urlencode "username=$1" --data-urlencode "password=$2" "$P/login?returnUrl=%2F" | grep -qi loginFailed && echo refused || echo accepted; }
began(){ docker inspect -f '{{.State.StartedAt}}' tim-alpha-qbit 2>/dev/null; }

echo "== the old version"
up $OLD_IMG $OLD_COMPOSE || exit 1
api POST /api/setup '{"password":"a long test password"}' >/dev/null
KEY=$(until_is 60 found sh -c "grep -qE '<ApiKey>[0-9a-f]{32}' $T/prowlarr/config.xml && echo found" >/dev/null; grep -oE '<ApiKey>[0-9a-f]{32}' $T/prowlarr/config.xml | cut -d'>' -f2)
prow(){ curl -sS --max-time 60 -H "X-Api-Key: $KEY" -H 'Content-Type: application/json' "$@"; }
# A person set a login and gave TIM the key, as the old guide said.
prow $P/api/v1/config/host | python3 -Ic 'import json,sys;d=json.load(sys.stdin);d.update(authenticationMethod="forms",authenticationRequired="enabled",username="me",password="my own password 1",passwordConfirmation="my own password 1");print(json.dumps(d))' >$WORK/out/host.json
prow -o /dev/null -X PUT --data-binary @$WORK/out/host.json $P/api/v1/config/host
api PUT /api/arr "{\"prowlarr\":{\"url\":\"http://prowlarr:9696\",\"key\":\"$KEY\"},\"apps\":[]}" >/dev/null
api POST /api/silos "$(cat <<J
{"slug":"alpha","name":"alpha","domains":["11-22-33-10.sslip.io"],"vpn":{"VPN_SERVICE_PROVIDER":"custom","VPN_TYPE":"wireguard","WIREGUARD_PRIVATE_KEY":"$(cat $LAB_DIR/a.cli)","WIREGUARD_ADDRESSES":"10.66.0.2/32","WIREGUARD_PUBLIC_KEY":"$(cat $LAB_DIR/a.srv.pub)","WIREGUARD_ENDPOINT_IP":"$GW","WIREGUARD_ENDPOINT_PORT":"51871"},"web":{"kind":"vpn"},"timezone":"Asia/Tokyo","lang":"en_US.UTF-8","storage":["tank"],"rules":{},"indexers":[]}
J
)" >/dev/null
api POST /api/silos/alpha/start '{}' >/dev/null
ok "alpha runs" running "$(until_is 300 running phase)"
[ "$(phase)" = running ] || { echo "        why: $(api GET /api/silos/alpha | J state.reason)"; api GET /api/events | head -c 1500; echo; }
ok "the own login works" accepted "$(login me 'my own password 1')"

echo "== only the image is new"
up $IMG $OLD_COMPOSE || exit 1
ok "alpha runs again"       running "$(until_is 300 running phase)"
ok "Prowlarr is not set up by itself" False "$(api GET /api/prowlarr | J auto)"
ok "its key is still there" True "$(api GET /api/arr | J prowlarr.has_key)"
ok "the own login works"    accepted "$(login me 'my own password 1')"

echo "== image and compose.yml are new"
up $IMG $REPO/compose.yml || exit 1
ok "alpha runs again"       running "$(until_is 300 running phase)"
ready(){ api GET /api/prowlarr | J ready; }
ok "Prowlarr sets itself up" True "$(until_is 420 True ready)"
ok "the own login is left alone" "False accepted" "$(api GET /api/prowlarr | J own_login) $(login me 'my own password 1')"
ok "no password is shown"   "" "$(api GET /api/prowlarr | J page_pass)"
ok "statistics are off"     False "$(prow $P/api/v1/config/host | J analyticsEnabled)"
ok "no speed limit"         "0 0" "$(api GET /api/silos/alpha | J silo.limits.down_kib) $(api GET /api/silos/alpha | J silo.limits.up_kib)"
ok "the silo's exit"        172.30.77.11 "$(api GET /api/silos/alpha | J state.torrent_ip)"
B=$(began)
ok "a limit can be set"     2048 "$(api PUT /api/silos/alpha '{"limits":{"down_kib":2048,"up_kib":0}}' | J silo.limits.down_kib)"
ok "and nothing restarts"   "$B running" "$(sleep 8; began) $(phase)"
echo "passed $pass, failed $fail"; [ $fail = 0 ]
