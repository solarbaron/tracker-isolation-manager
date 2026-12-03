#!/bin/bash
# A separate Docker inside a container, so the tests cannot reach a real
# install (or anything else) on this computer.
#
#   box.sh up NAME [IMAGE...]   make the box and copy images into it
#   box.sh dns NAME             let the box use a pretend home DNS that writes
#                               every name it is asked for into /work/dns.log.
#                               It answers the names in /work/dns.hosts itself.
#                               Can be run again, for example after an update.
#   box.sh run NAME CMD...      run a command in it, as a normal user
#   box.sh down NAME            remove it with everything inside
#
# The repository is at /repo (read-only), the box's own files are in /work.
set -eu
REPO=$(cd "$(dirname "$0")/../.." && pwd)
cmd=${1:?up, dns, run or down} name=timbox-${2:?name}; shift 2
case $cmd in
up)
  # Another box may have the same range: try a few.
  for i in 1 2 3 4 5; do
    docker network create "$name" --subnet "${BOX_SUBNET:-10.231.$((RANDOM % 250)).0/24}" >/dev/null && break
    [ $i -lt 5 ] || exit 1
  done
  docker run -d --privileged --name "$name" --network "$name" -v "$name:/var/lib/docker" -v "$REPO:/repo:ro" \
    --device /dev/net/tun -e DOCKER_TLS_CERTDIR= docker:29-dind --bip 172.17.0.1/16 >/dev/null
  for i in $(seq 60); do docker exec "$name" docker info >/dev/null 2>&1 && break; sleep 1; done
  docker exec "$name" sh -c 'apk add -q --no-cache bash curl python3 coreutils findutils util-linux >/dev/null; adduser -D -u 1000 box; mkdir -p /work; chown box /work; chmod 666 /var/run/docker.sock; git config --global --add safe.directory /repo 2>/dev/null || true'
  for i in "$@"; do docker save "$i" | docker exec -i "$name" docker load -q; done ;;
dns)
  docker exec "$name" sh -euc '
    ip=$(hostname -i | cut -d" " -f1)
    pkill -f "^python3 -I /repo/test/e2e/dnslog.py" && sleep 1 || true
    for f in /work/dns.log /work/dns.hosts; do : > $f; chmod 666 $f; done
    setsid python3 -I /repo/test/e2e/dnslog.py "$ip" 127.0.0.11 /work/dns.log /work/dns.hosts >/work/dns.err 2>&1 &
    sleep 1
    # A search domain, as most home routers hand out one.
    printf "nameserver %s\nsearch home.example\n" "$ip" > /etc/resolv.conf
    nslookup -type=a example.com >/dev/null
    grep -q example.com /work/dns.log && : > /work/dns.log' ;;
run) docker exec -u 1000 -w /work -e HOME=/work "$name" "$@" ;;
down)
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm "$name" >/dev/null 2>&1 || true
  docker network rm "$name" >/dev/null 2>&1 || true ;;
esac
