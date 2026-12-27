package inference

import (
	"bytes"
	"encoding/json"
	"strconv"

	"tangled.org/olix0r.net/sealab/service"
)

// CountForm names the form in which a provider states the count of tokens in
// its answer. The zero value is no form: the service states no count.
// docs/reference/inference.md, "The count of tokens", gives the forms.
type CountForm int

const (
	// CountMessages is the form of the Anthropic Messages API, and of the
	// llama.cpp server. The input is the sum of three members of usage.
	CountMessages CountForm = iota + 1
	// CountResponses is the form of the OpenAI Responses API. The input
	// holds the cached tokens already.
	CountResponses
	// CountGemini is the form of the Antigravity CLI's calls of Google's
	// streamGenerateContent with the query alt=sse, and of generateContent.
	// Each event of the stream states the usage so far in
	// response.usageMetadata, and the one object of a plain answer states it
	// at the same place. Google leaves out a member that is 0.
	CountGemini
)

// The keys of the facts of a model call.
const (
	factModel      = "gen_ai.response.model"
	factInput      = "gen_ai.usage.input_tokens"
	factCacheRead  = "gen_ai.usage.cache_read.input_tokens"
	factCacheWrite = "gen_ai.usage.cache_write.input_tokens"
	factOutput     = "gen_ai.usage.output_tokens"
)

// The texts of the line's no_count. Each says the cause and holds no byte of
// the provider.
const (
	noAnswer   = "the provider gave no answer to pass"
	noStatus   = "the status of the answer is not 2xx"
	noEncoding = "the answer is compressed"
	noForm     = "the answer has no count in a form that the service knows"
	noBound    = "a value of the answer is above its bound"
	noReader   = "the reader of the answer failed"
	noEnd      = "the answer did not end whole"
)

// maxValue bounds each value that the reader keeps.
const maxValue = 4 << 10

// maxDepth bounds the depth of the JSON that the reader follows.
const maxDepth = 32

// The kinds of token.
const (
	kInput = iota
	kCacheRead
	kCacheWrite
	kOutput
	// The members that CountGemini adds to the input and to the output.
	kToolUse
	kThoughts
	kinds
)

// count is one kind of token. A kind that is not ok is not stated; one that
// is bad broke the rule of a count, and stays not stated.
type count struct {
	v       int64
	ok, bad bool
}

// countReader reads the count of tokens from the bytes of one answer. It does
// no I/O, starts no goroutine and holds no more than the values at the paths
// of its form, each up to maxValue bytes. A countReader is not safe for
// concurrent use.
type countReader struct {
	form   CountForm
	stream bool
	paths  []path
	doc    scanner

	// The lines of an event stream.
	lpos      int // the bytes of the line so far, at most 6
	head      [5]byte
	isData    bool
	skipSpace bool
	sawCR     bool
	started   bool // the event has data

	model  string
	counts [kinds]count
	over   bool
	failed bool
	ended  bool
}

// A path is the key of a member of the document, or the keys of a member of a
// member.
type path [2]string

func newCountReader(form CountForm, stream bool) *countReader {
	c := &countReader{form: form, stream: stream}
	c.paths = []path{{"usage"}, {"model"}}
	switch {
	case form == CountGemini:
		c.paths = []path{{"response", "usageMetadata"}, {"response", "modelVersion"}}
	case !stream:
	case form == CountMessages:
		c.paths = append(c.paths, path{"type"}, path{"message", "usage"}, path{"message", "model"})
	default:
		c.paths = append(c.paths, path{"type"}, path{"response", "usage"}, path{"response", "model"})
	}
	c.doc.reset(c.paths)
	return c
}

// Write reads p, which the caller has got. It keeps no reference to p. A panic
// of the reader ends its reading.
func (c *countReader) Write(p []byte) {
	if c.failed || c.ended {
		return
	}
	defer c.recoverReader()
	if !c.stream {
		for _, b := range p {
			c.doc.step(b)
		}
		return
	}
	for _, b := range p {
		c.sseByte(b)
	}
}

func (c *countReader) recoverReader() {
	if recover() != nil {
		c.failed = true
	}
}

// sseByte reads one byte of an event stream. A line that starts with "data:"
// feeds the rest of the line to the scanner, and an empty line ends the event.
func (c *countReader) sseByte(b byte) {
	if b == '\n' && c.sawCR {
		c.sawCR = false
		return
	}
	c.sawCR = false
	if b == '\r' || b == '\n' {
		c.sawCR = b == '\r'
		if c.lpos == 0 {
			c.endEvent()
		}
		c.lpos, c.isData = 0, false
		return
	}
	switch {
	case c.lpos < len(c.head):
		c.head[c.lpos] = b
		c.lpos++
		if c.lpos == len(c.head) && string(c.head[:]) == "data:" {
			c.isData, c.skipSpace = true, true
			if c.started {
				c.doc.step('\n')
			}
		}
	case c.isData:
		if c.lpos < len(c.head)+1 {
			c.lpos++
		}
		if c.skipSpace && b == ' ' {
			c.skipSpace = false
			return
		}
		c.skipSpace = false
		c.started = true
		c.doc.step(b)
	default:
		if c.lpos < len(c.head)+1 {
			c.lpos++
		}
	}
}

