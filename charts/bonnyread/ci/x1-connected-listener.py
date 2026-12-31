"""Record the source of real traffic that reaches the kind node's test addresses."""

import ipaddress
import selectors
import socket

selector = selectors.DefaultSelector()
addresses = [
    (socket.AF_INET, "44.3.0.9", "1.1.1.1"),
    (socket.AF_INET6, "2001:4860:1234::9", "2606:4700:4700::1111"),
]
for family, target, resolver in addresses:
    for kind, addr, port, transport in [
        ("tcp", target, 19001, socket.SOCK_STREAM),
        ("udp", target, 19002, socket.SOCK_DGRAM),
        ("dns", resolver, 53, socket.SOCK_DGRAM),
    ]:
        server = socket.socket(family, transport)
        server.bind((addr, port))
        if transport == socket.SOCK_STREAM:
            server.listen()
        selector.register(server, selectors.EVENT_READ, kind)

print("ready", flush=True)
while True:
    for event, _ in selector.select():
        server = event.fileobj
        kind = event.data
        if kind == "tcp":
            client, source = server.accept()
            with client:
                client.settimeout(0.5)
                try:
                    label = client.recv(256).decode()
                except (TimeoutError, UnicodeDecodeError):
                    continue
        elif kind == "udp":
            payload, source = server.recvfrom(256)
            label = payload.decode(errors="replace")
        else:
            request, source = server.recvfrom(4096)
            end = request.find(b"\0", 12)
            if end < 0 or end + 5 > len(request):
                continue
            parts = request[12:end].split(b"\x02ci\x04test")
            if len(parts) != 2 or parts[1]:
                continue  # Only record test-owned names.
            label = parts[0][1:].decode(errors="replace")
            # A real DNS answer for the qBittorrent container's getaddrinfo.
            header = request[:2] + bytes.fromhex("81800001000100000000")
            answer = bytes.fromhex("c00c00010001000000000004") + ipaddress.IPv4Address("192.0.2.10").packed
            server.sendto(header + request[12:end + 5] + answer, source)
        if label:
            family = "ipv4" if server.family == socket.AF_INET else "ipv6"
            print(f"{label} {family}/{kind} {source[0]}", flush=True)
