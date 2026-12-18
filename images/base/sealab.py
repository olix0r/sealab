"""Calls to the services of a sealab realm, from a task.

call(NAME, ENDPOINT, BODY) makes one call and gives the decoded answer.
stream(NAME, ENDPOINT, BODY) makes one call whose answer is NDJSON and gives
each line as a decoded object, as it comes.
names() gives what GET / gives: about, realm, services, images and volumes.
unit(NAME) is a unit of work: a trace of its own, sent at its end.
u.set(KEY, VALUE) states a fact of the unit u as an attribute of its span.
An error is a sealab.Error with code, message and status.
The module imports the standard library alone.
"""

import contextvars
import http.client
import json
import math
import os
import re
import socket
import sys
import time

# The socket of a task, where the Runner puts it. internal/cli, socketPath,
# takes it too, when SEALAB_SOCKET is empty and the file exists. The module
# does not check that it exists: a missing socket is an error of the call.
_TASK_SOCKET = "/run/sealab/sealab.sock"

# Where a unit sends its span: the address of OTLP that the proxy of a task
# serves, and relays to the realm's telemetry service (docs/reference/agents.md, "The
# proxy"). On a host, whatever listens there gets the span.
_OTLP = ("127.0.0.1", 4318)

# The bound in seconds of the whole send at the end of a unit, from the
# connect to the status line of the answer. The telemetry service waits up to
# 5 seconds for its next receiver before it answers.
_OTLP_TIMEOUT = 10

# The most bytes of a unit's name, the most that the telemetry service keeps
# of a span's name.
_MAX_NAME = 256

# The most bytes of an attribute's value that a unit sends, the most that the
# view of a span shows of a value, and the most keys that a unit takes.
_MAX_VALUE = 4096
_MAX_KEYS = 64

# A trace context of W3C Trace Context, version 00, as the Linker reads it:
# lower-case hexadecimal, and ids that are not all zero (internal/service,
# ParseTraceParent).
_TRACEPARENT = re.compile(r"00-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})")

# The unit of work that encloses the running code, or None. A context
# variable, and no global: each thread and each task of asyncio has its own.
_current = contextvars.ContextVar("sealab_unit", default=None)

# The codes of docs/realm-contract.md, "Errors". A client reads any other as
# internal.
_CODES = ("invalid_argument", "not_found", "already_exists", "internal", "unavailable", "unknown")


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


def _env_trace():
    """The trace context of TRACEPARENT as (trace id, span id, flags), or None."""
    m = _TRACEPARENT.fullmatch(os.environ.get("TRACEPARENT", ""))
    if m is None or m.group(1) == "0" * 32 or m.group(2) == "0" * 16:
        return None
    return m.groups()


def _open_unit():
    """The unit that encloses the running code and has not ended, or None.

    The context variable can name a unit that has ended: a task of asyncio
    that the unit made keeps the unit in its copy of the context, and units
    can end out of their order. Such a unit is passed over for its outer one.
    """
    u = _current.get()
    while u is not None and u._state != "open":
        u = u._outer
    return u


def _traceparent():
    """The trace header of a call: the enclosing unit's, or the environment's."""
    u = _open_unit()
    if u is not None:
        return u.traceparent
    t = _env_trace()
    return None if t is None else "00-%s-%s-%s" % t


def _connect():
    """Connect to the socket of the task, or raise an unavailable Error."""
    sock = _socket()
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


def _request(method, path, body=None):
    conn = _connect()
    try:
        resp = _send(conn, method, path, body)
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
        if code not in _CODES:
            code, message = "internal", '%s (code %s)' % (message, json.dumps(code))
        return Error(code, message, status)
    return Error("internal", answer.decode("utf-8", errors="replace"), status)


def call(name, endpoint, body):
    """Call NAME's ENDPOINT with BODY as JSON, and give the decoded answer."""
    return _request("POST", "/%s/%s" % (name, endpoint), json.dumps(body).encode())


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
    path = "/%s/%s" % (name, endpoint)
    payload = json.dumps(body).encode()
    conn = _connect()
    try:
        try:
            resp = _send(conn, "POST", path, payload)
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


