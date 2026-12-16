package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Script is what the stand-in plays: the model's answer for each call of a
// conversation, in order.
type Script struct {
	// Task, when set, is a regex that the text of a conversation's first
	// message, its task, must match for this script to play it. Several
	// scripts can serve at once, one for each task, as a parent agent and
	// the child agent that it runs. A script without Task plays any task.
	Task string `json:"task"`
	// Values are taken from the task or from the results of earlier tool
	// calls, and fill {{name}} in a later step.
	Values map[string]Value `json:"values"`
	Steps  []Step           `json:"steps"`

	// Name names the script in the record, such as its file's name.
	Name string `json:"-"`

	taskRE *regexp.Regexp
}

// Value is one value that a tool result gives.
type Value struct {
	// Step is the index of the step whose result the value comes from.
	// When absent, the latest result that matches gives it.
	Step *int `json:"step"`
	// Task takes the value from the task, the text of the first message,
	// and not from a result. A script then holds no word of the task that
	// the task itself gives, such as a label.
	Task bool `json:"task"`
	// Regex finds the value in the result: its first group, or the whole
	// match when it has no group.
	Regex string `json:"regex"`

	re *regexp.Regexp
}

// Step is one answer of the model. It has a Bash command or a text.
type Step struct {
	// Bash is a command that the model asks the harness's Bash tool to run.
	Bash string `json:"bash"`
	// Description goes with the command, as a model gives one.
	Description string `json:"description"`
	// Text is a final text, which ends the conversation.
	Text string `json:"text"`
	// Fail makes the first calls that reach this step fail.
	Fail *Fail `json:"fail"`
	// Hold is a number of seconds that each call of this step waits
	// before its answer begins, as a slow model does. The record holds the
	// call from its arrival.
	Hold float64 `json:"hold"`
}

// Fail is a failure of a step's first calls in each conversation.
type Fail struct {
	// As is rate_limit (a 429), overloaded (a 529) or cut (an answer that
	// breaks off after its status).
	As string `json:"as"`
	// Times is the number of calls that fail, 1 when absent.
	Times int `json:"times"`
}

// fails reports whether a step of the script fails.
func (s *Script) fails() bool {
	for _, st := range s.Steps {
		if st.Fail != nil {
			return true
		}
	}
	return false
}

var placeholderRE = regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)

// Parse reads a script and checks it.
func Parse(data []byte) (*Script, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var s Script
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("the script is not a script: %w", err)
	}
	if len(s.Steps) == 0 {
		return nil, errors.New("the script has no step")
	}
	if s.Task != "" {
		re, err := regexp.Compile(s.Task)
		if err != nil {
			return nil, fmt.Errorf("the task: %w", err)
		}
		s.taskRE = re
	}
	for name, v := range s.Values {
		re, err := regexp.Compile(v.Regex)
		if err != nil {
			return nil, fmt.Errorf("the value %s: %w", name, err)
		}
		if re.NumSubexp() > 1 {
			return nil, fmt.Errorf("the value %s: the regex has more than one group", name)
		}
		if v.Task && v.Step != nil {
			return nil, fmt.Errorf("the value %s: it comes from the task or from a step, and not both", name)
		}
		v.re = re
		s.Values[name] = v
	}
	for i, st := range s.Steps {
		if (st.Bash == "") == (st.Text == "") {
			return nil, fmt.Errorf("step %d needs a bash command or a text, and not both", i)
		}
		if st.Hold < 0 {
			return nil, fmt.Errorf("step %d holds %v seconds", i, st.Hold)
		}
		if f := st.Fail; f != nil {
			if f.As != "rate_limit" && f.As != "overloaded" && f.As != "cut" {
				return nil, fmt.Errorf("step %d fails as %q: use rate_limit, overloaded or cut", i, f.As)
			}
			if f.Times < 0 {
				return nil, fmt.Errorf("step %d fails %d times", i, f.Times)
			}
			if f.Times == 0 {
				f.Times = 1
			}
		}
		for _, m := range placeholderRE.FindAllStringSubmatch(st.Bash+st.Text, -1) {
			v, ok := s.Values[m[1]]
			if !ok {
				return nil, fmt.Errorf("step %d uses {{%s}}, which the script does not define", i, m[1])
			}
			if v.Step != nil && (*v.Step >= i || *v.Step < 0 || s.Steps[*v.Step].Bash == "") {
				return nil, fmt.Errorf("step %d uses {{%s}}, which comes from step %d: that is no earlier bash step", i, m[1], *v.Step)
			}
		}
	}
	return &s, nil
}

