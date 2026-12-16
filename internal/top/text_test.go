package top

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
)

// A span's name that holds a tag of tview reaches the screen as text, in
// the style of the line: no link, no colour and no hidden text. tview.Escape
// does not cover a tag's fourth field, the link.
func TestATagInATextOfASenderIsText(t *testing.T) {
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "stream of TOTAL")
	names := []string{"[:::https://e.x/a?b=c]click", "[yellow:blue:l:x/y]q", "[red:red::/]text"}
	var spans []string
	for _, n := range names {
		spans = append(spans, span(n, 1, ""))
	}
	h.feed <- exportLine("/rrrr0003/tttt0004", spans...)
	for _, n := range names {
		texts, styles := styledRow(t, sim, n)
		at, from := cellOf(texts, "12:00:00.000"), cellOf(texts, n)
		if at < 0 || from < 0 {
			t.Fatalf("the row of %q: %q", n, strings.Join(texts, ""))
		}
		for i := from; i < from+len(n); i++ {
			if styles[i] != styles[at] {
				t.Errorf("the name %q has the cell %q in a style of its own", n, texts[i])
			}
		}
	}
}

// A text of a sender that would move the cursor, start a line, change the
// direction or hide in no width shows "?" in its place on one line; the
// status line shows the text after a newline; and a value of the detail
// that holds a newline does not start a line of the detail of its own.
func TestATextOfASenderStaysOnItsLine(t *testing.T) {
	h := teamHost()
	h.usageError = "the store\nis gone"
	status, _ := screen(t, serveHost(t, h))
	wait(t, status, "no usage:", "the store?is gone")
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	attrs := `"attributes":[{"key":"input","value":{"stringValue":"one\nstatus     2\nthree"}}]`
	h.feed <- exportLine("/rrrr0003/tttt0004", span(`a\nb‮c​d⁦e`, 1, attrs))
	wait(t, sim, "a?b?c?d?e")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "input = one")
	for _, l := range text(sim) {
		_, right, _ := strings.Cut(l, "│")
		if strings.HasPrefix(strings.TrimSpace(right), "status") || strings.HasPrefix(strings.TrimSpace(right), "three") {
			t.Errorf("a value of the detail starts a line: %q", l)
		}
	}
	wait(t, sim, "| status     2")
	wait(t, sim, "| three")
}
