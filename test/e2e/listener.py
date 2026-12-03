"""Another machine in the home, for the tests. It writes down every connection,
with the first line that was sent, or "nothing". To every request it answers
"200 []", so a program that takes it for Prowlarr goes on and sends more.

    listener.py ADDRESS PORT LOGFILE
"""
import socket
import sys
import threading

log = open(sys.argv[3], "a", buffering=1)


def serve(c):
    first = ""
    try:
        with c:
            c.settimeout(3)
            while data := c.recv(65535):
                if not first:
                    first = data.split(b"\r\n")[0].decode("latin1")
                c.sendall(b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\nConnection: close\r\n\r\n[]")
                break
    except OSError:
        pass
    log.write((" ".join(first.split("?")[0].split()[:2]) or "nothing") + "\n")


s = socket.create_server((sys.argv[1], int(sys.argv[2])))
while True:
    threading.Thread(target=serve, args=(s.accept()[0],), daemon=True).start()
