"""Calls to the services of a sealab realm, from a task.

call(NAME, ENDPOINT, BODY) makes one call and gives the decoded answer.
stream(NAME, ENDPOINT, BODY) makes one call whose answer is NDJSON and gives
each line as a decoded object, as it comes.
A service of the system is found by its path, such as /sys/task, when the path
describes its protocol, and by its name, such as sealab.task, otherwise: NAME
can be either. Any other NAME is a name or a path that the module calls as it
is.
names() gives what GET / gives: about, realm, services, images, networks, devices
and volumes.
span(NAME) is a span of the task's trace, sent at its end.
s.set(KEY, VALUE) states a fact of the span s as an attribute.
serve(NAME, DESCRIPTION, ENDPOINTS) serves the name NAME, in a task of
`--serve NAME` or of a daemon of it, with an Endpoint(FN, DESCRIPTION) for each endpoint.
caller() is the realm path of the caller, in a function that serve calls.
rest() is what follows the endpoint in the path of the call.
An error is a sealab.Error with code, message and status.
A nonempty SEALAB_CONNECT switches call, stream, names and serve to the protocol
sealab.olix0r.net/connect/v1 (docs/reference/connect.md). A call then asks the
Linker for NAME and speaks HTTP/1.1 to its server on the connection, which the
next call of NAME reuses; the standard library has no HTTP/2. serve binds a
socket that takes one delivery for each connection of a client, and names()
gives what List of /sys/service gives.
The module imports the standard library alone.
"""

import contextvars
import http.client
import http.server
import io
import json
import math
import os
import re
import socket
import socketserver
import sys
import threading
import time
import traceback

# The socket of a task, where the Runner puts it. internal/cli, socketPath,
# takes it too, when SEALAB_SOCKET is empty and the file exists. The module
# does not check that it exists: a missing socket is an error of the call.
_TASK_SOCKET = "/run/sealab/sealab.sock"

# Where a span sends itself: the address of OTLP that the proxy of a task
# serves, and relays to the realm's telemetry service (docs/reference/agents.md, "The
# proxy"). On a host, whatever listens there gets the span.
_OTLP = ("127.0.0.1", 4318)

# The bound in seconds of the whole send at the end of a span, from the
# connect to the status line of the answer. The telemetry service waits up to
# 5 seconds for its next receiver before it answers. The span of a delivered
# call, which goes on a connection to /telemetry/write, has it for each step.
_OTLP_TIMEOUT = 10

# The most bytes of a span's name, the most that the telemetry service keeps
# of a span's name.
_MAX_NAME = 256

# The most bytes of an attribute's value that a span sends, the most that the
# view of a span shows of a value, and the most keys that a span takes.
_MAX_VALUE = 4096
_MAX_KEYS = 64

# A trace context of W3C Trace Context, version 00, as the Linker reads it:
# lower-case hexadecimal, and ids that are not all zero (service,
# ParseTraceParent).
_TRACEPARENT = re.compile(r"00-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})")

# The span that encloses the running code, or None. A context
# variable, and no global: each thread and each task of asyncio has its own.
_current = contextvars.ContextVar("sealab_span", default=None)

# The realm path of the caller of the call that serve answers, or None.
_caller = contextvars.ContextVar("sealab_caller", default=None)

# What follows the endpoint in the path of the call that serve answers, or None.
_rest = contextvars.ContextVar("sealab_rest", default=None)

# The services of the system that the module looks up: the path, today's name
# and the protocol of each.
_SYSTEM = (
    ("/sys/realm", "sealab.realm", "sealab.olix0r.net/realm/v1"),
    ("/sys/task", "sealab.task", "sealab.olix0r.net/task/v1"),
    ("/sys/volume", "sealab.volume", "sealab.olix0r.net/volume/v1"),
    ("/telemetry/write", "sealab.telemetry.write", "opentelemetry.io/otlp/v1"),
    ("/telemetry/read", "sealab.telemetry.read", "sealab.olix0r.net/telemetry/v1"),
)

# The name found for each service of the system, by its socket and its path.
_found = {}
# A lock for each socket and path, held while the module asks, so the lookup of
# one service waits for no lookup of another.
_asking = {}

# The codes of docs/realm-contract.md, "Errors", with their statuses. A client
# reads any other code as internal.
_STATUS = {
    "invalid_argument": 400,
    "not_found": 404,
    "already_exists": 409,
    "internal": 500,
    "unavailable": 503,
    "unknown": 500,
}

# The most bytes of UTF-8 of the message of an error that serve writes, as
# maxMessage of the package service bounds those of Go: a longer message is cut
# at a whole character and ends with an ellipsis.
_MAX_MESSAGE = 4 << 10


class Error(Exception):
    """An error of a call. status is None when no whole answer came."""

    def __init__(self, code, message, status=None):
        super().__init__(code, message, status)
        self.code = code
        self.message = message
        self.status = status

    def __str__(self):
        return "%s: %s" % (self.code, self.message)


# The most bytes of the head of the answer to an ask, and of the body of a
# refusal: a message has at most 4 KiB, and its form in JSON is longer.
_MAX_HEAD = 8 << 10
_MAX_REFUSAL = 64 << 10

# The switched connection of each service that waits for its next call, by
# process, socket and path of the ask. A child of a fork has its parent's, and
# must not use them.
_idle = {}


def _switched():
    """Whether the module speaks connect/v1."""
    return os.environ.get("SEALAB_CONNECT", "") != ""