// endEvent takes the document of the event, if it has one.
func (c *countReader) endEvent() {
	if c.started {
		c.take()
	}
	c.started = false
	c.doc.reset(c.paths)
}

// End says that the answer ended whole. It takes the document that is not
// yet taken: the body of a plain answer, or an event with no empty line after
// it.
func (c *countReader) End() {
	if c.failed || c.ended {
		return
	}
	defer c.recoverReader()
	if c.stream {
		if c.started {
			c.take()
		}
	} else {
		c.take()
	}
	c.ended = true
}

// take reads the counts of the document that the scanner holds.
func (c *countReader) take() {
	if !c.doc.finish() {
		return
	}
	var usage, model *capture
	withOutput := true
	switch {
	case c.form == CountGemini:
		usage, model = c.doc.get(path{"response", "usageMetadata"}), c.doc.get(path{"response", "modelVersion"})
	case !c.stream:
		usage, model = c.doc.get(path{"usage"}), c.doc.get(path{"model"})
	case c.form == CountMessages:
		switch c.doc.typeOf() {
		case "message_start":
			usage, model = c.doc.get(path{"message", "usage"}), c.doc.get(path{"message", "model"})
			// llama.cpp states 0 here, before it makes a token.
			withOutput = false
		case "message_delta":
			usage = c.doc.get(path{"usage"})
		}
	default:
		if c.doc.typeOf() == "response.completed" {
			usage, model = c.doc.get(path{"response", "usage"}), c.doc.get(path{"response", "model"})
		}
	}
	for _, v := range []*capture{usage, model} {
		if v != nil && v.over {
			c.over = true
		}
	}
	if usage != nil && !usage.over {
		c.usage(usage.buf, withOutput)
	}
	if model != nil && !model.over {
		var s string
		if json.Unmarshal(model.buf, &s) == nil && s != "" {
			c.model = s
		}
	}
}

// usage reads the counts of a usage object. A member that is null or absent
// changes nothing.
func (c *countReader) usage(raw []byte, withOutput bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	set := func(k int, raw json.RawMessage) { c.counts[k].set(raw) }
	if c.form == CountGemini {
		set(kInput, m["promptTokenCount"])
		set(kToolUse, m["toolUsePromptTokenCount"])
		set(kCacheRead, m["cachedContentTokenCount"])
		set(kOutput, m["candidatesTokenCount"])
		set(kThoughts, m["thoughtsTokenCount"])
		return
	}
	if c.form == CountMessages {
		set(kInput, m["input_tokens"])
		set(kCacheRead, m["cache_read_input_tokens"])
		set(kCacheWrite, m["cache_creation_input_tokens"])
	} else {
		var d map[string]json.RawMessage
		if json.Unmarshal(m["input_tokens_details"], &d) == nil {
			set(kCacheRead, d["cached_tokens"])
			set(kCacheWrite, d["cache_write_tokens"])
		}
		set(kInput, m["input_tokens"])
	}
	if withOutput {
		set(kOutput, m["output_tokens"])
	}
}

// set replaces the count with raw, which must be a whole number from 0 up
// that fits in an int64. null and nothing change the count.
func (k *count) set(raw json.RawMessage) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" || k.bad {
		return
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || v < 0 || raw[0] == '+' {
		*k = count{bad: true}
		return
	}
	k.v, k.ok = v, true
}

// sum adds the counts that are stated, and states the sum when one of them is.
// A count that is bad, or a sum that does not fit in an int64, is not stated.
func sum(parts ...count) count {
	var total count
	for _, p := range parts {
		if p.bad || p.ok && total.v > 1<<63-1-p.v {
			return count{}
		}
		if p.ok {
			total.v, total.ok = total.v+p.v, true
		}
	}
	return total
}

// Result returns the facts of the answer in the order of their keys in the
// vocabulary, or no facts and the text of the cause. Call it after End.
func (c *countReader) Result() ([]service.Fact, string) {
	k := c.counts
	if c.form == CountMessages && k[kInput].ok {
		sum := k[kInput].v
		for _, extra := range []count{k[kCacheRead], k[kCacheWrite]} {
			if extra.bad {
				k[kInput].ok = false
			}
			if extra.ok {
				if sum > 1<<63-1-extra.v {
					k[kInput].ok = false
					break
				}
				sum += extra.v
			}
		}
		k[kInput].v = sum
	}
	if c.form == CountGemini {
		// The cache read is a part of promptTokenCount already.
		k[kInput] = sum(k[kInput], k[kToolUse])
		k[kOutput] = sum(k[kOutput], k[kThoughts])
	}
	var facts []service.Fact
	for i, key := range [kOutput + 1]string{factInput, factCacheRead, factCacheWrite, factOutput} {
		if k[i].ok {
			facts = append(facts, service.Fact{Key: key, Value: strconv.FormatInt(k[i].v, 10)})
		}
	}
	switch {
	case c.failed:
		return nil, noReader
	case c.over:
		return nil, noBound
	case !c.ended:
		return nil, noEnd
	case len(facts) == 0:
		return nil, noForm
	}
	if c.model != "" {
		facts = append([]service.Fact{{Key: factModel, Value: c.model}}, facts...)
	}
	return facts, ""
}
