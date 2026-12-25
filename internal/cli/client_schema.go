package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// description is what a service says about itself, as an entry of the answer
// to the root request or as the answer to a request for one service.
type description struct {
	Service string `json:"service"`
	// Protocol is the protocol that a service states in its description,
	// which the Linker passes into a listing.
	Protocol string `json:"protocol"`
	// Server says that a task serves the name, as the entry of a name that a
	// server serves does.
	Server      bool        `json:"server"`
	Description string      `json:"description"`
	Endpoints   []*endpoint `json:"endpoints"`
	Error       *apiError   `json:"error"`
	// Entries are what is directly below a path that is a set: a bind goes
	// below it, or its server answers with a set. Set says that the path of
	// this description is a set, as in an entry of Entries, and in the entry of
	// GET / of a server that answers with a set.
	Entries []*description `json:"entries,omitzero"`
	Set     bool           `json:"set,omitempty"`

	// Source is where a name that leads to no service of the host leads, as
	// Show gives it, for a description that heldBy cannot read.
	Source string `json:"-"`

	// notRead says that heldBy gave no description: the name leads to no
	// service of the host, or goes on below a service of the host where the
	// caller can write no path (see unwritable). Source is empty for a name that the
	// caller's base holds from above.
	notRead bool `json:"-"`

	// served says that the host read the description from the server that
	// the name leads to, and the name leads to no service of the host. Source
	// then says where it leads.
	served bool `json:"-"`

	raw json.RawMessage
}

// UnmarshalJSON keeps the description as received, for the output of --json.
func (d *description) UnmarshalJSON(data []byte) error {
	type plain description
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*d = description(p)
	d.raw = append(json.RawMessage(nil), data...)
	return nil
}