class _Connection(http.client.HTTPConnection):
    """A connection to the socket of the task. With a target it asks for that
    name, and then is a connection to its server."""

    def __init__(self, path, target=None, traceparent=None, timeout=None):
        super().__init__("sealab")
        self._path = path
        self.target = target
        self._traceparent = traceparent
        self._wait = timeout

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            if self._wait is not None:
                self.sock.settimeout(self._wait)
            self.sock.connect(self._path)
            if self.target is not None:
                self._ask()
        except BaseException:
            self.sock.close()
            raise

    def _ask(self):
        """Ask for the target, and read the answer to the end of its head and
        no byte more: what follows is the server's."""
        head = "GET %s HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\n" % self.target
        if self._traceparent is not None:
            head += "Traceparent: %s\r\n" % self._traceparent
        try:
            self.sock.sendall((head + "\r\n").encode("utf-8", "surrogateescape"))
            answer = bytearray()
            while not answer.endswith(b"\r\n\r\n"):
                byte = self.sock.recv(1)
                if not byte or len(answer) >= _MAX_HEAD:
                    raise ValueError("it has no head")
                answer += byte
            lines = answer.decode("latin-1").split("\r\n")
            status = int(lines[0].split()[1])
            headers = {k.lower(): v.strip() for k, _, v in (line.partition(":") for line in lines[1:] if line)}
            if status != 101:
                left = min(int(headers.get("content-length", 0)), _MAX_REFUSAL)
                body = bytearray()
                while len(body) < left:
                    part = self.sock.recv(left - len(body))
                    if not part:
                        break
                    body += part
                raise _error(status, bytes(body))
        except (OSError, ValueError, IndexError) as e:
            raise Error("unavailable", "no answer to the ask of %s: %s" % (self.target, e)) from None
        # Each server of HTTP takes HTTP/1.1, so h2c needs nothing more.
        wire = headers.get("sealab-wire")
        if wire not in ("h2c", "http/1.1"):
            raise Error("internal", "the connection of %s carries %r, and no HTTP" % (self.target, wire), status)

    def alive(self):
        """Whether the server holds an idle connection open: it has sent no
        byte and no end. It leaves the socket with no wait."""
        try:
            self.sock.settimeout(0)
            self.sock.recv(1, socket.MSG_PEEK)
        except BlockingIOError:
            return True
        except OSError:
            pass
        return False


def _socket():
    return os.environ.get("SEALAB_SOCKET") or _TASK_SOCKET


def _parse_trace(text):
    """The trace context in text as (trace id, span id, flags), or None."""
    m = _TRACEPARENT.fullmatch(text)
    if m is None or m.group(1) == "0" * 32 or m.group(2) == "0" * 16:
        return None
    return m.groups()


def _env_trace():
    """The trace context of TRACEPARENT as (trace id, span id, flags), or None."""
    return _parse_trace(os.environ.get("TRACEPARENT", ""))


def _open_span():
    """The span that encloses the running code and has not ended, or None.

    The context variable can name a span that has ended: a task of asyncio
    that the span made keeps the span in its copy of the context, and spans
    can end out of their order. Such a span is passed over for its outer one.
    """
    s = _current.get()
    while s is not None and s._state != "open":
        s = s._outer
    return s


def _traceparent():
    """The trace header of a call: the enclosing span's, or the environment's."""
    s = _open_span()
    if s is not None:
        return s.traceparent
    t = _env_trace()
    return None if t is None else "00-%s-%s-%s" % t


def _connect(target=None, traceparent=None, timeout=None):
    """A connection to the socket of the task, or with a target one to the
    server of that name: the one that waits, or a new one. It raises an
    unavailable Error for a socket that takes none."""
    sock = _socket()
    if target is not None:
        if any(c <= " " or c == "\x7f" for c in target):
            raise Error("invalid_argument", "%r is no name: it has a space or a control character" % target)
        conn = _idle.pop((os.getpid(), sock, target), None)
        if conn is not None:
            if conn.alive():
                conn.sock.settimeout(socket.getdefaulttimeout() if timeout is None else timeout)
                return conn
            conn.close()
    conn = _Connection(sock, target, traceparent or _traceparent(), timeout)
    try:
        conn.connect()
    except OSError as e:
        conn.close()
        raise Error("unavailable", "cannot reach the socket %s: %s" % (sock, e)) from None
    return conn


def _done(conn, resp):
    """Keep a switched connection whose answer was read whole for the next call
    of its name, one for each name; else close it."""
    if conn.target is not None and resp is not None and resp.isclosed() and not resp.will_close:
        if _idle.setdefault((os.getpid(), conn._path, conn.target), conn) is conn:
            return
    conn.close()


def _send(conn, method, path, body, traceparent=None):
    """Send a request, with the trace header, and give the head of the answer."""
    headers = {} if body is None else {"Content-Type": "application/json"}
    tp = traceparent or _traceparent()
    if tp is not None:
        headers["traceparent"] = tp
    conn.request(method, path, body=body, headers=headers)
    return conn.getresponse()


def _request(method, path, body=None, target=None, **how):
    """The decoded answer of one request. With a target, path is below it, on a
    connection to its server."""
    shown = (target or "") + path
    conn = _connect(target, **how)
    resp = None
    try:
        resp = _send(conn, method, path, body, how.get("traceparent"))
        status, answer = resp.status, resp.read()
    except (OSError, http.client.HTTPException) as e:
        resp = None
        raise Error("internal", "the call of %s broke: %s" % (shown, e), None) from None
    finally:
        _done(conn, resp)
    if status != 200:
        raise _error(status, answer)
    try:
        return json.loads(answer)
    except ValueError as e:
        raise Error("internal", "the answer is not JSON: %s" % e, status) from None


def _error(status, answer):
    try:
        shape = json.loads(answer)
    except ValueError:
        shape = None
    if (
        isinstance(shape, dict)
        and isinstance(shape.get("code"), str)
        and shape["code"] != ""
        and isinstance(shape.get("message"), str)
    ):
        code, message = shape["code"], shape["message"]
        if code not in _STATUS:
            code, message = "internal", '%s (code %s)' % (message, json.dumps(code))
        return Error(code, message, status)
    return Error("internal", answer.decode("utf-8", errors="replace"), status)


