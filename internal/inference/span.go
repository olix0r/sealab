package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// spanTimeout bounds one export of a span.
const spanTimeout = 5 * time.Second

// spanSocket is where a service sends the span of a call: the telemetry
// service that its realm holds under telemetry/write.
const spanURL = "http://sealab/telemetry/write/Traces"

// callSpan is what the service states of one call of a connection with a first
// line: the Linker reads no byte of it, so the facts that a trailer carries
// for a call of the relay go in this span.
type callSpan struct {
	name string
	// trace is the trace of the call, and parent the span above it.
	trace, parent string
	// connection is the Linker's span of the connection, by which the
	// telemetry service counts the call for the caller.
	connection service.TraceParent
	began      time.Time
	status     int
	facts      []service.Fact
}

// sendSpan sends c in a goroutine, which Close waits for. A span that the
// telemetry service does not take is lost, and the log line says so.
func (s *Service) sendSpan(c callSpan) {
	s.spans.Add(1)
	go func() {
		defer s.spans.Done()
		if err := s.export(c); err != nil {
			s.log.Warn("the span of a call was not sent", "error", err)
		}
	}()
}

func (s *Service) export(c callSpan) error {
	str := func(k, v string) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
	}
	attrs := []any{}
	for _, f := range c.facts {
		attrs = append(attrs, str(f.Key, f.Value))
	}
	if c.trace == "" {
		c.trace = service.NewTraceID()
	}
	now := time.Now()
	span := map[string]any{
		"traceId": c.trace,
		"spanId":  service.NewSpanID(),
		"name":    c.name,
		// The service serves the call: SPAN_KIND_SERVER.
		"kind":              2,
		"startTimeUnixNano": strconv.FormatInt(c.began.UnixNano(), 10),
		"endTimeUnixNano":   strconv.FormatInt(now.UnixNano(), 10),
		"attributes":        attrs,
		"links": []any{map[string]any{
			"traceId":    c.connection.TraceID,
			"spanId":     c.connection.SpanID,
			"attributes": []any{map[string]any{"key": service.ConnectionLinkAttr, "value": map[string]any{"boolValue": true}}},
		}},
	}
	if c.parent != "" {
		span["parentSpanId"] = c.parent
	}
	if c.status >= http.StatusInternalServerError {
		span["status"] = map[string]any{"code": 2}
	}
	body, err := json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": []any{str("service.name", "sealab-inference")}},
		"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "sealab.inference"}, "spans": []any{span}}},
	}}})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), spanTimeout)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", s.spanSocket)
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, spanURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return service.Errorf(service.Unavailable, "the telemetry service answers %d", resp.StatusCode)
	}
	return nil
}
