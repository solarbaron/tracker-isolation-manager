#!/bin/sh
# Starts or stops a pretend internet: two VPN exits, two trackers, one
# "what is my address" site. Everything is named timt-*.
set -eu
D=${LAB_DIR:?}; GW=172.17.0.1
# Never touch a real install: it uses the same names.
if [ -n "$(docker ps -aq --filter label=com.docker.compose.project=tim)" ]; then
  echo "A real TIM is installed on this computer. The tests will not run here." >&2; exit 1
fi
down() {
  docker ps -aq --filter name=^timt- --filter name=^tim- | xargs -r docker rm -f >/dev/null
  docker network ls -q --filter name=^timt- --filter name=^tim- | xargs -r docker network rm >/dev/null || true
}
[ "${1:-up}" = down ] && { down; exit; }
down
mkdir -p "$D"
WG="docker run --rm --entrypoint wg linuxserver/wireguard:latest"
for x in a b; do
  [ -f $D/$x.srv ] || { $WG genkey > $D/$x.srv; $WG genkey > $D/$x.cli; 
   docker run --rm -i --entrypoint wg linuxserver/wireguard:latest pubkey < $D/$x.srv > $D/$x.srv.pub
   docker run --rm -i --entrypoint wg linuxserver/wireguard:latest pubkey < $D/$x.cli > $D/$x.cli.pub; }
done
docker network create --subnet 172.30.77.0/24 timt-inet >/dev/null
n=11; p=51871
for x in a b; do
  docker run -d --name timt-exit-$x --network timt-inet --ip 172.30.77.$n --cap-add NET_ADMIN --sysctl net.ipv4.ip_forward=1 \
   -p $GW:$p:51820/udp -v $D/$x.srv:/k:ro --entrypoint sh linuxserver/wireguard:latest -c "
   ip link add wg0 type wireguard; wg set wg0 listen-port 51820 private-key /k peer $(cat $D/$x.cli.pub) allowed-ips 10.66.0.2/32
   ip addr add 10.66.0.1/24 dev wg0; ip link set wg0 up
   iptables -t nat -A PREROUTING -d 11.22.33.10 -j DNAT --to 172.30.77.21
   iptables -t nat -A PREROUTING -d 11.22.33.20 -j DNAT --to 172.30.77.22
   iptables -t nat -A PREROUTING -d 11.22.33.30 -j DNAT --to 172.30.77.23
   iptables -t nat -A POSTROUTING -o eth0 -j MASQUERADE; sleep inf" >/dev/null
  n=$((n+1)); p=$((p+1))
done
i=21
for t in A:11-22-33-10 B:11-22-33-20 E:11-22-33-30; do
  docker run -d --name timt-site-${t%%:*} --network timt-inet --ip 172.30.77.$i -v $D/fake:/fake:ro alpine:3 /fake ${t%%:*} ${t#*:}.sslip.io >/dev/null
  i=$((i+1))
done
echo lab up