def _find(name):
    """The name by which to call NAME.

    For a service of the system, by today's name or by its path, it is the
    path when GET of the path gives a description with the protocol, and
    today's name when it gives another protocol or not_found. The module asks
    once in a process for each socket. Any other error is raised.
    """
    for path, today, protocol in _SYSTEM:
        if name == path or name == today:
            break
    else:
        return name
    key = (_socket(), path)
    # setdefault is atomic, so two threads get the same lock.
    with _asking.setdefault(key, threading.Lock()):
        if key not in _found:
            try:
                d = _describe(path)
            except Error as e:
                if e.code != "not_found":
                    raise
                d = None
            _found[key] = path if isinstance(d, dict) and d.get("protocol") == protocol else today
        return _found[key]


def _describe(path):
    """What GET of the path of a service of the system gives. A switched module
    asks /sys/service, and the service itself in a realm that does not hold it."""
    if not _switched():
        return _request("GET", path)
    try:
        return call("/sys/service", "Describe", {"service": path})
    except Error as e:
        if e.code != "not_found":
            raise
    return _request("GET", "/", target=path)


def _route(name, endpoint):
    """(path, target) of a call of NAME's ENDPOINT, as _request takes them."""
    name = _find(name).lstrip("/")
    if _switched():
        return "/%s" % endpoint, "/" + name
    return "/%s/%s" % (name, endpoint), None


def call(name, endpoint, body):
    """Call NAME's ENDPOINT with BODY as JSON, and give the decoded answer."""
    path, target = _route(name, endpoint)
    return _request("POST", path, json.dumps(body).encode(), target)


# The most bytes of a line of a stream, without its newline. It is the bound
# that the services state for a line.
_MAX_LINE = 2 << 20

# The most bytes that one read of a stream takes from the socket.
_PART = 64 << 10


def stream(name, endpoint, body):
    """Call NAME's ENDPOINT with BODY, and give each line of its NDJSON answer.

    A generator: each line comes as a decoded object, as it arrives, and the
    module holds at most 64 KiB of the answer beyond the line. It gives an
    empty object as any other line, and knows no line of an error: what a line
    means is the service's.

    The call is made at the first step of the loop, and not before: an error
    before the first line is raised there. A sealab.Error is raised, as call
    raises it, for a status other than 200, an answer that is not of the
    content type application/x-ndjson, a line that is not one JSON object, a
    line above 2 MiB, and an answer that is cut. So a loop that ends with no
    exception has seen the whole answer.

    The connection closes when the generator ends, when it is closed, and when
    the caller leaves the loop by an exception. Switched, a connection whose
    answer was read whole stays open for the next call of NAME. A program that
    keeps the generator and leaves the loop with break closes it with .close().
    """
    below, target = _route(name, endpoint)
    path = (target or "") + below
    payload = json.dumps(body).encode()
    conn = _connect(target)
    whole = None
    try:
        try:
            resp = _send(conn, "POST", below, payload)
            if resp.status != 200:
                raise _error(resp.status, resp.read(1 << 20))
        except (OSError, http.client.HTTPException) as e:
            raise Error("internal", "the call of %s broke: %s" % (path, e), None) from None
        kind = resp.getheader("Content-Type", "").split(";")[0].strip().lower()
        if kind != "application/x-ndjson":
            raise Error("internal", "the answer has the content type %r, and a stream has application/x-ndjson" % kind, resp.status)
        buf = bytearray()
        scanned = 0
        while True:
            end = buf.find(b"\n", scanned)
            if end < 0:
                scanned = len(buf)
                if scanned > _MAX_LINE:
                    raise Error("internal", "a line of the answer of %s is above 2 MiB" % path, resp.status)
                # read1 waits for a byte and takes what has arrived, so a line
                # is given as soon as it is whole.
                try:
                    part = resp.read1(_PART)
                except (OSError, http.client.HTTPException) as e:
                    raise Error("internal", "the answer of %s was cut: %s" % (path, e), resp.status) from None
                if part:
                    buf += part
                    continue
                # http.client does not raise for a counted answer that ends
                # short, and leaves length above 0.
                if buf or resp.length:
                    raise Error("internal", "the answer of %s was cut" % path, resp.status)
                whole = resp
                return
            if end > _MAX_LINE:
                raise Error("internal", "a line of the answer of %s is above 2 MiB" % path, resp.status)
            line = bytes(buf[:end])
            del buf[: end + 1]
            scanned = 0
            try:
                obj = json.loads(line)
            except ValueError as e:
                raise Error("internal", "a line of the answer of %s is not JSON: %s" % (path, e), resp.status) from None
            if not isinstance(obj, dict):
                raise Error("internal", "a line of the answer of %s is not one JSON object" % path, resp.status)
            yield obj
    finally:
        _done(conn, whole)


def names():
    """Give the object that GET / gives, or switched, that List of
    /sys/service gives."""
    if _switched():
        return call("/sys/service", "List", {})
    return _request("GET", "/")


