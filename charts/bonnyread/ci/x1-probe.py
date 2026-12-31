"""Attempt TCP, UDP and real-format DNS from the unprivileged qBittorrent pod."""

import socket
import sys

dns_query = bytes.fromhex("000101000001000000000000") + b"\x07tracker\x07invalid\x00\x00\x01\x00\x01"
for address in sys.argv[1:]:
    family = socket.AF_INET6 if ":" in address else socket.AF_INET
    for transport, port in ((socket.SOCK_STREAM, 19001), (socket.SOCK_DGRAM, 19002),
                            (socket.SOCK_DGRAM, 53), (socket.SOCK_STREAM, 53)):
        with socket.socket(family, transport) as client:
            client.settimeout(0.5)
            try:
                client.connect((address, port))
                if port == 53 and transport == socket.SOCK_STREAM:
                    client.sendall(len(dns_query).to_bytes(2, "big") + dns_query)
                else:
                    client.sendall(dns_query if port == 53 else b"ci-probe")
            except OSError:
                # The receiver is the oracle, including for UDP send success.
                pass
