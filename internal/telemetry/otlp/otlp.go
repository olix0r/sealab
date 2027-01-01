// Package otlp holds what a client and the telemetry service both know of
// OTLP over HTTP: the protocol's name, and its three signals.
//
// It imports nothing of the service. The proxy is in every image and names
// the protocol, and the service's own package needs a C compiler for its
// store, so the names are apart from it.
package otlp

import (
	"unicode/utf8"

	"tangled.org/olix0r.net/sealab/internal/printable"
)

// Protocol is what the telemetry service speaks to the clients that send:
// OTLP over HTTP, with the three signals as three endpoints.
const Protocol = "opentelemetry.io/otlp/v1"

// WriteName is the name in the realm sys of the service that takes the
// exports, and ReadName of the one that answers a reader. The telemetry service
// serves both on one socket, and the Linker names them in CONNECT.
const (
	WriteName = "telemetry/write"
	ReadName  = "telemetry/read"
)

// TaskStartedEvent is the event name of the Linker's log record of a task's
// start. The record holds the ids of the span of the task's life, which the
// Linker sends at the task's end.
const TaskStartedEvent = "sealab.task.started"

// ConnectionStartedEvent is the event name of the log record of the begin of a
// connection of a task to a server, and ConnectionSpanName the name of the span
// of that connection, which comes at the answer to the ask. ServerPathAttr is
// the attribute of both that holds the path of the server of the connection: a
// span that the telemetry service gets from that path, with a link to the
// connection's span that has the attribute sealab.connection, is a call of the
// path of the connection. The Linker writes the span, and not the log record. A
// store can hold both from the Linker of v0.1.0-rc.4.
const (
	ConnectionStartedEvent = "sealab.connection.started"
	ConnectionSpanName     = "sealab.connection"
	ServerPathAttr         = "sealab.server.path"
)

// ConnectionPathAttr is the attribute of the Linker's span of a connection
// that holds the path that the client asked for, and ConnectionReasonAttr the
// one that holds the message of a refusal. MaxConnectionPath and
// MaxConnectionReason are the most bytes of the two. The first is the client's
// text and the second can be a server's, so each passes ConnectionText.
const (
	ConnectionPathAttr   = "url.path"
	ConnectionReasonAttr = "error.message"
	MaxConnectionPath    = 1024
	MaxConnectionReason  = 512
)

// ConnectionText returns s as valid UTF-8 with "?" in the place of each
// character that commands a terminal, cut to at most most bytes at a whole
// character.
func ConnectionText(s string, most int) string {
	s = printable.Line(s)
	if len(s) <= most {
		return s
	}
	for !utf8.RuneStart(s[most]) {
		most--
	}
	return s[:most]
}

// TaskSpanName is the name of the span of a task's life.
const TaskSpanName = "sealab.task"

// ParentSpanAttr is the attribute of the record of a task's start that
// holds the id of the parent of the span of the task's life: a log record
// has a trace id and a span id, and no parent.
const ParentSpanAttr = "sealab.parent_span_id"

// TaskLabelAttr and RealmNameAttr are the attributes of the record of a
// task's start and of the span of its life that hold the task's label and
// the last part of its realm's name. A realm that is removed is in no list,
// so these two are what names it afterwards.
const (
	TaskLabelAttr = "sealab.task.label"
	RealmNameAttr = "sealab.realm.name"
)

// Signal is one signal of OTLP.
type Signal struct {
	// Endpoint is the endpoint of the service that takes the signal.
	Endpoint string
	// Name is the signal's name in a line of a call and in the store.
	Name string
	// Member is the one member of an export that holds its resources.
	Member string
	// Path is the path of the signal in OTLP over HTTP.
	Path string
}

// Signals are the three signals.
var Signals = []Signal{
	{"Traces", "traces", "resourceSpans", "/v1/traces"},
	{"Metrics", "metrics", "resourceMetrics", "/v1/metrics"},
	{"Logs", "logs", "resourceLogs", "/v1/logs"},
}

// Endpoint returns the endpoint of the service that takes the POST of a path
// of OTLP over HTTP, such as Traces for /v1/traces.
func Endpoint(path string) (string, bool) {
	for _, sig := range Signals {
		if sig.Path == path {
			return sig.Endpoint, true
		}
	}
	return "", false
}