// plays reports whether the script plays a conversation with this task.
func (s *Script) plays(task string) bool {
	return s.taskRE == nil || s.taskRE.MatchString(task)
}

// fill replaces each {{name}} in text with its value from the task or from
// results, the result of each step so far. A value that nothing gives is a
// line that says so, so that a check of the text fails.
func (s *Script) fill(text, task string, results []string) string {
	return placeholderRE.ReplaceAllStringFunc(text, func(m string) string {
		name := m[2 : len(m)-2]
		v := s.Values[name]
		try := func(r string) (string, bool) {
			g := v.re.FindStringSubmatch(r)
			switch {
			case g == nil:
				return "", false
			case len(g) > 1:
				return g[1], true
			}
			return g[0], true
		}
		if v.Task {
			if got, ok := try(task); ok {
				return got
			}
		} else if v.Step != nil {
			if *v.Step < len(results) {
				if got, ok := try(results[*v.Step]); ok {
					return got
				}
			}
		} else {
			for i := len(results) - 1; i >= 0; i-- {
				if got, ok := try(results[i]); ok {
					return got
				}
			}
		}
		return "stand-in: no value for " + name
	})
}

// conversation is what a request says about its conversation.
type conversation struct {
	Model    string    `json:"model"`
	Stream   bool      `json:"stream"`
	System   any       `json:"system"`
	Tools    []tool    `json:"tools"`
	Messages []message `json:"messages"`
}

type tool struct {
	Name string `json:"name"`
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type block struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Content json.RawMessage `json:"content"`
	IsError bool            `json:"is_error"`
}

// step is the index of the step that answers this call: the number of the
// model's answers so far. A retry of a call has the same messages, and gets
// the same step.
func (c *conversation) step() int {
	n := 0
	for _, m := range c.Messages {
		if m.Role == "assistant" {
			n++
		}
	}
	return n
}

// results returns the tool result that follows each answer of the model so
// far, in order: the text of the user message after the k-th assistant
// message is the result of step k.
func (c *conversation) results() (results []string, lastError bool) {
	answered := false
	for _, m := range c.Messages {
		switch m.Role {
		case "assistant":
			answered = true
		case "user":
			if !answered {
				continue
			}
			answered = false
			text, isErr := toolResults(m.Content)
			results = append(results, text)
			lastError = isErr
		}
	}
	return results, lastError
}

// toolResults returns the text of the tool results in a message's content.
func toolResults(content json.RawMessage) (string, bool) {
	var blocks []block
	if json.Unmarshal(content, &blocks) != nil {
		return "", false
	}
	var b strings.Builder
	isErr := false
	for _, bl := range blocks {
		if bl.Type != "tool_result" {
			continue
		}
		isErr = isErr || bl.IsError
		b.WriteString(textOf(bl.Content))
	}
	return b.String(), isErr
}

// textOf returns the text of a content that is a string or a list of blocks.
func textOf(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []block
	json.Unmarshal(content, &blocks)
	var b strings.Builder
	for _, bl := range blocks {
		b.WriteString(bl.Text)
	}
	return b.String()
}

// systemText returns the text of the system prompt.
func (c *conversation) systemText() string {
	switch v := c.System.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, x := range v {
			if m, ok := x.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

// task returns the text of the first message, which holds the task.
func (c *conversation) task() string {
	if len(c.Messages) == 0 {
		return ""
	}
	return textOf(c.Messages[0].Content)
}

// firstMessage returns the content of the first message, which differs
// between two conversations of two tasks.
func (c *conversation) firstMessage() []byte {
	if len(c.Messages) == 0 {
		return nil
	}
	return c.Messages[0].Content
}
