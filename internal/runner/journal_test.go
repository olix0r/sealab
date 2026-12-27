package runner

import (
	"io"
	"strings"
	"testing"
)

// The bytes of an entry are its MESSAGE and a newline. A MESSAGE that is not
// text is an array of numbers. The parts of a line that the journal cut at its
// bound have no newline, so they join.
func TestTheBytesOfAnEntry(t *testing.T) {
	for _, c := range []struct {
		name, line, want string
	}{
		{"a string", `{"MESSAGE":"one","__CURSOR":"c1"}`, "one\n"},
		{"an empty string", `{"MESSAGE":"","__CURSOR":"c1"}`, "\n"},
		{"an array of numbers", `{"MESSAGE":[97,255,0,98],"__CURSOR":"c1"}`, "a\xff\x00b\n"},
		{"a part of a long line", `{"MESSAGE":"abc","_LINE_BREAK":"line-max","__CURSOR":"c1"}`, "abc"},
		{"the end of a line", `{"MESSAGE":"abc","_LINE_BREAK":"eof","__CURSOR":"c1"}`, "abc\n"},
		{"other members", `{"PRIORITY":"6","MESSAGE":"x","_SYSTEMD_USER_UNIT":"u.service","__CURSOR":"c1"}`, "x\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, err := parseEntry([]byte(c.line))
			if err != nil || string(e.bytes()) != c.want || e.cursor != "c1" {
				t.Fatalf("got %q, cursor %q, %v; want %q and c1", e.bytes(), e.cursor, err, c.want)
			}
		})
	}
	// Two parts of line-max and the end of the line give the line.
	data, _, err := tail(strings.NewReader(
		`{"MESSAGE":"ef","__CURSOR":"c3"}`+"\n"+
			`{"MESSAGE":"cd","_LINE_BREAK":"line-max","__CURSOR":"c2"}`+"\n"+
			`{"MESSAGE":"ab","_LINE_BREAK":"line-max","__CURSOR":"c1"}`+"\n"), 100, 0)
	if err != nil || string(data) != "abcdef\n" {
		t.Fatalf("the parts of a long line give %q and %v, want %q", data, err, "abcdef\n")
	}
}

// Any other form of MESSAGE is an error of the read, and no entry.
func TestAnEntryWithAnotherFormOfMessageIsAnError(t *testing.T) {
	for _, line := range []string{
		`{"MESSAGE":null,"__CURSOR":"c1"}`,
		`{"__CURSOR":"c1"}`,
		`{"MESSAGE":5,"__CURSOR":"c1"}`,
		`{"MESSAGE":["a","b"],"__CURSOR":"c1"}`,
		`{"MESSAGE":[256],"__CURSOR":"c1"}`,
		`{"MESSAGE":[-1],"__CURSOR":"c1"}`,
		`{"MESSAGE":"a"}`,
		`not json`,
	} {
		if _, _, err := tail(strings.NewReader(line+"\n"), 100, 0); err == nil {
			t.Errorf("%s: no error", line)
		}
	}
}

// The tail takes entries from the newest, stops before the entry that would
// pass the limit, and gives the bytes in the journal's order and the cursor of
// the newest entry.
func TestTheTailStopsBeforeTheEntryThatPassesTheLimit(t *testing.T) {
	// Newest first, as --reverse prints: "ccc\n", "bb\n", "a\n".
	in := `{"MESSAGE":"ccc","__CURSOR":"c3"}` + "\n" + `{"MESSAGE":"bb","__CURSOR":"c2"}` + "\n" + `{"MESSAGE":"a","__CURSOR":"c1"}` + "\n"
	for _, c := range []struct {
		limit int64
		want  string
	}{
		{100, "a\nbb\nccc\n"},
		{9, "a\nbb\nccc\n"},
		{8, "bb\nccc\n"},
		{7, "bb\nccc\n"},
		{6, "ccc\n"},
		{4, "ccc\n"},
		{3, ""},
		{0, ""},
	} {
		data, cursor, err := tail(strings.NewReader(in), c.limit, 0)
		if err != nil || string(data) != c.want || cursor != "c3" {
			t.Errorf("limit %d: %q, cursor %q, %v; want %q and c3", c.limit, data, cursor, err, c.want)
		}
	}
	if data, cursor, err := tail(strings.NewReader(""), 10, 0); err != nil || len(data) != 0 || cursor != "" {
		t.Errorf("no entry: %q, %q, %v", data, cursor, err)
	}
}

