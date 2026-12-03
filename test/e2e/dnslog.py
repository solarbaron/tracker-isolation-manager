"""A pretend home DNS for the tests: writes down every name it is asked for and
who asked, then passes the question on.

    dnslog.py ADDRESS REAL_DNS LOGFILE [HOSTS]

HOSTS is a file with lines "name address". It may change at any time. A name in
it is answered from there, as a home router does for the machines it knows.
"""
import socket
import struct
import sys
import threading

addr, real = sys.argv[1], sys.argv[2]
log = open(sys.argv[3], "a", buffering=1)
hosts = sys.argv[4] if len(sys.argv) > 4 else None


def name(q):
    i, out = 12, []
    while q[i]:
        out.append(q[i + 1 : i + 1 + q[i]].decode("latin1"))
        i += q[i] + 1
    return ".".join(out).lower() or ".", i + 1


def known(n):
    try:
        with open(hosts) as f:
            return dict(l.split() for l in f if len(l.split()) == 2).get(n)
    except (OSError, TypeError):
        return None


def local(q, end, ip):
    """The answer for a name in HOSTS: its IPv4 address, and nothing else."""
    kind = struct.unpack(">H", q[end : end + 2])[0]
    head = q[:2] + b"\x85\x80\0\1" + (b"\0\1" if kind == 1 else b"\0\0") + b"\0\0\0\0"
    rr = b"\xc0\x0c\0\1\0\1\0\0\0\0\0\4" + socket.inet_aton(ip) if kind == 1 else b""
    return head + q[12 : end + 4] + rr


def answer(q, who, s):
    try:
        n, end = name(q)
        log.write(f"{who[0]} {n}\n")
        if ip := known(n):
            s.sendto(local(q, end, ip), who)
            return
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as u:
            u.settimeout(5)
            u.sendto(q, (real, 53))
            s.sendto(u.recv(65535), who)
    except (OSError, IndexError, struct.error):
        pass  # no answer, as from a DNS that is down


s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind((addr, 53))
while True:
    q, who = s.recvfrom(65535)
    threading.Thread(target=answer, args=(q, who, s), daemon=True).start()
