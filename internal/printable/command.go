package printable

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var safeWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// Quote quotes s for a POSIX shell when it needs quotes.
func Quote(s string) string {
	if safeWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Word returns the value of a variable or of an argument as a shell reads it,
// and quoted as Go quotes it when it holds a character that a terminal would
// act on: a task may give the value of a realm below it, and its maker reads
// it.
func Word(v string) string {
	if strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return strconv.Quote(v)
	}
	return Quote(v)
}

// maxArg is the most bytes of one argument of a command line.
const maxArg = 200

// CommandLine returns the arguments as task show prints them: each through
// Word, joined by one space, an argument of more than maxArg bytes cut at a
// rune start. cut is the number of bytes left out.
func CommandLine(args []string) (line string, cut int) {
	words := make([]string, len(args))
	for i, a := range args {
		if len(a) > maxArg {
			n := maxArg
			for !utf8.RuneStart(a[n]) {
				n--
			}
			cut += len(a) - n
			a = a[:n]
		}
		words[i] = Word(a)
	}
	return strings.Join(words, " "), cut
}
