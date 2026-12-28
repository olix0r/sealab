"""Calls to the services of a sealab realm, from a task.

call(NAME, ENDPOINT, BODY) makes one call and gives the decoded answer.
stream(NAME, ENDPOINT, BODY) makes one call whose answer is NDJSON and gives
each line as a decoded object, as it comes.
A service of the system is found by its path, such as /sys/task, when the path
describes its protocol, and by its name, such as sealab.task, otherwise: NAME
can be either. Any other NAME is a name or a path that the module calls as it
is.
A call of a NAME that has a socket of its own, call/NAME.sock beside the
socket of the task, goes there, and GET does not.
names() gives what GET / gives: about, realm, services, images, networks, devices
and volumes.
span(NAME) is a span of the task's trace, sent at its end.
s.set(KEY, VALUE) states a fact of the span s as an attribute.
serve(NAME, DESCRIPTION, ENDPOINTS) serves the name NAME, in a task of
`--serve NAME` or of a daemon of it, with an Endpoint(FN, DESCRIPTION) for each endpoint.
caller() is the realm path of the caller, in a function that serve calls.
rest() is what follows the endpoint in the path of the call.
An error is a sealab.Error with code, message and status.
The module imports the standard library alone.
"""

import contextvars
import http.client
import http.server
import json
import math
import os
import re
import socket
import socketserver
import stat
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
# 5 seconds for its next receiver before it answers.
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


class Error(Exception):
    """An error of a call. status is None when no whole answer came."""

    def __init__(self, code, message, status=None):
        super().__init__(code, message, status)
        self.code = code
        self.message = message
        self.status = status

    def __str__(self):
        return "%s: %s" % (self.code, self.message)


