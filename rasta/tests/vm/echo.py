"""The task: answers each peer on one port, over TCP and UDP and over both
families, with the address that it sees, and then sends TCP bytes back."""

import socket
import sys
import threading

port = int(sys.argv[1])


def tcp(listener):
    def serve(conn, peer):
        with conn:
            conn.sendall(f"tcp {peer[0]}\n".encode())
            while data := conn.recv(65536):
                conn.sendall(data)

    while True:
        threading.Thread(target=serve, args=listener.accept(), daemon=True).start()


def udp(sock):
    while True:
        data, peer = sock.recvfrom(65536)
        sock.sendto(f"udp {peer[0]} ".encode() + data, peer)


for family, any_ in ((socket.AF_INET, "0.0.0.0"), (socket.AF_INET6, "::")):
    for kind, serve in ((socket.SOCK_STREAM, tcp), (socket.SOCK_DGRAM, udp)):
        s = socket.socket(family, kind)
        if family == socket.AF_INET6:
            s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        s.bind((any_, port))
        if kind == socket.SOCK_STREAM:
            s.listen(512)
        threading.Thread(target=serve, args=(s,), daemon=True).start()
print("listening", flush=True)
threading.Event().wait()