class unit:
    """A unit of work, as a context manager: with sealab.unit("NAME") as u: ...

    The outermost unit is a trace of its own, with a span that has a link to
    the trace context of TRACEPARENT. A unit inside a unit is a span of the
    same trace, below it. Each call inside a unit carries the unit's trace
    context, and u.traceparent gives it, for a program that the unit starts:
    such a program has the environment's TRACEPARENT unless the caller passes
    u.traceparent in its place.

    At its end the unit sends its span as OTLP to 127.0.0.1:4318, which the
    proxy of a task relays to the realm's telemetry service. The send is best
    effort: it waits at most _OTLP_TIMEOUT seconds in all, and no error of it
    reaches the caller. A unit object is entered once.

    u.set(KEY, VALUE) states an attribute of the span, between the entry and
    the end. The attributes are the program's word, and the operator reads
    them: a program sets no secret.
    """

    def __init__(self, name):
        if not isinstance(name, str):
            raise TypeError("the name of a unit is a str, not %s" % type(name).__name__)
        self.name = _cut(name, _MAX_NAME)
        self.traceparent = None
        self._state = "new"
        self._attributes = {}

    def set(self, key, value):
        """State the attribute KEY of the unit's span as VALUE, a str, bool, int or float.

        A second set of a key replaces the value. A wrong type raises
        TypeError, and a unit that is not open raises RuntimeError. Nothing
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
            raise RuntimeError("a unit takes attributes between its entry and its end")
        key = _cut(key, _MAX_NAME)
        if key not in self._attributes and len(self._attributes) >= _MAX_KEYS:
            return
        self._attributes[key] = _value(value)

    def __enter__(self):
        if self._state != "new":
            raise RuntimeError("a unit is entered once")
        self._state = "open"
        outer = _open_unit()
        self._outer = outer
        self._links = []
        if outer is None:
            self._trace, self._parent, self._flags = _new_id(16), None, "01"
            env = _env_trace()
            if env is not None:
                self._links = [{"traceId": env[0], "spanId": env[1]}]
                self._flags = env[2]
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
        # An ended unit holds the nearest unit outside it that is still
        # open, and no ended one: units that overlap, as two generators
        # with a unit around a yield, would else make a chain of ended units
        # that grows with each unit. _open_unit walks from an ended unit to
        # that one.
        outer = self._outer
        while outer is not None and outer._state != "open":
            outer = outer._outer
        self._outer = outer
        # The context variable goes back to the nearest unit that is still
        # open, when it names this unit. It names another one when units end
        # out of their order, or when the unit ends in another context, as a
        # generator that another thread closes: _open_unit then passes over
        # this unit, which has ended.
        if _current.get() is self:
            _current.set(_open_unit())
        # SystemExit and KeyboardInterrupt end the process: the unit sends
        # nothing, so that the end waits for no receiver. Under asyncio.run
        # an interrupt reaches a unit in a task as CancelledError, which is
        # also the cancel of one task; the unit sends then, and waits up to
        # _OTLP_TIMEOUT for a receiver that does not answer.
        if kind is not None and issubclass(kind, (KeyboardInterrupt, SystemExit)):
            return False
        # Everything that the span needs is made inside the guard: no error
        # of the unit's own takes the place of the body's exception.
        try:
            _export(self._span_of(kind, took), self.traceparent)
        except Exception:
            pass
        return False

    def _span_of(self, kind, took):
        span = {
            "traceId": self._trace,
            "spanId": self._span,
            "name": self.name,
            "kind": 1,
            "startTimeUnixNano": str(self._start),
            "endTimeUnixNano": str(self._start + took),
        }
        if self._parent is not None:
            span["parentSpanId"] = self._parent
        if self._links:
            span["links"] = self._links
        attributes = dict(self._attributes)
        # An exception that is no Exception ends the unit with no error:
        # GeneratorExit, and the cancel of a task of asyncio.
        if kind is not None and issubclass(kind, Exception):
            name = str(kind.__qualname__)
            module = kind.__module__
            if isinstance(module, str) and module not in ("", "builtins", "__main__"):
                name = module + "." + name
            span["status"] = {"code": 2}
            attributes["error.type"] = {"stringValue": _cut(name, _MAX_NAME)}
        if attributes:
            span["attributes"] = [{"key": k, "value": v} for k, v in attributes.items()]
        return span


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
    service finds the span in the trace that its unit chose and moves nothing.

    One deadline bounds the whole send, and the read takes at most 1024 bytes:
    the answer says nothing that the unit needs. http.client bounds each read
    of the socket alone, so a receiver that answers one byte at a time would
    hold the unit without end.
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