class _Connection(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("sealab")
        self._path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            self.sock.connect(self._path)
        except BaseException:
            self.sock.close()
            raise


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


def _connect(sock):
    """Connect to the socket sock, or raise an unavailable Error."""
    conn = _Connection(sock)
    try:
        conn.connect()
    except OSError as e:
        conn.close()
        raise Error("unavailable", "cannot reach the socket %s: %s" % (sock, e)) from None
    return conn


def _send(conn, method, path, body):
    """Send a request, with the trace header, and give the head of the answer."""
    headers = {} if body is None else {"Content-Type": "application/json"}
    tp = _traceparent()
    if tp is not None:
        headers["traceparent"] = tp
    conn.request(method, path, body=body, headers=headers)
    return conn.getresponse()


def _request(method, path, body=None, to=None):
    """Make one request of path, and give the decoded answer.

    TO is the socket and the path that go in place of the socket of the task
    and path, as _target gives them.
    """
    sock, sent = to or (_socket(), path)
    conn = _connect(sock)
    try:
        resp = _send(conn, method, sent, body)
        status, answer = resp.status, resp.read()
    except (OSError, http.client.HTTPException) as e:
        raise Error("internal", "the call of %s broke: %s" % (path, e), None) from None
    finally:
        conn.close()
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
                d = _request("GET", path)
            except Error as e:
                if e.code != "not_found":
                    raise
                d = None
            _found[key] = path if isinstance(d, dict) and d.get("protocol") == protocol else today
        return _found[key]


# The most bytes of the path of a unix socket that a process can connect to.
_MAX_ADDRESS = 107


def _target(name, endpoint):
    """The path of a call of NAME's ENDPOINT, and where the call goes.

    It gives (path, (socket, path there)). A task can have a socket for NAME
    alone, call/NAME.sock beside its socket, which takes /ENDPOINT, and a
    connection there that goes to a service outlives a restart of the Linker.
    The call is on the socket of the task when no socket is there, and when
    the path of the socket is too long to connect to. internal/cli,
    nameSocket, does the same.
    """
    name = _find(name).lstrip("/")
    path = "/%s/%s" % (name, endpoint)
    sock = _socket()
    own = os.path.join(os.path.dirname(sock), "call", name + ".sock")
    if len(os.fsencode(own)) <= _MAX_ADDRESS:
        try:
            if stat.S_ISSOCK(os.stat(own).st_mode):
                return path, (own, "/" + endpoint)
        except OSError:
            pass
    return path, (sock, path)


def call(name, endpoint, body):
    """Call NAME's ENDPOINT with BODY as JSON, and give the decoded answer."""
    path, to = _target(name, endpoint)
    return _request("POST", path, json.dumps(body).encode(), to)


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
    the caller leaves the loop by an exception. A program that keeps the
    generator and leaves the loop with break closes it with .close().
    """
    path, (sock, sent) = _target(name, endpoint)
    payload = json.dumps(body).encode()
    conn = _connect(sock)
    try:
        try:
            resp = _send(conn, "POST", sent, payload)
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
        conn.close()


def names():
    """Give the object that GET / gives."""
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
    proxy of a task relays to the realm's telemetry service. The send is best
    effort: it waits at most _OTLP_TIMEOUT seconds in all, and no error of it
    reaches the caller. A span object is entered once.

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
        # The trace context that the span marks as the Linker's span of the
        # connection of its call, or None.
        self._link = None
        # True for a span that ends with no error though an exception ends it.
        self._quiet = False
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
            _export(self._span_of(kind, took), self.traceparent)
        except Exception:
            pass
        return False

    def _span_of(self, kind, took):
        sp = {
            "traceId": self._trace,
            "spanId": self._span,
            "name": self.name,
            "kind": 1,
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


def _export(span, traceparent):
    """Send span to _OTLP as OTLP over HTTP in JSON, and read the status line.

    The export names the span's own trace context, so that the telemetry
    service finds the span in the trace that it has and moves nothing: a span
    of a trace of its own is not moved into the task's trace.

    One deadline bounds the whole send, and the read takes at most 1024 bytes:
    the answer says nothing that the span needs. http.client bounds each read
    of the socket alone, so a receiver that answers one byte at a time would
    hold the span without end.
    """
    body = json.dumps({
        "resourceSpans": [{
            "resource": {"attributes": [
                {"key": "service.name", "value": {"stringValue": _service_name()}},
            ]},
            "scopeSpans": [{"scope": {"name": "sealab"}, "spans": [span]}],
        }],
    }).encode()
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
# What no part of a path below an endpoint holds, as restPart of internal/linker
# has it: "%", a space or a control character.
_NOT_IN_REST = re.compile(r"[% \x00-\x1f\x7f-\x9f]")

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
# The time that the function of a call of a handed connection may run before the
# connection ends. No byte of such a call passes while the function runs, and the
# Linker reads none, so no other bound ends it.
_STILL_TIMEOUT = 15 * 60.0
# The Linker opens a connection for each call that it relays and for each that
# it hands to the name, up to 256 open into one name.
_BACKLOG = 256
# The first line of a connection that the Linker hands to a name gives the
# caller of each of its requests, as service/firstline.go has it:
# sealab-call 1 CALLER SERVICE BELOW TRACEPARENT
_FIRST_WORD = b"sealab-call "
_MAX_FIRST_LINE = 4 << 10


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
    return _STATUS[code], json.dumps({"code": code, "message": message}).encode()


def _first_line(line):
    """(caller, the path before each path, trace header) of the first line
    LINE, or None for a line that is not one."""
    words = line[len(_FIRST_WORD):-1].decode("utf-8", "surrogateescape").split(" ")
    if len(line) > _MAX_FIRST_LINE or not line.endswith(b"\n") or len(words) != 5 or words[0] != "1":
        return None
    _, who, service, below, trace = words
    if _REALM_PATH.fullmatch(who) is None or not service or not below or _parse_trace(trace) is None:
        return None
    return who, "/" + service + ("" if below == "-" else "/" + below), trace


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

    ENDPOINTS maps each endpoint name to an Endpoint. The socket is
    DIRECTORY/NAME.sock with mode 0666, which the Linker needs for a name that
    a task serves. GET of /NAME gives the description. A path below an
    endpoint that takes a rest goes to it, and rest() gives what follows its
    part. Each connection has its own thread, and its calls run one after the
    other. Each call runs in a span named for the endpoint, a child of the
    trace context of the header traceparent, or of the first line when the
    request has no valid one. A read that waits 30 seconds ends its
    connection, and on a handed connection so does a function that runs for 15
    minutes. The module states no facts, so it takes handed connections in
    each case; the Linker records each connection, and no call on it.

    The description says first_line: the name takes a connection that the
    Linker hands to it, whose first line gives the caller and the path before
    each path, and also a request that the Linker relays. The Linker reads no
    call of a handed connection, so the span of such a call links the Linker's
    span of the connection and states the status of the answer and the bytes of
    both bodies. A call whose connection ended at the 15 minutes states no
    status and 0 bytes of an answer.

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
    described = {"service": name, "description": description, "first_line": 1}
    if protocol is not None:
        described["protocol"] = protocol
    described["endpoints"] = [ep._described(key) for key, ep in endpoints.items()]

    class Handler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        timeout = _CONN_TIMEOUT

        def log_message(self, *args):
            pass

        # A first line is the first line of its connection, and no later one.
        _fresh, _line = True, None

        def parse_request(self):
            """Take the first line of a connection, and then each request."""
            if self._fresh and self.raw_requestline.startswith(_FIRST_WORD):
                self._line = _first_line(self.raw_requestline)
                if self._line is None:
                    self.close_connection = True
                    return False
                self.raw_requestline = self.rfile.readline(65537)
            self._fresh = False
            if not self._parse_path():
                return False
            if self._line is not None:
                self._take_line(*self._line)
            return True

        def _take_line(self, who, prefix, trace):
            """Make the request the one that the Linker would relay."""
            if not self.path.startswith("/"):
                # It would go on from the part of the line, past what the
                # caller's bind names: it is no path.
                self.path = ""
            else:
                self.path = prefix if self.path == "/" else prefix + self.path
            del self.headers["Sealab-Realm"]
            self.headers["Sealab-Realm"] = who
            # The client's trace when it brought exactly one valid context,
            # else the trace of its task.
            sent = self.headers.get_all("traceparent") or []
            if len(sent) != 1 or _parse_trace(sent[0]) is None:
                del self.headers["traceparent"]
                self.headers["traceparent"] = trace

        def _parse_path(self):
            """Read the path as UTF-8, with each of its bytes."""
            words = self.raw_requestline.split(b" ")
            # http.server reads the line as Latin-1 and splits it at each
            # space of that text, such as a tab or the byte 0x85, so it gets
            # no path with such a byte.
            if len(words) == 3 and not (words[1].isascii() and words[1].decode().isprintable()):
                self.raw_requestline = b" ".join((words[0], b"/", words[2]))
            if not super().parse_request():
                return False
            # http.server takes HTTP/0.9, which has no header, and a run of
            # spaces. The Linker writes neither.
            if len(words) != 3 or self.request_version == "HTTP/0.9":
                self.close_connection = True
                self.send_error(400, "Bad request syntax")
                return False
            # http.server makes one "/" of those at the start of a path.
            self.path = words[1].decode("utf-8", "surrogateescape")
            return True

        def _realm_ok(self):
            """Answer invalid_argument and give False unless the request has one realm path."""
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
            try:
                body = json.loads(self._body())
            except Error as e:
                self._error(e.code, e.message)
                return
            except ValueError:
                body = None
            if not isinstance(body, dict):
                self._error("invalid_argument", "the body is not a JSON object")
                return
            self._call(*found, body)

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
            """(name, Endpoint, rest) of the endpoint of the path, or None.

            An endpoint that takes no rest has no path below it. A rest with an
            empty part, "." or "..", or with a part that holds "%", a space or
            a control character, is no path. A query after the rest is no part
            of it.
            """
            prefix = "/" + name + "/"
            if not self.path.startswith(prefix):
                return None
            key, slash, below = self.path[len(prefix):].partition("/")
            below = below.partition("?")[0]
            if slash and any(p in ("", ".", "..") or _NOT_IN_REST.search(p) for p in below.split("/")):
                return None
            ep = endpoints.get(key)
            if ep is None or (slash and not ep.takes_rest):
                return None
            return (key, ep, below)

        def _body(self):
            """The body of the request, at most _MAX_BODY bytes; empty is {}."""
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

        def _call(self, endpoint, ep, below, body):
            s = span(endpoint)
            s._remote = _parse_trace(self.headers.get("traceparent", ""))
            _caller.set(self.headers["Sealab-Realm"])
            _rest.set(below)
            # A connection that the Linker handed over: the Linker reads no
            # byte of the call, so the span states the answer and links the
            # Linker's span of the connection.
            still = None
            if self._line is not None:
                s._link = _parse_trace(self._line[2])
                still = threading.Timer(_STILL_TIMEOUT, self._end_still)
                still.daemon = True
                still.start()
            status = answer = None
            try:
                with s:
                    try:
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
                        # Before the span reads whether the connection ended.
                        if still is not None:
                            still.cancel()
                            still.join()
                        if s._link is not None and status is not None:
                            # A connection that has ended gets no answer.
                            if not self._ended:
                                s.set("http.response.status_code", status)
                            s.set("http.request.body.size", self._read)
                            s.set("http.response.body.size", 0 if self._ended else len(answer))
                            # The relay says no error for a status below 500.
                            s._quiet = status < 500
            except Error:
                pass
            except Exception:
                traceback.print_exc()
            if status == 200:
                self._write(status, answer)
            else:
                self._refuse(status, answer)

        # The connection ended with its call in progress: no answer goes.
        _ended = False

        def _end_still(self):
            self._ended = self.close_connection = True
            try:
                self.connection.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass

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
            if self._ended:
                return
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            if self.close_connection:
                self.send_header("Connection", "close")
            self.end_headers()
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

    class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
        daemon_threads = True
        request_queue_size = _BACKLOG

        def server_bind(self):
            super().server_bind()
            os.chmod(pending, 0o666)

        def server_activate(self):
            super().server_activate()
            os.rename(pending, final)

    with Server(pending, Handler) as server:
        server.serve_forever()
