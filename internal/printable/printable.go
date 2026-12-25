// Package printable takes from a text of another program what would command a
// terminal: the control characters, the format characters, and the separators
// of lines.
package printable

import (
	"strings"
	"unicode"
)

// Line returns text with "?" in the place of each such character, a newline
// and a tab among them.
func Line(text string) string { return strings.Map(mark, text) }

// Text is Line, but keeps each newline and tab: for a text of more lines that
// the program laid out itself.
func Text(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		return mark(r)
	}, text)
}

func mark(r rune) rune {
	if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.In(r, unicode.Zl, unicode.Zp) {
		return '?'
	}
	return r
}
