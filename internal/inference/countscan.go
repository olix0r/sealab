package inference

import "encoding/json"

// A capture is the value at one path of a document: its bytes up to
// maxValue, or over when the value is longer.
type capture struct {
	path path
	buf  []byte
	over bool
	seen bool
}

// The states of a scanner.
const (
	stValue    = iota // before a value
	stValueEnd        // after "[": a value, or "]"
	stKeyOrEnd        // after "{": a key, or "}"
	stKeyNext         // after ",": a key
	stKey             // in a key
	stColon           // after a key
	stStr             // in a string value
	stScalar          // in a number or a literal
	stAfter           // after a value: "," or a close
	stEnd             // after the top value
)

// scanner follows one JSON value byte by byte, by its depth and its keys. It
// keeps the bytes of the values at the paths that reset gave it, and nothing
// else. It does not check the whole of JSON: it follows the structure, and a
// capture is checked when json reads it.
type scanner struct {
	state  int
	bad    bool
	esc    bool
	depth  int
	object [maxDepth]bool // the containers: true for an object
	keys   [2]string      // the key of the member that the depth 1 and 2 hold
	key    [32]byte
	klen   int
	kover  bool

	caps  []capture
	on    *capture // the capture that is in progress
	onDep int      // the depth of its value
}

func (s *scanner) reset(paths []path) {
	caps := s.caps[:0]
	for _, p := range paths {
		caps = append(caps, capture{path: p})
	}
	*s = scanner{caps: caps}
}

func (s *scanner) get(p path) *capture {
	for i := range s.caps {
		if s.caps[i].path == p && s.caps[i].seen {
			return &s.caps[i]
		}
	}
	return nil
}

// typeOf returns the member "type" of the document, or "" for none.
func (s *scanner) typeOf() string {
	var t string
	if c := s.get(path{"type"}); c != nil && !c.over {
		json.Unmarshal(c.buf, &t)
	}
	return t
}

// finish says that the document ended, and whether it is whole.
func (s *scanner) finish() bool {
	if s.state == stScalar {
		s.valueEnd()
	}
	return !s.bad && s.state == stEnd
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

func (s *scanner) keep(b byte) {
	if c := s.on; c != nil && !c.over {
		if len(c.buf) >= maxValue {
			c.over, c.buf = true, nil
			return
		}
		c.buf = append(c.buf, b)
	}
}

func (s *scanner) step(b byte) {
	if s.bad {
		return
	}
	// A capture keeps every byte of its value. The byte that ends a number
	// or a literal belongs to what follows.
	if s.on != nil && !(s.state == stScalar && s.onDep == s.depth && (isSpace(b) || b == ',' || b == '}' || b == ']')) {
		s.keep(b)
	}
	s.dispatch(b)
}

// dispatch moves the state by the byte b, which a capture has kept already.
func (s *scanner) dispatch(b byte) {
	switch s.state {
	case stValue, stValueEnd:
		switch {
		case isSpace(b):
		case b == ']' && s.state == stValueEnd:
			s.close(b)
		default:
			s.begin(b)
		}
	case stKeyOrEnd, stKeyNext:
		switch {
		case isSpace(b):
		case b == '}' && s.state == stKeyOrEnd:
			s.close(b)
		case b == '"':
			s.state, s.klen, s.kover, s.esc = stKey, 0, false, false
		default:
			s.bad = true
		}
	case stKey:
		switch {
		case s.esc:
			s.esc = false
			s.keyByte(b)
		case b == '\\':
			s.esc = true
			s.keyByte(b)
		case b == '"':
			s.state = stColon
			if s.depth <= len(s.keys) {
				s.keys[s.depth-1] = ""
				if !s.kover {
					s.keys[s.depth-1] = string(s.key[:s.klen])
				}
			}
		default:
			s.keyByte(b)
		}
	case stColon:
		switch {
		case isSpace(b):
		case b == ':':
			s.state = stValue
		default:
			s.bad = true
		}
	case stStr:
		switch {
		case s.esc:
			s.esc = false
		case b == '\\':
			s.esc = true
		case b == '"':
			s.valueEnd()
		}
	case stScalar:
		if isSpace(b) || b == ',' || b == '}' || b == ']' {
			s.valueEnd()
			s.dispatch(b)
		}
	case stAfter:
		switch {
		case isSpace(b):
		case b == ',':
			if s.object[s.depth-1] {
				s.state = stKeyNext
			} else {
				s.state = stValue
			}
		case b == '}' || b == ']':
			s.close(b)
		default:
			s.bad = true
		}
	case stEnd:
		if !isSpace(b) {
			s.bad = true
		}
	}
}

func (s *scanner) keyByte(b byte) {
	if s.klen < len(s.key) {
		s.key[s.klen] = b
		s.klen++
	} else {
		s.kover = true
	}
}

// begin starts a value with its first byte b.
func (s *scanner) begin(b byte) {
	started := s.on == nil
	if started && s.depth > 0 && s.depth <= len(s.keys) && s.object[s.depth-1] {
		for i := range s.caps {
			c := &s.caps[i]
			if c.path[0] == s.keys[0] && (s.depth == 1 && c.path[1] == "" || s.depth == 2 && s.object[0] && c.path[1] == s.keys[1]) {
				*c = capture{path: c.path, seen: true, buf: c.buf[:0]}
				s.on, s.onDep = c, s.depth
			}
		}
	}
	if started && s.on != nil {
		s.keep(b)
	}
	switch {
	case b == '{' || b == '[':
		if s.depth == maxDepth {
			s.bad = true
			return
		}
		s.object[s.depth] = b == '{'
		s.depth++
		if b == '{' {
			s.state = stKeyOrEnd
		} else {
			s.state = stValueEnd
		}
	case b == '"':
		s.state, s.esc = stStr, false
	case b == '-' || b >= '0' && b <= '9' || b == 't' || b == 'f' || b == 'n':
		s.state = stScalar
	default:
		s.bad = true
	}
}

// close ends the container with its last byte b.
func (s *scanner) close(b byte) {
	if s.depth == 0 || s.object[s.depth-1] != (b == '}') {
		s.bad = true
		return
	}
	s.depth--
	s.valueEnd()
}

// valueEnd is called when a value is whole, and its last byte is kept.
func (s *scanner) valueEnd() {
	if s.on != nil && s.onDep == s.depth {
		s.on = nil
	}
	if s.depth == 0 {
		s.state = stEnd
	} else {
		s.state = stAfter
	}
}
