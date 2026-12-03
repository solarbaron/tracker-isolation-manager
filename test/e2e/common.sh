# Shared by the tests in this folder: source it, don't run it.

# Never touch a real install: it uses the same names. Its containers come from
# a compose project; the tests only use the project "timt".
real=$(docker ps -a --filter label=com.docker.compose.project --filter name=^tim- --format '{{.Label "com.docker.compose.project"}}') || exit 1
if printf '%s\n' "$real" | grep -qvx -e timt -e ''; then
  echo "A real TIM is installed on this computer. The tests will not run here." >&2; exit 1
fi

# The address on which containers reach this machine.
GW=$(docker network inspect bridge -f '{{range .IPAM.Config}}{{.Gateway}} {{end}}' 2>/dev/null | cut -d' ' -f1); GW=${GW:-172.17.0.1}
pass=0; fail=0
ok(){ if [ "$2" = "$3" ]; then pass=$((pass+1)); echo "  ok    $1"; else fail=$((fail+1)); echo "  FAIL  $1: wanted [$2] got [$3]"; fi; }
# fresh DIR... removes folders of an earlier run in $WORK. Some files in them
# belong to root.
fresh(){ docker run --rm -v "$WORK:/w" -w /w alpine:3 rm -rf "$@"; }
# until_is SECONDS WANTED CMD... repeats CMD until it prints WANTED, then prints
# what it printed last.
until_is(){ _n=$1 _w=$2; shift 2; _e=$(( $(date +%s) + _n ))
  while :; do _g=$("$@" 2>/dev/null) || true; [ "$_g" = "$_w" ] || [ "$(date +%s)" -ge $_e ] && break; sleep 1; done; printf '%s' "$_g"; }
# J a.b.0 reads JSON and prints one value.
J(){ python3 -Ic 'import json,sys
d=json.load(sys.stdin)
for k in sys.argv[1].split("."):
    d=d[int(k)] if k.isdigit() else (d or {}).get(k)
print(d if d is not None else "")' "$1" 2>/dev/null; }

# The names that the pretend home DNS was asked for (box.sh dns). Docker asks for
# the containers, so it cannot be seen which container wanted to know.
DNSLOG=${DNSLOG:-/work/dns.log}
DNSHOSTS=${DNSHOSTS:-${DNSLOG%.log}.hosts}
# at_home NAME ADDRESS: from now on the pretend home DNS knows this machine.
# Without words: it forgets it again.
at_home(){ [ -f "$DNSHOSTS" ] || return 0; echo "$*" >"$DNSHOSTS"; }
home_dns(){ [ -f "$DNSLOG" ] && cut -d' ' -f2 "$DNSLOG" | sort -u; }
# Says whether that log exists, and proves that it really sees containers.
dns_on(){ [ -f "$DNSLOG" ] || { echo "  skip  no pretend home DNS: box.sh dns NAME"; return 1; }
  docker run --rm --network timt-inet alpine:3 nslookup -type=a seen.example.org >/dev/null 2>&1
  ok "the log sees containers (control)" seen.example.org "$(home_dns | grep -x seen.example.org)"; }