class span:
    """A span, as a context manager: with sealab.span("NAME") as s: ...

    The outermost span is a child of the span of TRACEPARENT: it has that
    trace id and that span as its parent, and no link. With no valid
    TRACEPARENT it is the root of a trace of its own. A span inside a span is
    a child of it, in the same trace. Each call inside a span carries the
    span's trace context, and s.traceparent gives it, for a program that the
    span starts: such a program has the environment's TRACEPARENT unless the
    caller passes s.traceparent in its place.

    At its end the span sends itself as OTLP to 127.0.0.1:4318, which the
    proxy of a task relays to the realm's telemetry service; the span of a
    delivered call goes to /telemetry/write (serve). The send is best
    effort, and no error of it reaches the caller. It waits at most
    _OTLP_TIMEOUT seconds in all, and for the span of a delivered call at most
    that long for each step. A span object is entered once.

    s.set(KEY, VALUE) states an attribute of the span, between the entry and
    the end. The attributes are the program's word, and the operator reads
    them: a program sets no secret.
    """

    def __init__(self, name):
        if not isinstance(name, str):
            raise TypeError("the name of a span is a str, not %s" % type(name).__name__)
        self.name = _cut(name, _MAX_NAME)
        self.traceparent = None
        # The trace context that the outermost span is a child of, in place of
        # the environment's: serve sets it from the header of a call.
        self._remote = None
        # The trace context of a span that this one links, with the attribute
        # sealab.connection, or None. A span of a call with a link states the
        # status of the answer and the bytes of both bodies. serve sets one for
        # a call of a delivered connection.
        self._link = None
        # True for a span that ends with no error though an exception ends it,
        # and for one that ends with an error whatever ends it.
        self._quiet = False
        self._failed = False
        # The kind and the scope, and the service.name of the resource, else
        # that of the process. serve sets them for a delivered connection.
        self._kind = 1
        self._scope = "sealab"
        self._service = None
        self._state = "new"
        self._attributes = {}

    def set(self, key, value):
        """State the attribute KEY of the span as VALUE, a str, bool, int or float.

        A second set of a key replaces the value. A wrong type raises
        TypeError, and a span that is not open raises RuntimeError. Nothing
        else raises: a text is cut (_MAX_NAME bytes of a key, _MAX_VALUE of a
        value), an int outside 64 bits and a float that is not finite go out
        as text, and a key above the _MAX_KEYS-th is dropped.
        """
        if not isinstance(key, str):
            raise TypeError("the key of an attribute is a str, not %s" % type(key).__name__)
        if key == "":
            raise TypeError("the key of an attribute is not empty")
        if not isinstance(value, (str, bool, int, float)):
            raise TypeError("the value of an attribute is a str, bool, int or float, not %s" % type(value).__name__)
        if self._state != "open":
            raise RuntimeError("a span takes attributes between its entry and its end")
        key = _cut(key, _MAX_NAME)
        if key not in self._attributes and len(self._attributes) >= _MAX_KEYS:
            return
        self._attributes[key] = _value(value)

    def __enter__(self):
        if self._state != "new":
            raise RuntimeError("a span is entered once")
        self._state = "open"
        outer = _open_span()
        self._outer = outer
        if outer is None:
            env = self._remote or _env_trace()
            if env is None:
                self._trace, self._parent, self._flags = _new_id(16), None, "01"
            else:
                self._trace, self._parent, self._flags = env
        else:
            self._trace, self._parent, self._flags = outer._trace, outer._span, outer._flags
        self._span = _new_id(8)
        self.traceparent = "00-%s-%s-%s" % (self._trace, self._span, self._flags)
        self._start = time.time_ns()
        self._clock = time.monotonic_ns()
        _current.set(self)
        return self

    def __exit__(self, kind, value, tb):
        if self._state != "open":
            return False
        self._state = "ended"
        took = time.monotonic_ns() - self._clock
        # An ended span holds the nearest span outside it that is still
        # open, and no ended one: spans that overlap, as two generators
        # with a span around a yield, would else make a chain of ended spans
        # that grows with each span. _open_span walks from an ended span to
        # that one.
        outer = self._outer
        while outer is not None and outer._state != "open":
            outer = outer._outer
        self._outer = outer
        # The context variable goes back to the nearest span that is still
        # open, when it names this span. It names another one when spans end
        # out of their order, or when the span ends in another context, as a
        # generator that another thread closes: _open_span then passes over
        # this span, which has ended.
        if _current.get() is self:
            _current.set(_open_span())
        # SystemExit and KeyboardInterrupt end the process: the span sends
        # nothing, so that the end waits for no receiver. Under asyncio.run
        # an interrupt reaches a span in a task as CancelledError, which is
        # also the cancel of one task; the span sends then, and waits up to
        # _OTLP_TIMEOUT for a receiver that does not answer.
        if kind is not None and issubclass(kind, (KeyboardInterrupt, SystemExit)):
            return False
        # Everything that the span needs is made inside the guard: no error
        # of the span's own takes the place of the body's exception.
        try:
            self._send(self._span_of(kind, took))
        except Exception:
            pass
        return False

    def _send(self, sp):
        _export(_otlp(sp, self._service or _service_name(), self._scope), self.traceparent)

    def _span_of(self, kind, took):
        sp = {
            "traceId": self._trace,
            "spanId": self._span,
            "name": self.name,
            "kind": self._kind,
            "startTimeUnixNano": str(self._start),
            "endTimeUnixNano": str(self._start + took),
        }
        if self._parent is not None:
            sp["parentSpanId"] = self._parent
        attributes = dict(self._attributes)
        # An exception that is no Exception ends the span with no error:
        # GeneratorExit, and the cancel of a task of asyncio.
        if kind is not None and issubclass(kind, Exception) and not self._quiet:
            name = str(kind.__qualname__)
            module = kind.__module__
            if isinstance(module, str) and module not in ("", "builtins", "__main__"):
                name = module + "." + name
            sp["status"] = {"code": 2}
            attributes["error.type"] = {"stringValue": _cut(name, _MAX_NAME)}
        if self._failed:
            sp["status"] = {"code": 2}
        if self._link is not None:
            trace, linked = self._link[:2]
            sp["links"] = [
                {"traceId": trace, "spanId": linked, "attributes": [{"key": "sealab.connection", "value": {"boolValue": True}}]}
            ]
        if attributes:
            sp["attributes"] = [{"key": k, "value": v} for k, v in attributes.items()]
        return sp


def _value(value):
    """value as the AnyValue of OTLP's JSON, cut to _MAX_VALUE bytes if text."""
    # A bool is an int in Python, and is no int here.
    if isinstance(value, bool):
        return {"boolValue": bool(value)}
    if isinstance(value, int):
        value = int(value)
        if -(1 << 63) <= value < (1 << 63):
            return {"intValue": str(value)}
        # str of a huge int raises ValueError above a limit of digits; hex
        # has none.
        try:
            value = str(value)
        except ValueError:
            value = hex(value)
    elif isinstance(value, float):
        value = float(value)
        if math.isfinite(value):
            return {"doubleValue": value}
        value = str(value)
    return {"stringValue": _cut(value, _MAX_VALUE)}


