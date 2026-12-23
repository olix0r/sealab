package inference

import (
	"fmt"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// read feeds answer to a reader in two parts, split at offset, and ends it.
func read(form CountForm, stream bool, answer string, offset int) ([]service.Fact, string) {
	c := newCountReader(form, stream)
	c.Write([]byte(answer[:offset]))
	c.Write([]byte(answer[offset:]))
	c.End()
	return c.Result()
}

func render(facts []service.Fact) string {
	var parts []string
	for _, f := range facts {
		parts = append(parts, f.Key+"="+f.Value)
	}
	return strings.Join(parts, ",")
}

// wantRead checks the result at every split of answer, and in a run of single bytes.
func wantRead(t *testing.T, form CountForm, stream bool, answer, want, reason string) {
	t.Helper()
	for i := 0; i <= len(answer); i++ {
		facts, why := read(form, stream, answer, i)
		if got := render(facts); got != want || why != reason {
			t.Fatalf("split at %d: the facts are %q and the reason %q, want %q and %q", i, got, why, want, reason)
		}
	}
	c := newCountReader(form, stream)
	for i := range len(answer) {
		c.Write([]byte{answer[i]})
	}
	c.End()
	facts, why := c.Result()
	if got := render(facts); got != want || why != reason {
		t.Fatalf("by byte: the facts are %q and the reason %q, want %q and %q", got, why, want, reason)
	}
}

func sse(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString(e + "\n\n")
	}
	return b.String()
}

func TestAPlainMessagesAnswerGivesTheSumOfTheInput(t *testing.T) {
	wantRead(t, CountMessages, false,
		`{"type":"message","model":"m-1","content":[{"text":"usage"}],"usage":{"input_tokens":10,"cache_read_input_tokens":5,"cache_creation_input_tokens":2,"output_tokens":7}}`,
		"gen_ai.response.model=m-1,gen_ai.usage.input_tokens=17,gen_ai.usage.cache_read.input_tokens=5,gen_ai.usage.cache_write.input_tokens=2,gen_ai.usage.output_tokens=7", "")
	// A cache count that is null or absent adds nothing, and is not stated.
	wantRead(t, CountMessages, false,
		`{"usage":{"input_tokens":10,"cache_read_input_tokens":null,"output_tokens":0}}`,
		"gen_ai.usage.input_tokens=10,gen_ai.usage.output_tokens=0", "")
	// The input is stated only when input_tokens is.
	wantRead(t, CountMessages, false,
		`{"usage":{"cache_read_input_tokens":4,"output_tokens":3}}`,
		"gen_ai.usage.cache_read.input_tokens=4,gen_ai.usage.output_tokens=3", "")
}

func TestAMessagesStreamTakesTheLastValueOfEachKindThatIsNotNull(t *testing.T) {
	// message_delta repeats input_tokens with a cache count of null, and
	// the type comes after the message.
	answer := sse(
		`event: message_start`+"\n"+`data: {"message":{"usage":{"input_tokens":100,"cache_read_input_tokens":20,"cache_creation_input_tokens":null,"output_tokens":1},"model":"m-2"},"type":"message_start"}`,
		`event: ping`+"\n"+`data: {"type":"ping"}`,
		`event: message_delta`+"\n"+`data: {"type":"message_delta","delta":{},"usage":{"input_tokens":150,"cache_read_input_tokens":null,"output_tokens":9}}`,
		`event: message_stop`+"\n"+`data: {"type":"message_stop"}`,
	)
	wantRead(t, CountMessages, true, answer,
		"gen_ai.response.model=m-2,gen_ai.usage.input_tokens=170,gen_ai.usage.cache_read.input_tokens=20,gen_ai.usage.output_tokens=9", "")
	// Lines end in CRLF too.
	wantRead(t, CountMessages, true, strings.ReplaceAll(answer, "\n", "\r\n"),
		"gen_ai.response.model=m-2,gen_ai.usage.input_tokens=170,gen_ai.usage.cache_read.input_tokens=20,gen_ai.usage.output_tokens=9", "")
}

