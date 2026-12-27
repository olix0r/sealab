package top

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	control "tangled.org/olix0r.net/sealab/internal/printable"
)

// joiner is U+034F, COMBINING GRAPHEME JOINER: it has no width, and it
// joins the character before it.
const joiner = "͏"

// cell returns a text that the view did not write, for one place on one
// line: a cell of a table, a title or a line of state. Each control
// character, the newline too, each character of Unicode's class Cf, which
// holds those that change the direction and those of no width, and each
// separator of lines becomes "?". A text of more than max cells, or of more
// than 8 bytes for each of them, is cut there, with "…" as its last: one
// cell can hold a character and many marks that join it.
//
// Each "[" is followed by joiner, so tview reads no tag in the text: a tag
// starts with "[" and a letter, a digit, '#', ':', '-' or '"'. tview.Escape
// is not enough: a tag's fourth field, a link, takes every byte but "]",
// "[" too, so the text "[:::https://x[]" is still a link.
func cell(text string, max int) string { return guard(bound(text, max)) }

// guard returns text in which tview reads no tag: see cell.
func guard(text string) string { return strings.ReplaceAll(text, "[", "["+joiner) }

// bound is cell without the guard for tview: the text that a line shows,
// for a reader that is no tview.
func bound(text string, max int) string { return cut(oneLine(text), max) }

// oneLine returns text with "?" in the place of each character that cell
// replaces.
func oneLine(text string) string { return control.Line(text) }

// cut returns text cut to max cells of a terminal and 8 bytes a cell, with
// "…" as its last cell when it is cut.
func cut(text string, max int) string {
	if len(text) <= 8*max && uniseg.StringWidth(text) <= max {
		return text
	}
	var b strings.Builder
	width, state := 0, -1
	for rest := text; rest != ""; {
		var c string
		var w int
		c, rest, w, state = uniseg.FirstGraphemeClusterInString(rest, state)
		if width+w > max-1 || b.Len()+len(c) > 8*max-len("…") {
			break
		}
		b.WriteString(c)
		width += w
	}
	return b.String() + "…"
}

// cutBytes returns text cut to at most max bytes, at the start of a
// character, with a mark that says how many bytes it had.
func cutBytes(text string, max int) string {
	if len(text) <= max {
		return text
	}
	n := max
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "… (cut: " + strconv.Itoa(len(text)) + " bytes)"
}
