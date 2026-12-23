//go:build cgo

package telemetry

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// protobufType is the media type of an export of OTLP over HTTP as
// protobuf.
const protobufType = "application/x-protobuf"

// dataOf returns an empty message that reads the body of an export of sig
// as protobuf.
//
// The body is an ExportTraceServiceRequest, an ExportLogsServiceRequest or
// an ExportMetricsServiceRequest, and the service reads it as TracesData,
// LogsData or MetricsData. On the wire they are one message: in
// opentelemetry/proto/collector/trace/v1/trace_service.proto and
// opentelemetry/proto/trace/v1/trace.proto each has one member, the
// repeated resource_spans as field 1, and the same holds for logs and
// metrics in their two files. TestTheDataMessagesAreTheExportRequestsOnTheWire
// holds the Data side of it.
//
// The service must not import a package of collector/: those import grpc
// and grpc-gateway, and the build of the service would compile them.
func dataOf(sig signal) proto.Message {
	switch sig.Name {
	case "traces":
		return &tracepb.TracesData{}
	case "logs":
		return &logspb.LogsData{}
	case "metrics":
		return &metricspb.MetricsData{}
	}
	return nil
}

// MaxMessages bounds the messages of one export of protobuf: each resource,
// scope, span, log record, metric, data point, attribute, value, event,
// link and every other message in it counts one. proto.Unmarshal makes a Go
// struct for each, of up to about 300 bytes, so an export of 1 MiB of empty
// spans would cost about 160 times its bytes. The bound holds that near the
// cost of a body of JSON. A batch of an SDK has at most 512 records by
// default, the maxExportBatchSize of OpenTelemetry's batch processors, and a
// span with 30 attributes is about 62 messages, so 512 of them are about
// 32,000.
const MaxMessages = 1 << 16

// maxDepth bounds the nesting of the messages of an export of protobuf.
// OTLP nests about 8 deep. A value that holds a list adds two messages for
// each level, ArrayValue and AnyValue, and one that holds a map adds three,
// KeyValueList, KeyValue and AnyValue. In an attribute of a span, 29 nested
// lists and 19 nested maps are taken; in one of a resource, one level more.
const maxDepth = 64