func TestAMessagesStreamThatEndsAfterAnErrorStatesTheInputAndNoOutput(t *testing.T) {
	answer := sse(
		`event: message_start`+"\n"+`data: {"type":"message_start","message":{"model":"m-3","usage":{"input_tokens":30,"cache_read_input_tokens":10,"output_tokens":0}}}`,
		`event: error`+"\n"+`data: {"error":{"message":"oops"}}`,
	)
	wantRead(t, CountMessages, true, answer,
		"gen_ai.response.model=m-3,gen_ai.usage.input_tokens=40,gen_ai.usage.cache_read.input_tokens=10", "")
}

func TestAResponsesStreamIsReadAtResponseCompletedOnly(t *testing.T) {
	answer := sse(
		`data: {"type":"response.created","response":{"usage":null,"model":"early"}}`,
		`data: {"type":"response.in_progress","response":{"usage":null}}`,
		`data: {"type":"response.completed","response":{"model":"m-4","usage":{"input_tokens":50,"output_tokens":6,"total_tokens":56,"input_tokens_details":{"cached_tokens":8,"cache_write_tokens":3}}}}`,
	)
	want := "gen_ai.response.model=m-4,gen_ai.usage.input_tokens=50,gen_ai.usage.cache_read.input_tokens=8,gen_ai.usage.cache_write.input_tokens=3,gen_ai.usage.output_tokens=6"
	wantRead(t, CountResponses, true, answer, want, "")
	// A stream that ends before response.completed has no count.
	wantRead(t, CountResponses, true, strings.SplitAfter(answer, "\n\n")[0], "", noForm)
	wantRead(t, CountResponses, false,
		`{"model":"m-5","usage":{"input_tokens":1,"output_tokens":2,"input_tokens_details":{"cached_tokens":null}}}`,
		"gen_ai.response.model=m-5,gen_ai.usage.input_tokens=1,gen_ai.usage.output_tokens=2", "")
	wantRead(t, CountResponses, false, `{"usage":null}`, "", noForm)
}

func TestACountMustBeAWholeNumberThatFits(t *testing.T) {
	for _, bad := range []string{"-1", "1.5", "1e3", `"7"`, "9223372036854775808", "true"} {
		wantRead(t, CountMessages, false, fmt.Sprintf(`{"usage":{"input_tokens":%s,"output_tokens":4}}`, bad),
			"gen_ai.usage.output_tokens=4", "")
	}
	wantRead(t, CountMessages, false, `{"usage":{"input_tokens":9223372036854775807,"cache_read_input_tokens":1}}`,
		"gen_ai.usage.cache_read.input_tokens=1", "")
	wantRead(t, CountMessages, false, `{"usage":{"input_tokens":9223372036854775807}}`, "gen_ai.usage.input_tokens=9223372036854775807", "")
}

func TestAValueAboveItsBoundGivesNoCount(t *testing.T) {
	big := `{"usage":{"input_tokens":1,"pad":"` + strings.Repeat("x", maxValue) + `"}}`
	wantRead(t, CountMessages, false, big, "", noBound)
	ok := `{"usage":{"input_tokens":1,"pad":"` + strings.Repeat("x", maxValue-len(`{"input_tokens":1,"pad":""}`)) + `"}}`
	wantRead(t, CountMessages, false, ok, "gen_ai.usage.input_tokens=1", "")
	wantRead(t, CountMessages, true, sse(`data: {"type":"message_delta","usage":{"output_tokens":1,"pad":"`+strings.Repeat("x", maxValue)+`"}}`), "", noBound)
	// A value that is no path of the form is no bound.
	wantRead(t, CountMessages, false, `{"content":"`+strings.Repeat("x", 3*maxValue)+`","usage":{"output_tokens":1}}`, "gen_ai.usage.output_tokens=1", "")
}