// A tail may begin inside a long line: the entry that it stops before is a
// part of one.
func TestTheTailMayBeginInsideALongLine(t *testing.T) {
	in := `{"MESSAGE":"ef","__CURSOR":"c3"}` + "\n" + `{"MESSAGE":"cd","_LINE_BREAK":"line-max","__CURSOR":"c2"}` + "\n" + `{"MESSAGE":"ab","_LINE_BREAK":"line-max","__CURSOR":"c1"}` + "\n"
	data, _, err := tail(strings.NewReader(in), 5, 0)
	if err != nil || string(data) != "cdef\n" {
		t.Fatalf("got %q and %v, want %q", data, err, "cdef\n")
	}
}

// The reader of entries gives each entry as it comes, and io.EOF at the end.
func TestTheEntryReaderGivesEachEntryAndThenEOF(t *testing.T) {
	er := newEntryReader(strings.NewReader(`{"MESSAGE":"a","__CURSOR":"c1"}` + "\n\n" + `{"MESSAGE":"b","__CURSOR":"c2"}`))
	for _, want := range []string{"a\n", "b\n"} {
		e, err := er.next()
		if err != nil || string(e.bytes()) != want {
			t.Fatalf("got %q and %v, want %q", e.bytes(), err, want)
		}
	}
	if _, err := er.next(); err != io.EOF {
		t.Fatalf("after the last entry: %v, want EOF", err)
	}
}

// A count of lines bounds the tail to that many lines, and the parts of a
// long line come whole. The limit of bytes still binds.
func TestTheTailStopsAfterTheCountOfLines(t *testing.T) {
	// Newest first: "ef\n" in two parts of "abcd" and "ef", then "bb\n", then "a\n".
	in := `{"MESSAGE":"ef","__CURSOR":"c5"}` + "\n" +
		`{"MESSAGE":"cd","_LINE_BREAK":"line-max","__CURSOR":"c4"}` + "\n" +
		`{"MESSAGE":"ab","_LINE_BREAK":"line-max","__CURSOR":"c3"}` + "\n" +
		`{"MESSAGE":"bb","__CURSOR":"c2"}` + "\n" +
		`{"MESSAGE":"a","__CURSOR":"c1"}` + "\n"
	for _, c := range []struct {
		name         string
		limit, lines int64
		want         string
	}{
		{"no count", 100, 0, "a\nbb\nabcdef\n"},
		{"one line, a long one, whole", 100, 1, "abcdef\n"},
		{"two lines", 100, 2, "bb\nabcdef\n"},
		{"more lines than the log has", 100, 9, "a\nbb\nabcdef\n"},
		{"the limit binds under a high count", 6, 9, "cdef\n"},
	} {
		data, cursor, err := tail(strings.NewReader(in), c.limit, c.lines)
		if err != nil || string(data) != c.want || cursor != "c5" {
			t.Errorf("%s: %q, cursor %q, %v; want %q and c5", c.name, data, cursor, err, c.want)
		}
	}
	short := `{"MESSAGE":"ccc","__CURSOR":"c3"}` + "\n" + `{"MESSAGE":"bb","__CURSOR":"c2"}` + "\n" + `{"MESSAGE":"a","__CURSOR":"c1"}` + "\n"
	for _, c := range []struct {
		lines int64
		want  string
	}{{1, "ccc\n"}, {2, "bb\nccc\n"}} {
		if data, _, err := tail(strings.NewReader(short), 100, c.lines); err != nil || string(data) != c.want {
			t.Errorf("lines %d: %q, %v; want %q", c.lines, data, err, c.want)
		}
	}
}

// tail is tailOf of the entries of r.
func tail(r io.Reader, limit, lines int64) (data []byte, cursor string, err error) {
	return tailOf(newEntryReader(r), limit, lines)
}
