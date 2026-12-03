#!/bin/bash
# TestRealProwlarr with a real Prowlarr and Sonarr, in a box of its own.
# Nothing in it can reach the internet. Needs the two images on this computer.
set -eu
cd "$(dirname "$0")/../../.."
BOX=${BOX:-arr} PROWLARR=${PROWLARR:-lscr.io/linuxserver/prowlarr:3.1.0.5799-ls170} SONARR=${SONARR:-linuxserver/sonarr:latest}
OUT=$(mktemp -d)
CGO_ENABLED=0 go build -o "$OUT/lab" ./internal/arr/e2e/lab
CGO_ENABLED=0 go test -c -o "$OUT/arr.test" ./internal/arr
if [ -z "${KEEP:-}" ]; then
  trap 'test/e2e/box.sh down "$BOX"; rm -rf "$OUT"' EXIT
  test/e2e/box.sh up "$BOX" "$PROWLARR" "$SONARR" alpine:3
fi
test/e2e/box.sh run "$BOX" sh -c 'mkdir -p /work/arr/mux'
for f in lab arr.test; do docker cp -q "$OUT/$f" "timbox-$BOX:/work/arr/$f"; done
test/e2e/box.sh run "$BOX" env PROWLARR="$PROWLARR" SONARR="$SONARR" ARGS="$*" bash -c '
  set -eu; W=/work/arr; cd $W
  docker rm -f prowlarr sonarr trap mux >/dev/null 2>&1 || true
  docker run --rm -v $W:/w alpine:3 rm -rf /w/prowlarr; mkdir prowlarr
  docker network inspect core >/dev/null 2>&1 || docker network create --internal --subnet 172.30.0.0/24 core >/dev/null
  L="docker run -d --network core -v $W/lab:/lab:ro"
  $L --name trap --ip 172.30.0.2 alpine:3 /lab trap 172.30.0.2 tim=172.30.0.3 prowlarr=172.30.0.4 sonarr=172.30.0.5 >/dev/null
  $L --name mux --ip 172.30.0.3 -v $W/mux:/m alpine:3 /lab mux /m >/dev/null
  # The search domain shows whether a name leaks to the home network.
  printf "nameserver 172.30.0.2\nsearch home.lan\noptions ndots:0\n" >resolv.conf
  sleep 1
  A="docker run -d --network core -v $W/resolv.conf:/etc/resolv.conf:ro -e PUID=1000 -e PGID=1000"
  $A --name prowlarr --ip 172.30.0.4 -v $W/prowlarr:/config -v $W/mux/ca.pem:/ca.pem:ro -e SSL_CERT_FILE=/ca.pem -e SSL_CERT_DIR=/none \
    -e PROWLARR__LOG__ANALYTICSENABLED=false ${ENVS:-} "$PROWLARR" >/dev/null
  $A --name sonarr --ip 172.30.0.5 -e SONARR__AUTH__APIKEY=00000000000000000000000000000001 "$SONARR" >/dev/null
  for u in 172.30.0.4:9696 172.30.0.5:8989; do for i in $(seq 90); do curl -fs -o /dev/null http://$u/ping && break; sleep 1; done; done
  TIM_ARR_PROWLARR=http://172.30.0.4:9696 TIM_ARR_DIR=$W/prowlarr TIM_ARR_TRAP=http://172.30.0.2:9000 TIM_ARR_MUX=http://172.30.0.3:9000 \
    TIM_ARR_SONARR=http://172.30.0.5:8989 TIM_ARR_KEY=00000000000000000000000000000001 ./arr.test -test.v -test.run TestRealProwlarr $ARGS'
