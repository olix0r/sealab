package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// What the Runner reads of the journal: the lines that
// "journalctl --output=json --all" prints, one JSON object to a line. The
// Runner keeps three members of each: MESSAGE, which holds the bytes that the
// task's logger wrote, _LINE_BREAK, which says why the entry ended, and
// __CURSOR, which names the entry's place in the journal.
//
// The log is lines. The journal gives each line without its newline, so the
// bytes of an entry are its MESSAGE and a newline. A line above the journal's
// bound comes in parts, each marked with the _LINE_BREAK line-max: the parts
// join into the line, so a part has no newline of its own.

// maxJournalLine bounds one line of journalctl's output. A part of a long line
// is at most 48 KiB, and a JSON array of bytes takes at most 4 bytes for each.
const maxJournalLine = 1 << 20

// lineMax is the value of _LINE_BREAK of an entry that is a part of a longer line.
const lineMax = "line-max"

// journalEntry is one entry of the journal, as the Runner uses it.
type journalEntry struct {
	// message is the entry's MESSAGE: the bytes of a line, or a part of one.
	message []byte
	// part says that the entry ends at lineMax and not at the end of a line.
	part   bool
	cursor string
}

// bytes returns the entry's share of the log.
func (e journalEntry) bytes() []byte {
	if e.part {
		return e.message
	}
	return append(append(make([]byte, 0, len(e.message)+1), e.message...), '\n')
}

// parseEntry reads one line of journalctl's JSON output. MESSAGE is a string,
// or an array of numbers from 0 to 255 for bytes that are not text. Any other
// form, such as null for a field that was too long or an array of strings for a
// field that the entry holds twice, is an error: the Runner would otherwise
// give bytes that the task did not print.
func parseEntry(line []byte) (journalEntry, error) {
	var raw struct {
		Message   json.RawMessage `json:"MESSAGE"`
		LineBreak json.RawMessage `json:"_LINE_BREAK"`
		Cursor    string          `json:"__CURSOR"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return journalEntry{}, fmt.Errorf("a line of the journal is not a JSON object: %w", err)
	}
	if raw.Cursor == "" {
		return journalEntry{}, errors.New("an entry of the journal has no __CURSOR")
	}
	e := journalEntry{cursor: raw.Cursor}
	switch {
	case bytes.HasPrefix(raw.Message, []byte(`"`)):
		var text string
		if err := json.Unmarshal(raw.Message, &text); err != nil {
			return journalEntry{}, fmt.Errorf("the MESSAGE of an entry of the journal is not a string: %w", err)
		}
		e.message = []byte(text)
	case bytes.HasPrefix(raw.Message, []byte(`[`)):
		var numbers []int
		if err := json.Unmarshal(raw.Message, &numbers); err != nil {
			return journalEntry{}, fmt.Errorf("the MESSAGE of an entry of the journal is %.40s, and it is a string or an array of bytes", raw.Message)
		}
		e.message = make([]byte, len(numbers))
		for i, n := range numbers {
			if n < 0 || n > 255 {
				return journalEntry{}, fmt.Errorf("the MESSAGE of an entry of the journal holds %d, and a byte is 0 to 255", n)
			}
			e.message[i] = byte(n)
		}
	default:
		return journalEntry{}, fmt.Errorf("the MESSAGE of an entry of the journal is %.40q, and it is a string or an array of bytes", raw.Message)
	}
	var lb string
	e.part = json.Unmarshal(raw.LineBreak, &lb) == nil && lb == lineMax
	return e, nil
}

// entryReader reads the entries that journalctl prints.
type entryReader struct {
	br *bufio.Reader
	// drop, when it is set, is a line that next passes over.
	drop string
}

func newEntryReader(r io.Reader) *entryReader {
	return &entryReader{br: bufio.NewReaderSize(r, 64<<10)}
}

// next returns the next entry, and io.EOF after the last.
func (e *entryReader) next() (journalEntry, error) {
	for {
		var line []byte
		for {
			part, err := e.br.ReadSlice('\n')
			line = append(line, part...)
			if len(line) > maxJournalLine {
				return journalEntry{}, fmt.Errorf("a line of the journal is longer than %d bytes", maxJournalLine)
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if err != nil && !(errors.Is(err, io.EOF) && len(bytes.TrimSpace(line)) > 0) {
				return journalEntry{}, err
			}
			break
		}
		if line = bytes.TrimSpace(line); len(line) > 0 {
			entry, err := parseEntry(line)
			if err == nil && e.drop != "" && !entry.part && string(entry.message) == e.drop {
				continue
			}
			return entry, err
		}
	}
}

// tail reads the entries of r, which are the newest first as
// "journalctl --reverse" prints them, and takes them until the next one would
// take the total of bytes past limit. It returns the bytes of the entries that
// it took in the order of the journal, oldest first, and the cursor of the
// newest entry that r gave, taken or not: an entry that is too large for the
// limit is still the end of the log, and a follow that starts after the tail
// starts after it. The cursor is empty when r gave no entry. The tail may begin
// inside a long line, as the entry that it stops before may be a part of one.
//
// When lines is above 0, tail also stops before a non-part entry once it has
// taken that many non-part entries, each the end of a line. A part that
// follows in this order is the beginning of a line that tail took, so it
// comes whole. A lines of 0 sets no bound on lines.
func tail(r io.Reader, limit, lines int64) (data []byte, cursor string, err error) {
	return tailOf(newEntryReader(r), limit, lines)
}

// tailOf is tail of the entries that er gives.
func tailOf(er *entryReader, limit, lines int64) (data []byte, cursor string, err error) {
	var parts [][]byte
	total, taken := int64(0), int64(0)
	for {
		e, err := er.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", err
		}
		if cursor == "" {
			cursor = e.cursor
		}
		if !e.part && lines > 0 && taken == lines {
			break
		}
		b := e.bytes()
		if total+int64(len(b)) > limit {
			break
		}
		total += int64(len(b))
		if !e.part {
			taken++
		}
		parts = append(parts, b)
	}
	data = make([]byte, 0, total)
	for i := len(parts) - 1; i >= 0; i-- {
		data = append(data, parts[i]...)
	}
	return data, cursor, nil
}