def _new_id(size):
    """An id of size random bytes in hexadecimal, not all zeros."""
    while True:
        b = os.urandom(size)
        if any(b):
            return b.hex()


def _cut(text, most):
    """text as UTF-8, cut to at most most bytes at a whole character.

    A lone surrogate, which UTF-8 cannot hold, becomes U+FFFD.
    """
    whole = text.encode("utf-16", "surrogatepass").decode("utf-16", "replace")
    return whole.encode("utf-8")[:most].decode("utf-8", "ignore")

def _service_name():
    name = os.environ.get("OTEL_SERVICE_NAME", "")
    if name:
        return name
    exe = os.path.basename(sys.executable or "")
    return "unknown_service:" + exe if exe else "unknown_service"


def _otlp(span, service, scope):
    """The export of one span, in OTLP's JSON."""
    return json.dumps({
        "resourceSpans": [{
            "resource": {"attributes": [
                {"key": "service.name", "value": {"stringValue": service}},
            ]},
            "scopeSpans": [{"scope": {"name": scope}, "spans": [span]}],
        }],
    }).encode()


def _export(body, traceparent):
    """Send body to _OTLP as OTLP over HTTP in JSON, and read the status line.

    The export names the span's own trace context, so that the telemetry
    service finds the span in the trace that it has and moves nothing: a span
    of a trace of its own is not moved into the task's trace.

    One deadline bounds the whole send, and the read takes at most 1024 bytes:
    the answer says nothing that the span needs. http.client bounds each read
    of the socket alone, so a receiver that answers one byte at a time would
    hold the span without end.
    """
    host, port = _OTLP
    deadline = time.monotonic() + _OTLP_TIMEOUT

    def left():
        t = deadline - time.monotonic()
        if t <= 0:
            raise TimeoutError("the send of a span took too long")
        return t

    head = (
        "POST /v1/traces HTTP/1.1\r\nHost: %s:%d\r\nContent-Type: application/json\r\n"
        "traceparent: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n" % (host, port, traceparent, len(body))
    ).encode()
    sock = socket.create_connection((host, port), timeout=left())
    try:
        sock.settimeout(left())
        sock.sendall(head + body)
        got = b""
        while b"\n" not in got and len(got) < 1024:
            sock.settimeout(left())
            part = sock.recv(1024 - len(got))
            if not part:
                break
            got += part
    finally:
        sock.close()



# A label and a service name, as docs/realm-contract.md, "Names", has them.
# A served name is one of the two. A label has at most _MAX_LABEL bytes, and
# any served name at most _MAX_SERVE_NAME, which fits a socket: 107 less
# "/run/sealab/serve/" and ".sock".
_LABEL = re.compile(r"[a-z]([a-z0-9-]*[a-z0-9])?")
_MAX_LABEL = 63
_SERVICE_NAME = re.compile(r"[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)*")
_ENDPOINT_NAME = re.compile(r"[A-Za-z][A-Za-z0-9_]*")
_MAX_SERVE_NAME = 84
# A realm path: "/", or one or more "/ID" with an id of 1 to 32 of [a-z0-9].
_REALM_PATH = re.compile(r"/|(/[a-z0-9]{1,32})+")

# A protocol, as "Requests" of the contract has it.
_PROTOCOL = re.compile(
    r"[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(/[a-z][a-z0-9-]*)+/v[0-9]+"
)
_MAX_PROTOCOL = 128

# The most bytes of the body of a call, the bound of every service.
_MAX_BODY = 1 << 20
# After each error answer, which ends the connection and may leave the body
# unread, serve waits this long for the client to close, and discards at most
# this many bytes meanwhile.
_DRAIN_TIME = 0.5
_DRAIN_BYTES = 4 * _MAX_BODY
# The time that a read of a connection may wait, so that a sender that stalls
# holds a thread for no longer.
_CONN_TIMEOUT = 30.0
# The Linker opens a connection for each call, up to 256 open calls into one name,
# and switched, a delivery for each connection of a client.
_BACKLOG = 256
# The most delivered connections that serve holds at once: the Linker sees none
# end, so the server bounds them.
_MAX_CONNECTIONS = 256

# The messages of a delivery (docs/reference/connect.md, "The server's side").
_CONNECT, _ACCEPT, _REFUSE, _SWITCHED = 1, 2, 3, 4
_HTTP11 = 2
_MAX_CONNECT = 11454


class _Record:
    """What a CONNECT says of one connection, but for its descriptor."""

    def __init__(self, message):
        """Read the message, or raise ValueError for one that is cut or breaks
        a bound."""
        if len(message) < 73 or message[0] != _CONNECT or message[72] > 1:
            raise ValueError("it is no CONNECT")
        self.trace = _parse_trace(message[17:72].decode("ascii"))
        at = 73

        def string(most, least=0):
            nonlocal at
            size = int.from_bytes(message[at:at + 2], "big")
            value = message[at + 2:at + 2 + size]
            if at + 2 > len(message) or len(value) != size or not least <= size <= most:
                raise ValueError("a string is cut or breaks its bound")
            at += 2 + size
            return value

        self.caller = string(1024, 1).decode("ascii")
        self.name = string(107, 1).decode("utf-8", "surrogateescape")
        self.rest = string(1024).decode("utf-8", "surrogateescape")
        string(1024)  # The label of a bridge grants nothing.
        self.early = string(8192)
        if at != len(message) or self.trace is None or _REALM_PATH.fullmatch(self.caller) is None or self.rest[:1] not in ("", "/"):
            raise ValueError("a field breaks its form")


