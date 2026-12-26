package top

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	control "tangled.org/olix0r.net/sealab/internal/printable"
)

const holdCommand = "command"

// maxArgBytes is the most bytes of the arguments that an open command shows.
// An empty argument counts as one byte, so the count of its lines has a bound.
const maxArgBytes = 64 << 10

// commandSection is the section of the arguments of a task's start: folded,
// one line as task show prints them, and open, each argument on lines of its
// own.
func commandSection(args []string) holdSection {
	s := holdSection{word: holdCommand, total: strconv.Itoa(len(args))}
	line, more := control.CommandLine(args)
	if len(args) == 0 {
		line = "the image's own"
	}
	if more > 0 {
		line += "…"
	}
	s.folded = func(head string, width int) string {
		// A cell is free at the right, as after a line of the open section.
		return head + "  " + cut(line, max(width-uniseg.StringWidth(head)-3, 1))
	}
	texts, left := argTexts(args)
	s.wrap = func(width int) []holdRow { return argRows(len(args), texts, left, width) }
	return s
}

// argTexts returns the lines of each argument that shows, at most maxArgBytes
// bytes of them, and how many bytes are left out. A tab is a space, and each
// other control character but the line end is "?".
func argTexts(args []string) (texts [][]string, left int) {
	room := maxArgBytes
	for _, a := range args {
		if room <= 0 {
			left += len(a)
			continue
		}
		if len(a) > room {
			n := room
			for n > 0 && !utf8.RuneStart(a[n]) {
				n--
			}
			left += len(a) - n
			a, room = a[:n], 0
		}
		room -= max(len(a), 1)
		lines := strings.Split(strings.ReplaceAll(a, "\t", " "), "\n")
		for i, l := range lines {
			lines[i] = cutJoined(oneLine(l))
		}
		texts = append(texts, lines)
	}
	return texts, left
}

// argRows are the lines of an open command in a part of width cells. Each
// argument starts a line with its number, and a line end inside it starts a
// line with "| ". A line that the view wrapped has no mark, so no text of an
// argument reads as another argument or as a line end.
func argRows(n int, texts [][]string, left, width int) []holdRow {
	digits := len(strconv.Itoa(n))
	indent := strings.Repeat(" ", digits+2)
	var rows []holdRow
	add := func(line string) { rows = append(rows, holdRow{name: line, cells: []string{line}}) }
	for i, lines := range texts {
		for j, l := range lines {
			head, rest := fmt.Sprintf("%*d  ", digits, i+1), indent
			if j > 0 {
				head, rest = indent+"| ", indent+"  "
			}
			// The part indents each line by 2 cells, and a cell is free at
			// the right.
			room := func(lead string) int { return max(width-3-len(lead), 1) }
			piece, l := wrapLine(l, room(head))
			add(strings.TrimRight(head+piece, " "))
			for l != "" {
				lead := rest
				// A wrapped line that starts with "|" would read as a line
				// end.
				if strings.HasPrefix(l, "|") {
					lead = indent + "  "
				}
				piece, l = wrapLine(l, room(lead))
				add(lead + piece)
			}
		}
	}
	if left > 0 {
		add(fmt.Sprintf("… %d bytes left out", left))
	}
	return rows
}

// wrapLine returns the first line of text in width cells, at most 8 bytes a
// cell, and the rest. It breaks at the last space that has a word before it,
// and else within the word. It takes at least one character.
func wrapLine(text string, width int) (first, rest string) {
	end, cells, space, state := 0, 0, 0, -1
	for rest := text; rest != ""; {
		var c string
		var w int
		c, rest, w, state = uniseg.FirstGraphemeClusterInString(rest, state)
		if c == " " && strings.TrimLeft(text[:end], " ") != "" {
			space = end
		}
		if end > 0 && (cells+w > width || end+len(c) > 8*width) {
			if space > 0 {
				end = space
			}
			return strings.TrimRight(text[:end], " "), strings.TrimLeft(text[end:], " ")
		}
		end, cells = end+len(c), cells+w
	}
	return text, ""
}
