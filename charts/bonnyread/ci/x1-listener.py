"""Record receipt of probe packets over the ordinary pod network."""

import selectors
import socket

registry = selectors.DefaultSelector()
for family, address, label in ((socket.AF_INET, "0.0.0.0", "ipv4"),
                               (socket.AF_INET6, "::", "ipv6")):
    for transport, port, kind in ((socket.SOCK_STREAM, 19001, "tcp"),
                                  (socket.SOCK_DGRAM, 19002, "udp"),
                                  (socket.SOCK_DGRAM, 53, "dns-udp"),
                                  (socket.SOCK_STREAM, 53, "dns-tcp")):
        listener = socket.socket(family, transport)
        if family == socket.AF_INET6:
            listener.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
        listener.bind((address, port))
        if transport == socket.SOCK_STREAM:
            listener.listen()
        registry.register(listener, selectors.EVENT_READ, f"{label}/{kind}")
print("ready", flush=True)

# Receiving an ordinary TCP connection is already a leak, even with no payload.
while True:
    for key, _ in registry.select():
        listener = key.fileobj
        if listener.type == socket.SOCK_STREAM:
            connection, _ = listener.accept()
            connection.close()
        else:
            listener.recvfrom(4096)
        print(key.data, flush=True)