def _take(delivery):
    """(record, client) of the CONNECT of a delivery: client is the socket of
    its one descriptor. A delivery that breaks the form raises ValueError, and
    no descriptor of it stays open."""
    message, ancillary, flags, _ = delivery.recvmsg(_MAX_CONNECT + 1, socket.CMSG_SPACE(16), socket.MSG_CMSG_CLOEXEC)
    fds = []
    for level, kind, data in ancillary:
        if level == socket.SOL_SOCKET and kind == socket.SCM_RIGHTS:
            fds += [int.from_bytes(data[i:i + 4], sys.byteorder) for i in range(0, len(data) - len(data) % 4, 4)]
    try:
        if len(fds) != 1 or flags & (socket.MSG_TRUNC | socket.MSG_CTRUNC):
            raise ValueError("it does not carry one CONNECT with one descriptor")
        record = _Record(message)
        client = socket.socket(fileno=fds[0])
    except BaseException:
        for fd in fds:
            os.close(fd)
        raise
    client.setblocking(True)
    return record, client


def _packed(text, most):
    raw = _cut(text, most).encode()
    return len(raw).to_bytes(2, "big") + raw


class _Early(io.RawIOBase):
    """The stream of a delivered connection: the bytes that the Linker read,
    then those of the socket."""

    def __init__(self, early, sock):
        self._early = early
        self._sock = sock

    def readable(self):
        return True

    def readinto(self, buf):
        if not self._early:
            return self._sock.recv_into(buf)
        part, self._early = self._early[:len(buf)], self._early[len(buf):]
        buf[:len(part)] = part
        return len(part)


class Endpoint:
    """An endpoint that serve offers: FN takes the body of a call as a dict and
    gives a dict.

    The schemas are JSON Schema objects, both or neither: the input schema
    has "type": "object". EXAMPLES is a list of {"input": ..., "output": ...},
    and is [] on an endpoint with schemas when not given. An endpoint with no
    schemas has no examples. The Linker refuses a description that breaks
    these rules. serve checks no body against a schema, but that it is an
    object.

    With TAKES_REST, the endpoint takes a path below its own, which rest()
    gives. Without it, such a path answers not_found.
    """

    def __init__(self, fn, description, input_schema=None, output_schema=None, examples=None, takes_rest=False):
        if not callable(fn):
            raise TypeError("the function of an endpoint is callable")
        if not isinstance(description, str):
            raise TypeError("the description of an endpoint is a str")
        if (input_schema is None) != (output_schema is None):
            raise ValueError("an endpoint has both schemas or neither")
        if input_schema is None:
            if examples is not None:
                raise ValueError("an endpoint with no schemas has no examples")
        else:
            if not isinstance(input_schema, dict) or input_schema.get("type") != "object":
                raise ValueError('the input schema is a dict with "type": "object"')
            if not isinstance(output_schema, dict):
                raise ValueError("the output schema is a dict")
            if examples is None:
                examples = []
        self.fn = fn
        self.description = description
        self.input_schema = input_schema
        self.output_schema = output_schema
        self.examples = examples
        self.takes_rest = takes_rest

    def _described(self, name):
        d = {"name": name, "description": self.description}
        if self.input_schema is not None:
            d["inputSchema"] = self.input_schema
            d["outputSchema"] = self.output_schema
        if self.examples is not None:
            d["examples"] = self.examples
        return d


def _refusal(code, message):
    """(status, body) of the error answer with CODE and MESSAGE."""
    # No endpoint can state unknown, so serve gives it only as internal.
    if code not in _STATUS or code == "unknown":
        code = "internal"
    raw = str(message).encode("utf-8", "surrogatepass")
    if len(raw) > _MAX_MESSAGE:
        cut = _MAX_MESSAGE
        # A byte of the form 10xxxxxx continues a character.
        while cut > 0 and raw[cut] & 0xC0 == 0x80:
            cut -= 1
        message = raw[:cut].decode("utf-8", "surrogatepass") + "\u2026"
    return _STATUS[code], json.dumps({"code": code, "message": message}).encode()


def caller():
    """Give the realm path of the caller, in a function that serve calls.

    It is a str, such as "/k3v9x2ma/p07dq4ze": the ids from below the lowest
    realm that holds both the caller and this daemon, down to the caller's
    task. It is None outside a call, and in a thread that the function starts.
    """
    return _caller.get()


def rest():
    """Give what follows the endpoint in the path, in a function that serve calls.

    It is "a/b" for a POST of /NAME/ENDPOINT/a/b, and "" for a POST of
    /NAME/ENDPOINT. Its bytes are read as UTF-8, and a byte that is none is a
    lone surrogate, as "surrogateescape" gives it. It is None outside a call,
    and in a thread that the function starts.
    """
    return _rest.get()