func TestAnAnswerThatIsNoJSONGivesNoCount(t *testing.T) {
	wantRead(t, CountMessages, false, `<html>usage</html>`, "", noForm)
	wantRead(t, CountMessages, false, `{"usage":{"input_tokens":1}`, "", noForm)
	wantRead(t, CountMessages, true, sse(`data: [DONE]`), "", noForm)
}

func TestTheReaderOnlyReadsPathsAtTheirDepth(t *testing.T) {
	// usage inside a content block, or a deeper model, is no count.
	wantRead(t, CountMessages, false,
		`{"content":[{"usage":{"input_tokens":99}}],"metadata":{"usage":{"input_tokens":98},"model":"deep"},"usage":{"output_tokens":1}}`,
		"gen_ai.usage.output_tokens=1", "")
}

func TestAnAnswerThatDoesNotEndGivesNoCount(t *testing.T) {
	c := newCountReader(CountMessages, false)
	c.Write([]byte(`{"usage":{"input_tokens":1}}`))
	if facts, why := c.Result(); facts != nil || why != noEnd {
		t.Fatalf("the result is %v and %q", facts, why)
	}
}

func TestAReaderThatPanicsReadsNoMore(t *testing.T) {
	c := newCountReader(CountMessages, false)
	c.paths, c.doc.caps = nil, nil
	c.doc.keys = [2]string{}
	c.doc.depth = 0
	// A scanner that holds a capture of a missing index panics.
	c.doc.on = &capture{}
	c.doc.object[0] = true
	c.doc.state = stAfter
	c.doc.depth = 100
	c.Write([]byte(`,`))
	c.End()
	if facts, why := c.Result(); facts != nil || why != noReader {
		t.Fatalf("the result is %v and %q", facts, why)
	}
}

func TestAGeminiStreamStatesTheSumsAndTheLastValueOfEachMember(t *testing.T) {
	// Google leaves out a member that is 0, and each event states the usage so
	// far: the last value holds, and no event adds to another.
	answer := sse(
		`data: {"response":{"candidates":[{"content":{}}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40,"candidatesTokenCount":2,"thoughtsTokenCount":5},"modelVersion":"gemini-3.8-flash","responseId":"r1"}}`,
		`data: {"response":{"candidates":[{"content":{}}],"usageMetadata":{"promptTokenCount":100,"toolUsePromptTokenCount":30,"cachedContentTokenCount":40,"candidatesTokenCount":9,"thoughtsTokenCount":5},"modelVersion":"gemini-3.8-flash","responseId":"r1"}}`,
	)
	want := "gen_ai.response.model=gemini-3.8-flash,gen_ai.usage.input_tokens=130,gen_ai.usage.cache_read.input_tokens=40,gen_ai.usage.output_tokens=14"
	wantRead(t, CountGemini, true, answer, want, "")
	wantRead(t, CountGemini, true, strings.ReplaceAll(answer, "\n", "\r\n"), want, "")
	// A sum is stated when one of its members is.
	wantRead(t, CountGemini, true, sse(`data: {"response":{"usageMetadata":{"toolUsePromptTokenCount":7,"thoughtsTokenCount":3}}}`),
		"gen_ai.usage.input_tokens=7,gen_ai.usage.output_tokens=3", "")
	// An event with no usage leaves what the earlier ones stated.
	wantRead(t, CountGemini, true, sse(
		`data: {"response":{"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":1}}}`,
		`data: {"response":{"candidates":[]}}`),
		"gen_ai.usage.input_tokens=4,gen_ai.usage.output_tokens=1", "")
	// A member that is no count states no sum that holds it.
	wantRead(t, CountGemini, true, sse(`data: {"response":{"usageMetadata":{"promptTokenCount":4,"toolUsePromptTokenCount":-1,"candidatesTokenCount":1}}}`),
		"gen_ai.usage.output_tokens=1", "")
	wantRead(t, CountGemini, true, sse(`data: {"response":{"candidates":[]}}`), "", noForm)
}