// checkProtobuf walks body as a message of the type md, with no message
// built, and refuses it when it has more than *left messages, when it nests
// deeper than maxDepth, or when a field that md names has a wire type that
// its kind never has. A field that md does not name passes, as protobuf
// lets a newer sender add one; proto.Unmarshal keeps it as unknown, and
// protojson drops it.
//
// The wire types are what keeps an export of one signal out of another's
// endpoint, as protobuf names no signal in its bytes: a log record read as
// a span has the fixed64 of its time where a span has the bytes of its
// trace id.
func checkProtobuf(body []byte, md protoreflect.MessageDescriptor, left *int, depth int) error {
	if depth > maxDepth {
		return service.Errorf(service.InvalidArgument, "the export nests deeper than %d messages", maxDepth)
	}
	for len(body) > 0 {
		num, typ, n := protowire.ConsumeTag(body)
		if n < 0 {
			return protowire.ParseError(n)
		}
		body = body[n:]
		fd := md.Fields().ByNumber(num)
		if fd != nil && !wireFits(fd, typ) {
			return service.Errorf(service.InvalidArgument, "the field %s has the wire type %d", fd.FullName(), typ)
		}
		if fd != nil && typ == protowire.BytesType && fd.Kind() == protoreflect.MessageKind {
			v, m := protowire.ConsumeBytes(body)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if *left--; *left < 0 {
				return service.Errorf(service.InvalidArgument, "the export has more than %d messages", MaxMessages)
			}
			if err := checkProtobuf(v, fd.Message(), left, depth+1); err != nil {
				return err
			}
			body = body[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, body)
		if m < 0 {
			return protowire.ParseError(m)
		}
		body = body[m:]
	}
	return nil
}

// wireFits reports whether a field of fd can come in the wire type typ: the
// one of its kind, or bytes for a packed list of numbers.
func wireFits(fd protoreflect.FieldDescriptor, typ protowire.Type) bool {
	var want protowire.Type
	switch fd.Kind() {
	case protoreflect.BoolKind, protoreflect.EnumKind, protoreflect.Int32Kind, protoreflect.Int64Kind,
		protoreflect.Uint32Kind, protoreflect.Uint64Kind, protoreflect.Sint32Kind, protoreflect.Sint64Kind:
		want = protowire.VarintType
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind, protoreflect.FloatKind:
		want = protowire.Fixed32Type
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind, protoreflect.DoubleKind:
		want = protowire.Fixed64Type
	case protoreflect.GroupKind:
		want = protowire.StartGroupType
	default:
		want = protowire.BytesType
	}
	return typ == want || (fd.IsList() && want != protowire.BytesType && typ == protowire.BytesType)
}

// idMembers are the members of OTLP's JSON whose bytes are hexadecimal, and
// not base64 as protobuf's JSON has bytes: the ids of a span, its parent
// and its links, of a log record, and of an exemplar of a metric.
var idMembers = map[string]bool{"traceId": true, "spanId": true, "parentSpanId": true}

// fromProtobuf reads the body of an export of sig as protobuf, and returns
// it as the tree of OTLP's JSON that stamp reads from a body of JSON: the
// members in lowerCamelCase, an enum as its number, an integer of 64 bits as
// text, and an id in hexadecimal.
//
// checkProtobuf walks the body first, so that no message is built of a body
// with more than MaxMessages messages. It renders the message with
// protojson and reads that again, so the tree has the members that OTLP's
// JSON has and no other. A member that the bindings do not know is dropped.
//
// The JSON has a bound, MaxKept, before it is read as a tree: a body of
// protobuf grows as JSON. The bound is of the text with no space, as
// json.Compact writes it: protojson puts spaces in its text by a hash of the
// binary, so its own length differs from build to build. That text has the
// ids in base64, and the kept text in hexadecimal, so keep refuses some
// bodies that this bound takes. This bound refuses some that keep would
// take: a resource with large members beside its attributes, such as
// entityRefs, which the stamp drops.
func fromProtobuf(body []byte, sig signal) (map[string]any, error) {
	bad := func(format string, args ...any) (map[string]any, error) {
		return nil, service.Errorf(service.InvalidArgument, "the body is no export of "+sig.Name+" as protobuf: "+format, args...)
	}
	msg := dataOf(sig)
	left := MaxMessages
	if err := checkProtobuf(body, msg.ProtoReflect().Descriptor(), &left, 0); err != nil {
		var e *service.Error
		if errors.As(err, &e) {
			return bad("%s", e.Message)
		}
		return bad("%v", err)
	}
	if err := proto.Unmarshal(body, msg); err != nil {
		return bad("%v", err)
	}
	loose, err := protojson.MarshalOptions{UseEnumNumbers: true}.Marshal(msg)
	if err != nil {
		return bad("it cannot be written as JSON: %v", err)
	}
	var text bytes.Buffer
	if err := json.Compact(&text, loose); err != nil {
		return bad("its JSON cannot be read: %v", err)
	}
	loose = nil
	if text.Len() > MaxKept {
		return nil, service.Errorf(service.InvalidArgument, "the export as JSON has %d bytes, above %d", text.Len(), MaxKept)
	}
	dec := json.NewDecoder(&text)
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return bad("its JSON cannot be read: %v", err)
	}
	if err := hexIDs(doc); err != nil {
		return bad("%v", err)
	}
	return doc, nil
}

// hexIDs writes each id below v in hexadecimal in place of base64. Every
// member name of the tree is a name of a field of OTLP, as protojson writes
// it: a key of an attribute is a value, so no client chooses a member name.
func hexIDs(v any) error {
	switch v := v.(type) {
	case map[string]any:
		for k, el := range v {
			if s, ok := el.(string); ok && idMembers[k] {
				b, err := base64.StdEncoding.DecodeString(s)
				if err != nil {
					return err
				}
				v[k] = hex.EncodeToString(b)
				continue
			}
			if err := hexIDs(el); err != nil {
				return err
			}
		}
	case []any:
		for _, el := range v {
			if err := hexIDs(el); err != nil {
				return err
			}
		}
	}
	return nil
}
