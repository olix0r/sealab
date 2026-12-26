"""A peer: `peer.py PROTO SOURCE DEST PORT` prints what the task says of this
peer, or `refused` or `silent`. `many` and `bulk` load the port over TCP, and
`forge` sends UDP under a source that this machine does not hold."""

import hashlib
import os
import socket
import struct
import sys
import threading

verb, source, dest, port = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
family = socket.AF_INET6 if ":" in dest else socket.AF_INET


def dial():
    s = socket.socket(family, socket.SOCK_STREAM)
    s.settimeout(10)
    s.bind((source, 0))
    s.connect((dest, port))
    return s, s.makefile("rb")


def udp():
    s = socket.socket(family, socket.SOCK_DGRAM)
    s.settimeout(3)
    s.bind((source, 0))
    s.connect((dest, port))
    s.send(b"hello")
    return s.recv(2000).decode()


def many():
    """300 connections at once, each with its own bytes back."""
    held = [dial() for _ in range(300)]
    good = 0
    for i, (s, r) in enumerate(held):
        r.readline()
        s.sendall(f"{i}\n".encode())
    for i, (s, r) in enumerate(held):
        good += r.readline() == f"{i}\n".encode()
    return f"many {good}"


def bulk():
    """256 MiB there and back on one connection."""
    s, r = dial()
    r.readline()
    block, count = os.urandom(1 << 20), 256
    sent, got = hashlib.sha256(), hashlib.sha256()

    def send():
        for _ in range(count):
            sent.update(block)
            s.sendall(block)
        s.shutdown(socket.SHUT_WR)

    t = threading.Thread(target=send)
    t.start()
    while data := r.read(1 << 20):
        got.update(data)
    t.join()
    return "bulk same" if sent.digest() == got.digest() else "bulk differs"


def forge():
    """A UDP datagram whose IP header names `source`. It needs CAP_NET_RAW."""
    data = b"forged"
    head = struct.pack("!HHHH", 5353, port, 8 + len(data), 0)
    ip = struct.pack(
        "!BBHHHBBH4s4s",
        0x45, 0, 28 + len(data), 1, 0, 64, 17, 0,
        socket.inet_aton(source), socket.inet_aton(dest),
    )
    s = socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_RAW)
    s.sendto(ip + head + data, (dest, port))
    return "forged"


def tcp():
    s, r = dial()
    return r.readline().decode().strip()


try:
    print({"tcp": tcp, "udp": udp, "many": many, "bulk": bulk, "forge": forge}[verb]())
except (ConnectionResetError, ConnectionRefusedError):
    print("refused")
except TimeoutError:
    print("silent")