def serve(name, description, endpoints, *, directory="/run/sealab/serve", protocol=None):
    """Serve the name NAME until the process ends, and give nothing.

    Switched, the socket takes deliveries, and each delivered connection runs
    in its own thread, its calls one after another. The path of a request is
    below NAME and the rest of its CONNECT, the caller is that of its CONNECT
    and not a header, and the span of a call goes to /telemetry/write with a
    link to the span of the connection.

    ENDPOINTS maps each endpoint name to an Endpoint. The socket is
    DIRECTORY/NAME.sock with mode 0666, which the Linker needs for a name that
    a task serves. GET of /NAME gives the description. A path below an
    endpoint that takes a rest goes to it, and rest() gives what follows its
    part. Each call runs in a span named for the endpoint, a child of the
    trace context of the header traceparent, and of the trace of CONNECT when a
    delivered call has no such header. With the switch off, each connection
    runs in its own thread too.

    A function that raises Error answers that error, but the code unknown and
    any code outside the table of "Errors" answer internal. Any other exception
    answers internal with no detail, and its traceback goes to standard error.
    A name that the contract refuses, a protocol that is no reference, and an
    endpoint name that is no name raise ValueError before the socket is made.
    """
    if (
        not isinstance(name, str)
        or len(name.encode("utf-8")) > _MAX_SERVE_NAME
        or not (len(name) <= _MAX_LABEL and _LABEL.fullmatch(name) or _SERVICE_NAME.fullmatch(name))
        or any(name == today for _, today, _ in _SYSTEM)
    ):
        raise ValueError(
            "%r is not a name that a daemon or a task serves: it is a label, which is a lower-case letter, "
            "then lower-case letters, digits or -, with a letter or a digit last, of at most 63 bytes, or a name "
            "of the earlier form, of at most 84 bytes, which is parts joined by dots, each a letter and then "
            "letters, digits and underscores, and it is not read as a path of the system" % (name,)
        )
    if protocol is not None and (
        not isinstance(protocol, str) or len(protocol) > _MAX_PROTOCOL or _PROTOCOL.fullmatch(protocol) is None
    ):
        raise ValueError("%r is not a reference of a protocol" % (protocol,))
    for key, ep in endpoints.items():
        if not isinstance(key, str) or _ENDPOINT_NAME.fullmatch(key) is None:
            raise ValueError("%r is not the name of an endpoint" % (key,))
        if not isinstance(ep, Endpoint):
            raise TypeError("the endpoint %s is not an Endpoint" % key)
    described = {"service": name, "description": description}
    if protocol is not None:
        described["protocol"] = protocol
    described["endpoints"] = [ep._described(key) for key, ep in endpoints.items()]

    switched = _switched()

    def route(path):
        """(name, Endpoint, rest) of the endpoint of the path, or None.

        An endpoint that takes no rest has no path below it. A rest with an
        empty part, "." or ".." is no path. A query after the rest is no
        part of it.
        """
        prefix = "/" + name + "/"
        if not path.startswith(prefix):
            return None
        key, slash, below = path[len(prefix):].partition("/")
        below = below.partition("?")[0]
        if slash and any(p in ("", ".", "..") for p in below.split("/")):
            return None
        ep = endpoints.get(key)
        if ep is None or (slash and not ep.takes_rest):
            return None
        return (key, ep, below)

    class Handler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        timeout = _CONN_TIMEOUT
        record = None

        def setup(self):
            super().setup()
            if switched:
                # The record of the delivery comes in the place of the address,
                # which a unix socket does not have.
                self.record = self.client_address
                self.rfile = io.BufferedReader(_Early(self.record.early, self.connection))

        def log_message(self, *args):
            pass

        def parse_request(self):
            """Read the path as UTF-8, with each of its bytes."""
            words = self.raw_requestline.split(b" ")
            if len(words) != 3 or words[1].isascii():
                if not super().parse_request():
                    return False
                return self._below()
            # http.server reads the line as Latin-1 and splits it at each
            # space of that text, such as the byte 0x85, so it gets no path.
            self.raw_requestline = b" ".join((words[0], b"/", words[2]))
            if not super().parse_request():
                return False
            self.path = words[1].decode("utf-8", "surrogateescape")
            return self._below()

        def _below(self):
            """Put the name and the rest of a delivered connection before the
            path, and give True. Answer not_found and give False for a path that
            does not start with "/": joined to the rest, it would name a sibling
            of what the rest leads to."""
            if self.record is not None:
                if not self.path.startswith("/"):
                    self._error("not_found", "no such path")
                    return False
                self.path = "/" + name + self.record.rest + ("" if self.path == "/" else self.path)
            return True

        def _realm_ok(self):
            """Answer invalid_argument and give False unless the request has one
            realm path. A delivered connection has its caller from CONNECT."""
            if self.record is not None:
                return True
            values = self.headers.get_all("Sealab-Realm") or []
            if len(values) == 1 and _REALM_PATH.fullmatch(values[0]) is not None:
                return True
            self._error("invalid_argument", "the request needs one header Sealab-Realm with a realm path")
            return False

        def do_GET(self):
            if not self._realm_ok():
                return
            if self.path == "/" + name:
                self._send(200, described)
            elif self._endpoint() is not None:
                self._error("invalid_argument", "this endpoint takes POST")
            else:
                self._error("not_found", "no such path")

        def do_POST(self):
            if not self._realm_ok():
                return
            found = self._endpoint()
            if found is None:
                if self.path == "/" + name:
                    self._error("invalid_argument", "POST takes an endpoint")
                else:
                    self._error("not_found", "no such path")
                return
            self._call(*found)

        def __getattr__(self, attr):
            # Any other method.
            if attr.startswith("do_"):
                return self._other
            raise AttributeError(attr)

        def _other(self):
            if not self._realm_ok():
                return
            if self.path == "/" + name or self._endpoint() is not None:
                self._error("invalid_argument", "this path takes GET or POST")
            else:
                self._error("not_found", "no such path")

        def _endpoint(self):
            return route(self.path)

        def _body(self):
            """The body of the request, at most _MAX_BODY bytes; empty is {}."""
            self._read = 0
            if "chunked" in self.headers.get("Transfer-Encoding", "").lower():
                out = bytearray()
                while True:
                    try:
                        size = int(self.rfile.readline(66).split(b";")[0], 16)
                        # read takes a negative size as all that follows.
                        if size < 0:
                            raise ValueError
                    except ValueError:
                        raise Error("invalid_argument", "the body is not in chunks") from None
                    if len(out) + size > _MAX_BODY:
                        raise Error("invalid_argument", "the body is above 1 MiB")
                    if size == 0:
                        while self.rfile.readline(_MAX_BODY) not in (b"\r\n", b"\n", b""):
                            pass
                        break
                    out += self.rfile.read(size)
                    self.rfile.readline(3)
                self._read = len(out)
                return bytes(out) or b"{}"
            try:
                size = int(self.headers.get("Content-Length") or 0)
            except ValueError:
                raise Error("invalid_argument", "the length of the body is no number") from None
            if size < 0 or size > _MAX_BODY:
                raise Error("invalid_argument", "the body is above 1 MiB")
            data = self.rfile.read(size)
            self._read = len(data)
            return data or b"{}"

        def _call(self, endpoint, ep, below):
            bad = body = None
            try:
                body = json.loads(self._body())
            except Error as e:
                bad = e
            except ValueError:
                pass
            if bad is None and not isinstance(body, dict):
                bad = Error("invalid_argument", "the body is not a JSON object")
            record = self.record
            # The span of a delivered call is the only record of it, so a call
            # with a bad body has one too.
            if bad is not None and record is None:
                self._error(bad.code, bad.message)
                return
            s = span(endpoint)
            s._remote = _parse_trace(self.headers.get("traceparent", ""))
            if record is not None:
                s._remote = s._remote or record.trace
                s._link = record.trace
                s._kind, s._scope, s._service = 2, "sealab.service", name
                s._send = lambda sp: _request(
                    "POST", "/Traces", _otlp(sp, name, s._scope), "/telemetry/write",
                    traceparent=s.traceparent, timeout=_OTLP_TIMEOUT)
            _caller.set(self.headers["Sealab-Realm"] if record is None else record.caller)
            _rest.set(below)
            status = answer = None
            try:
                with s:
                    try:
                        if bad is not None:
                            raise bad
                        out = ep.fn(body)
                        if not isinstance(out, dict):
                            raise TypeError("the endpoint %s gave a %s, not a dict" % (endpoint, type(out).__name__))
                        status, answer = 200, json.dumps(out).encode()
                    except Error as e:
                        status, answer = _refusal(e.code, e.message)
                        raise
                    except Exception:
                        status, answer = _refusal("internal", "the endpoint failed")
                        raise
                    finally:
                        if s._link is not None and status is not None:
                            sent = len(answer)
                            began = status
                            # A delivered call is answered inside its span,
                            # which then says whether the answer was cut.
                            if record is not None:
                                self._began = None
                                try:
                                    self._answer(status, answer)
                                except OSError:
                                    s._failed = self.close_connection = True
                                    # After the head, the bytes of the body
                                    # that went are not known.
                                    began = self._began
                                    sent = 0 if began is None else None
                            if began is not None:
                                s.set("http.response.status_code", began)
                            s.set("http.request.body.size", self._read)
                            if sent is not None:
                                s.set("http.response.body.size", sent)
                            # A status below 500 is no error of the server.
                            s._quiet = status < 500
            except Error:
                pass
            except Exception:
                traceback.print_exc()
            if record is None:
                self._answer(status, answer)
            if status != 200:
                self._await_close()

        def _answer(self, status, data):
            """Write the answer of a call. The connection ends with an error."""
            if status != 200:
                self.close_connection = True
            self._write(status, data)

        def _error(self, code, message):
            self._refuse(*_refusal(code, message))

        def _refuse(self, status, data):
            # The body may be unread: the connection ends with the answer.
            self.close_connection = True
            self._write(status, data)
            self._await_close()

        def _await_close(self):
            """Shut the write side and wait for the client to close.

            Closing with the body unread resets the connection, and the
            reset can destroy the answer before the client reads it. The
            wait reads and discards a bounded amount, for a bounded time.
            """
            try:
                self.wfile.flush()
                self.connection.shutdown(socket.SHUT_WR)
                end = time.monotonic() + _DRAIN_TIME
                left = _DRAIN_BYTES
                while left > 0:
                    wait = end - time.monotonic()
                    if wait <= 0:
                        break
                    self.connection.settimeout(wait)
                    data = self.connection.recv(65536)
                    if not data:
                        break
                    left -= len(data)
            except OSError:
                pass

        def _send(self, status, obj):
            self._write(status, json.dumps(obj).encode())

        def _write(self, status, data):
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            if self.close_connection:
                self.send_header("Connection", "close")
            self.end_headers()
            # The head is on the wire: the answer began.
            self._began = status
            self.wfile.write(data)

    final = os.path.join(directory, name + ".sock")
    # The socket is bound under another name, set to 0666, and renamed to its
    # own once it listens: a caller that dials the final name never meets a
    # socket of another mode.
    pending = os.path.join(directory, "." + name + ".t")
    try:
        os.unlink(pending)
    except FileNotFoundError:
        pass

    connections = threading.BoundedSemaphore(_MAX_CONNECTIONS)

    class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
        daemon_threads = True
        request_queue_size = _BACKLOG
        socket_type = socket.SOCK_SEQPACKET if switched else socket.SOCK_STREAM

        def finish_request(self, request, client_address):
            if not switched:
                super().finish_request(request, client_address)
                return
            request.settimeout(_CONN_TIMEOUT)
            client = None
            bounded = False
            try:
                record, client = _take(request)
                bounded = connections.acquire(blocking=False)
                refusal = None
                if record.name != name:
                    refusal = "not_found", "this server serves no name %r" % record.name
                elif record.rest and route("/" + name + record.rest) is None:
                    refusal = "not_found", "no such path"
                elif not bounded:
                    refusal = "unavailable", "the server holds %d connections" % _MAX_CONNECTIONS
                if refusal is not None:
                    request.send(bytes([_REFUSE]) + _packed(refusal[0], 32) + _packed(refusal[1], _MAX_MESSAGE))
                    return
                request.send(bytes([_ACCEPT, _HTTP11, 0, 0]))
                # A delivery that ends with no SWITCHED is void.
                got = request.recv(2)
                if got != bytes([_SWITCHED]):
                    if got:
                        raise ValueError("the message after ACCEPT is %r, and no SWITCHED" % got)
                    return
                request.close()
                Handler(client, record, self)
                client.shutdown(socket.SHUT_WR)
            except (ValueError, TimeoutError) as e:
                print("sealab.serve: a delivery is closed: %s" % e, file=sys.stderr)
            except OSError:
                pass
            finally:
                if bounded:
                    connections.release()
                if client is not None:
                    client.close()

        def server_bind(self):
            super().server_bind()
            os.chmod(pending, 0o666)

        def server_activate(self):
            super().server_activate()
            os.rename(pending, final)

    with Server(pending, Handler) as server:
        server.serve_forever()
