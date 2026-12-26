# The probes of walk.sh, for the inside of a task. usage: probe KIND ARG...
import socket, sys, time
kind, args = sys.argv[1], sys.argv[2:]
if kind == "tcp":        # tcp HOST PORT: one connection, and how long a failure takes
    t = time.time()
    try:
        socket.create_connection((args[0], int(args[1])), 5)
        print("tcp %s:%s connects" % tuple(args))
    except OSError as e:
        print("tcp %s:%s fails after %d ms: %s" % (args[0], args[1], (time.time() - t) * 1000, e.strerror or e))
elif kind == "lookup":   # lookup NAME
    try:
        print("%s is %s" % (args[0], socket.gethostbyname(args[0])))
    except OSError:
        print("%s has no address" % args[0])
elif kind == "ntp":      # ntp NAME: one question of NTP over UDP
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(5)
    try:
        s.sendto(b"\x1b" + bytes(47), (socket.gethostbyname(args[0]), 123))
        print("ntp %s answers with %d bytes" % (args[0], len(s.recv(100))))
    except OSError as e:
        print("ntp %s fails: %s" % (args[0], e.strerror or e))
elif kind == "serve":    # serve PORT: tells each peer how the task sees it
    s = socket.socket()
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", int(args[0])))
    s.listen()
    print("listening", flush=True)
    while True:
        c, peer = s.accept()
        c.sendall(("the task sees its peer as %s" % peer[0]).encode())
        c.close()
elif kind == "knock":    # knock PORT: on the host, one connection to the task's claimed port
    try:
        c = socket.create_connection(("127.0.0.1", int(args[0])), 2)
        said = c.recv(100)
        print("the host connects: " + (said.decode() if said else "closed with no byte"))
    except ConnectionResetError:
        print("the host connects: reset")
    except OSError as e:
        print("the host connects: fails: %s" % (e.strerror or e))
