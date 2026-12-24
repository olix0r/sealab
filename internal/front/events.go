package front

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode"
)

// say writes one line of the log for one step: each run of white space or
// control characters is one space, and the line has at most 200 characters.
func say(text string) {
	var line []rune
	space := false
	for _, r := range text {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			if space {
				continue
			}
			space, r = true, ' '
		} else {
			space = false
		}
		if line = append(line, r); len(line) == 200 {
			break
		}
	}
	fmt.Fprintln(os.Stderr, string(line))
}

type object = map[string]json.RawMessage

// asObject returns the members of raw, when raw is an object.
func asObject(raw []byte) (object, bool) {
	var o object
	err := json.Unmarshal(raw, &o)
	return o, err == nil && o != nil
}

func asString(raw json.RawMessage) (string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

// text is raw as a string: a string as it is, and any other value as its JSON,
// null when it is not there.
func text(raw json.RawMessage) string {
	if s, ok := asString(raw); ok {
		return s
	}
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil {
		return "null"
	}
	return out.String()
}

// firstString returns the first string value in raw, in the order of the text,
// which a map does not keep. The name of a member is no value.
func firstString(raw json.RawMessage) (string, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	// object says of each open object or array whether it is an object, and
	// name that the next string is the name of a member.
	var object []bool
	name := false
	for {
		token, err := d.Token()
		if err != nil {
			return "", false
		}
		switch t := token.(type) {
		case json.Delim:
			if t == '{' || t == '[' {
				name = t == '{'
				object = append(object, name)
				continue
			}
			object = object[:len(object)-1]
		case string:
			if !name {
				return t, true
			}
			name = false
			continue
		}
		name = len(object) > 0 && object[len(object)-1]
	}
}

// tool is the line of a call of a tool: its name, and the first string of its
// input, or the input as JSON.
func tool(name, input json.RawMessage) string {
	of, ok := firstString(input)
	if !ok {
		of = text(input)
	}
	return text(name) + ": " + of
}

// claudeFilter takes the events of Claude Code. A line that is no object is a
// line of the log. Only the result event gives standard output.
func claudeFilter() func(line string) {
	return func(line string) {
		event, ok := asObject([]byte(line))
		if !ok {
			say(line)
			return
		}
		switch text(event["type"]) {
		case "assistant":
			message, _ := asObject(event["message"])
			var content []json.RawMessage
			json.Unmarshal(message["content"], &content)
			for _, raw := range content {
				part, _ := asObject(raw)
				switch text(part["type"]) {
				case "tool_use":
					say(tool(part["name"], part["input"]))
				case "text":
					if s, ok := asString(part["text"]); ok {
						say(s)
					}
				}
			}
		case "result":
			if s, ok := asString(event["result"]); ok {
				fmt.Println(s)
			}
		}
	}
}

// agyFilter takes the events of agy. A tool call is logged at its start, with
// the state ACTIVE: the same call comes again with DONE. A text comes in parts
// with one step_index, and the part with the state DONE is the last one. An
// error in the result event is the final message too, because the result's
// response is empty then. The final message ends with one newline.
func agyFilter() func(line string) {
	parts := map[string]string{}
	log := func(s string) {
		if s != "" {
			say(s)
		}
	}
	return func(line string) {
		event, ok := asObject([]byte(line))
		if !ok {
			log(line)
			return
		}
		switch text(event["event"]) {
		case "step_update":
			step, _ := asObject(event["step_update"])
			switch text(step["step_type"]) {
			case "tool":
				if text(step["state"]) == "ACTIVE" {
					info, _ := asObject(step["tool_info"])
					log(tool(step["tool_name"], info["parameters"]))
				}
			case "agent_response":
				index := text(step["step_index"])
				delta, _ := asString(step["text_delta"])
				parts[index] += delta
				if text(step["state"]) == "DONE" {
					log(parts[index])
					delete(parts, index)
				}
			}
		case "result":
			result, _ := asObject(event["result"])
			final := result["error"]
			if s := string(final); s == "" || s == "null" || s == "false" {
				final = result["response"]
			}
			if s, ok := asString(final); ok {
				fmt.Println(strings.TrimRight(s, "\n"))
			}
		}
	}
}