// MarshalJSON writes the description as received, under the name of its
// member service, which may be a realm's name for a service of the caller's.
func (d *description) MarshalJSON() ([]byte, error) {
	if d.Error != nil || len(d.raw) == 0 {
		return json.Marshal(struct {
			Service string    `json:"service"`
			Source  string    `json:"source,omitempty"`
			Error   *apiError `json:"error,omitempty"`
		}{d.Service, d.Source, d.Error})
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(d.raw, &m); err != nil {
		return nil, err
	}
	m["service"], _ = json.Marshal(d.Service)
	return json.Marshal(m)
}

type endpoint struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  *schema         `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
	Examples     []example       `json:"examples"`

	raw      json.RawMessage
	inputRaw json.RawMessage
}

type example struct {
	Input  json.RawMessage `json:"input"`
	Output json.RawMessage `json:"output"`
}

// UnmarshalJSON keeps the entry as received, for the output of --json.
func (e *endpoint) UnmarshalJSON(data []byte) error {
	type plain endpoint
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*e = endpoint(p)
	e.raw = append(json.RawMessage(nil), data...)
	var in struct {
		InputSchema json.RawMessage `json:"inputSchema"`
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	e.inputRaw = in.InputSchema
	return nil
}

// hasSchemas reports whether e has its schemas, and is not an endpoint in
// another format.
func (e *endpoint) hasSchemas() bool { return len(e.inputRaw) > 0 || len(e.OutputSchema) > 0 }

// schema is the subset of JSON Schema that the client reads.
type schema struct {
	Type                 any                `json:"type"`
	Description          string             `json:"description"`
	Properties           map[string]*schema `json:"properties"`
	Required             []string           `json:"required"`
	Items                *schema            `json:"items"`
	AdditionalProperties json.RawMessage    `json:"additionalProperties"`

	raw json.RawMessage
}

// UnmarshalJSON keeps the schema as received, to show it in a message.
func (s *schema) UnmarshalJSON(data []byte) error {
	type plain schema
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*s = schema(p)
	s.raw = append(json.RawMessage(nil), data...)
	return nil
}

// kind returns the one non-null type of the schema, or "".
func (s *schema) kind() string {
	if k := s.kinds(); len(k) == 1 {
		return k[0]
	}
	return ""
}

// kinds returns the non-null types of the schema, sorted.
func (s *schema) kinds() []string {
	if s == nil {
		return nil
	}
	switch t := s.Type.(type) {
	case string:
		return []string{t}
	case []any:
		var k []string
		for _, v := range t {
			if str, ok := v.(string); ok && str != "null" {
				k = append(k, str)
			}
		}
		sort.Strings(k)
		return k
	}
	return nil
}

// valueSchema returns the schema of the values of an object, if the schema
// gives one.
func (s *schema) valueSchema() *schema {
	if len(s.AdditionalProperties) == 0 || s.AdditionalProperties[0] != '{' {
		return nil
	}
	var v schema
	if json.Unmarshal(s.AdditionalProperties, &v) != nil {
		return nil
	}
	return &v
}

// pairKind says how key=value pairs carry a member: "string", "integer",
// "number", "boolean", "array" (of one of those), "object" (of strings), or
// "names" (a list of strings or an object of strings, such as the names
// that a new realm is given). It returns "" when the pairs cannot carry the member.
func (s *schema) pairKind() string {
	if k := s.kinds(); len(k) == 2 && k[0] == "array" && k[1] == "object" {
		if s.Items.kind() == "string" && s.valueSchema() != nil && s.valueSchema().kind() == "string" {
			return "names"
		}
		return ""
	}
	switch k := s.kind(); k {
	case "string", "integer", "number", "boolean":
		return k
	case "array":
		if scalar(s.Items.kind()) {
			return "array"
		}
	case "object":
		if v := s.valueSchema(); v != nil && v.kind() == "string" {
			return "object"
		}
	}
	return ""
}

func scalar(k string) bool {
	return k == "string" || k == "integer" || k == "number" || k == "boolean"
}

// typeName says the type of a member in a few words.
func (s *schema) typeName() string {
	switch s.pairKind() {
	case "array":
		return "array of " + s.Items.kind()
	case "object":
		return "object of strings"
	case "names":
		return "array of string or object of strings"
	}
	if k := s.kind(); k != "" {
		return k
	}
	return "any"
}

func (s *schema) required(name string) bool {
	for _, r := range s.Required {
		if r == name {
			return true
		}
	}
	return false
}

func (s *schema) memberNames() []string {
	var names []string
	for n := range s.Properties {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// memberList lists the names of the members of the input schema, for a
// refusal: each name, and "(required)" after one that is.
func (s *schema) memberList() string {
	var names []string
	for _, n := range s.memberNames() {
		if s.required(n) {
			n += " (required)"
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		return "none: the endpoint takes an empty body"
	}
	return strings.Join(names, ", ")
}

func prettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// buildBody types the pairs by the input schema of the endpoint and returns
// the JSON body. label is SERVICE/ENDPOINT, for messages.
func buildBody(label string, ep *endpoint, pairs []string) ([]byte, error) {
	in := ep.InputSchema
	if in == nil {
		in = &schema{}
	}
	body := map[string]any{}
	for _, p := range pairs {
		key, value, ok := strings.Cut(p, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("%q is not KEY=VALUE; the members of %s are %s", p, label, in.memberList())
		}
		name, sub, dotted := key, "", false
		if _, whole := in.Properties[key]; !whole {
			name, sub, dotted = strings.Cut(key, ".")
		}
		m, ok := in.Properties[name]
		if !ok {
			return nil, fmt.Errorf("%q is not a member of the input of %s; its members are %s", key, label, in.memberList())
		}
		kind := m.pairKind()
		if kind == "" {
			return nil, fmt.Errorf("member %q of %s has the type %s, and KEY=VALUE pairs cannot carry it: give the whole body as one argument '{...}'",
				name, label, m.typeName())
		}
		if kind == "names" {
			// NAME=V adds V to the list, and NAME.K=V binds K to V. A
			// list means each name under itself, so with both forms,
			// each name of the list binds under itself.
			if dotted && sub == "" {
				return nil, fmt.Errorf("member %q takes %s=VALUE or %s.KEY=VALUE", name, name, name)
			}
			if err := addName(body, name, sub, value, dotted); err != nil {
				return nil, err
			}
			continue
		}
		if kind == "object" {
			if !dotted || sub == "" {
				return nil, fmt.Errorf("member %q is an object of strings: give each value as %s.KEY=VALUE", name, name)
			}
			obj, _ := body[name].(map[string]any)
			if obj == nil {
				obj = map[string]any{}
				body[name] = obj
			}
			if _, dup := obj[sub]; dup {
				return nil, fmt.Errorf("member %q has the key %q twice", name, sub)
			}
			obj[sub] = value
			continue
		}
		if dotted {
			return nil, fmt.Errorf("member %q is %s, not an object: give it as %s=VALUE", name, m.typeName(), name)
		}
		if kind == "array" {
			v, err := typed(name, m.Items.kind(), value)
			if err != nil {
				return nil, err
			}
			arr, _ := body[name].([]any)
			body[name] = append(arr, v)
			continue
		}
		if _, dup := body[name]; dup {
			return nil, fmt.Errorf("member %q is %s and takes one value, but it is given twice", name, kind)
		}
		v, err := typed(name, kind, value)
		if err != nil {
			return nil, err
		}
		body[name] = v
	}
	var missing []string
	for _, r := range in.Required {
		if _, ok := body[r]; !ok {
			missing = append(missing, r)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s needs the member %s", label, strings.Join(missing, " and "))
	}
	return json.Marshal(body)
}

// addName adds one pair of a member of the kind "names" to body: the value
// to the list, or the key sub with the value to the object. A list turns into
// an object, each name under itself, at the first key.
func addName(body map[string]any, name, sub, value string, dotted bool) error {
	list, _ := body[name].([]any)
	obj, isObj := body[name].(map[string]any)
	if !dotted && !isObj {
		body[name] = append(list, value)
		return nil
	}
	if !isObj {
		obj = map[string]any{}
		for _, v := range list {
			obj[v.(string)] = v
		}
		body[name] = obj
	}
	key := sub
	if !dotted {
		key = value
	}
	if _, dup := obj[key]; dup {
		return fmt.Errorf("member %q has the key %q twice", name, key)
	}
	obj[key] = value
	return nil
}

// typed parses a value as the given scalar type.
func typed(member, kind, value string) (any, error) {
	bad := func() (any, error) {
		return nil, fmt.Errorf("member %q is %s, and %q is not %s", member, kind, value, article(kind))
	}
	switch kind {
	case "integer":
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return bad()
		}
		return n, nil
	case "number":
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return bad()
		}
		return f, nil
	case "boolean":
		switch value {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return bad()
	}
	return value, nil
}

func article(kind string) string {
	if kind == "integer" {
		return "an integer"
	}
	if kind == "boolean" {
		return "true or false"
	}
	return "a " + kind
}

// examplePairs returns the KEY=VALUE pairs that send an example input, or
// false when pairs cannot send it.
func examplePairs(in *schema, input json.RawMessage) ([]string, bool) {
	if in == nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		return nil, false
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var pairs []string
	for _, k := range keys {
		m, ok := in.Properties[k]
		if !ok || strings.Contains(k, "=") {
			return nil, false
		}
		kind := m.pairKind()
		if kind == "names" {
			// An example is a list or an object, and its pairs are of
			// that form alone.
			if trimmed := bytes.TrimSpace(obj[k]); len(trimmed) > 0 && trimmed[0] == '[' {
				kind = "array"
			} else {
				kind = "object"
			}
		}
		switch kind {
		case "array":
			var items []json.RawMessage
			if json.Unmarshal(obj[k], &items) != nil || len(items) == 0 {
				return nil, false
			}
			for _, it := range items {
				v, ok := scalarText(m.Items.kind(), it)
				if !ok {
					return nil, false
				}
				pairs = append(pairs, k+"="+v)
			}
		case "object":
			var vals map[string]string
			if json.Unmarshal(obj[k], &vals) != nil || len(vals) == 0 {
				return nil, false
			}
			subs := make([]string, 0, len(vals))
			for s := range vals {
				subs = append(subs, s)
			}
			sort.Strings(subs)
			for _, s := range subs {
				if s == "" || strings.Contains(s, "=") {
					return nil, false
				}
				pairs = append(pairs, k+"."+s+"="+vals[s])
			}
		case "":
			return nil, false
		default:
			v, ok := scalarText(m.pairKind(), obj[k])
			if !ok {
				return nil, false
			}
			pairs = append(pairs, k+"="+v)
		}
	}
	return pairs, true
}

// scalarText returns the text that a pair carries for a JSON scalar.
func scalarText(kind string, raw json.RawMessage) (string, bool) {
	text := strings.TrimSpace(string(raw))
	switch kind {
	case "string":
		var s string
		return s, json.Unmarshal(raw, &s) == nil
	case "boolean":
		return text, text == "true" || text == "false"
	case "integer":
		_, err := strconv.ParseInt(text, 10, 64)
		return text, err == nil
	case "number":
		f, err := strconv.ParseFloat(text, 64)
		return text, err == nil && !math.IsInf(f, 0)
	}
	return "", false
}
