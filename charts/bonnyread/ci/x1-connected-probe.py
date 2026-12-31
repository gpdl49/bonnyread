"""Exercise both IP families and the real resolver inside the qBittorrent container."""

import concurrent.futures
import socket
import sys

label = sys.argv[1]


def send(address, port, transport):
    family = socket.AF_INET6 if ":" in address else socket.AF_INET
    with socket.socket(family, transport) as client:
        client.settimeout(0.8)
        try:
            client.connect((address, port))
            client.sendall(label.encode())
        except OSError:
            pass  # Receipt at the listener decides whether traffic passed.


def resolve():
    try:
        socket.getaddrinfo(f"{label}.ci.test.", None, socket.AF_INET)
    except socket.gaierror:
        pass


with concurrent.futures.ThreadPoolExecutor() as workers:
    for host in ("44.3.0.9", "2001:4860:1234::9"):
        workers.submit(send, host, 19001, socket.SOCK_STREAM)
        workers.submit(send, host, 19002, socket.SOCK_DGRAM)
    workers.submit(resolve)
