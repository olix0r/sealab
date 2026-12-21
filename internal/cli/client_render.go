package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

var spaces = regexp.MustCompile(`\s+`)

// oneLine collapses the white space of prose.
func oneLine(s string) string {
	return strings.TrimSpace(spaces.ReplaceAllString(s, " "))
}

// wrap breaks each line of prose at spaces so that no line is longer than
// width columns. It never breaks a word, so a word longer than width stands on
// a line of its own. A line that starts with spaces keeps them on each line
// that it breaks into. A blank line stays. Runs of spaces within a line become
// one space.
func wrap(s string, width int) string {
	lines := strings.Split(s, "\n")
	var out []string
	for _, line := range lines {
		words := strings.Fields(line)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		lead := line[:len(line)-len(strings.TrimLeft(line, " "))]
		cur := lead + words[0]
		for _, w := range words[1:] {
			if utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(w) > width {
				out = append(out, cur)
				cur = lead + w
				continue
			}
			cur += " " + w
		}
		out = append(out, cur)
	}
	return strings.Join(out, "\n")
}

// firstSentence returns the text up to its first full stop that a space
// follows, with the full stop. A text without one is its own first sentence.
func firstSentence(s string) string {
	s = oneLine(s)
	if i := strings.Index(s, ". "); i >= 0 {
		return s[:i+1]
	}
	return s
}

// renderService prints a service: its name, its protocol, what it does, and
// an index of its endpoints, each with the first sentence of its description.
// The last line names the command that describes one endpoint.
// claimed marks a name whose description a task gives, in each command that
// shows one.
const claimed = "claimed"

func renderService(w io.Writer, d *description, realm string, width int) error {
	var b strings.Builder
	b.WriteString(d.Service + "\n")
	if d.Server {
		b.WriteString(claimed + " by a task\n")
	}
	if d.Protocol != "" {
		b.WriteString("protocol " + d.Protocol + "\n")
	}
	if p := strings.TrimSpace(d.Description); p != "" {
		fmt.Fprintf(&b, "\n%s\n", wrap(p, width))
	}
	b.WriteString("\n")
	named := 0
	for _, ep := range d.Endpoints {
		named = max(named, utf8.RuneCountInString(ep.Name))
	}
	col := 2 + named + 2
	for _, ep := range d.Endpoints {
		b.WriteString("  " + ep.Name)
		if s := firstSentence(ep.Description); s != "" {
			b.WriteString(strings.Repeat(" ", named-utf8.RuneCountInString(ep.Name)+2))
			b.WriteString(strings.ReplaceAll(wrap(s, width-col), "\n", "\n"+strings.Repeat(" ", col)))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "\nFor one endpoint: sealab service describe %s%s/ENDPOINT\n", realmFlag(realm), d.Service)
	_, err := io.WriteString(w, b.String())
	return err
}

// renderEndpoint prints one endpoint: what it does, each member of its input
// and output with its type and the first sentence of its description, its
// examples, each as the command line that sends it, and the command that
// prints the schemas whole. An output that the entries cannot show prints as
// JSON. With `--realm`, the final describe command keeps the selected realm.
// An example call includes the realm only when the service accepts it.
func renderEndpoint(w io.Writer, svc string, ep *endpoint, realm string, width int) error {
	asked := realm
	if allows[svc] != "" {
		realm = ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "== %s/%s\n\n%s\n", svc, ep.Name, wrap(strings.TrimSpace(ep.Description), width))
	if !ep.hasSchemas() {
		fmt.Fprintf(&b, "\n%s\n", wrap("This endpoint has no schemas. It carries another format, which its description names. Call it with tooling that speaks that format, or send a body as it is and copy the answer as it arrives:", width))
		fmt.Fprintf(&b, "  $ sealab service call %s%s/%s @FILE\n", realmFlag(realm), svc, ep.Name)
		_, err := io.WriteString(w, b.String())
		return err
	}
	in := ep.InputSchema
	if in == nil {
		in = &schema{}
	}
	b.WriteString("\nInput:\n")
	if !writeMembers(&b, in, width) {
		fmt.Fprintf(&b, "%s\n", indent(prettyRaw(in.raw)))
	}
	b.WriteString("\nOutput:\n")
	var out schema
	if json.Unmarshal(ep.OutputSchema, &out) != nil || len(out.Properties) == 0 && (out.Items != nil || out.Type != nil && out.kind() != "object") || !writeMembers(&b, &out, width) {
		fmt.Fprintf(&b, "%s\n", indent(prettyRaw(ep.OutputSchema)))
	}
	for i, ex := range ep.Examples {
		fmt.Fprintf(&b, "\nExample %d:\n", i+1)
		fmt.Fprintf(&b, "  $ %s\n", callLine(svc, ep, ex, realm))
		fmt.Fprintf(&b, "%s\n", indent(prettyRaw(json.RawMessage(ex.Output))))
	}
	fmt.Fprintf(&b, "\nFor the schemas whole: sealab service describe --json %s%s/%s\n", realmFlag(asked), svc, ep.Name)
	_, err := io.WriteString(w, b.String())
	return err
}

// writeMembers prints one entry for each member of s at each depth, in the
// layout of the index of renderService. A member's own entry comes first, then
// the entries of its properties as NAME.CHILD, then those of the properties
// of its items as NAME[].CHILD. It prints nothing and returns false when a
// member is null, which the entries cannot show.
func writeMembers(b *strings.Builder, s *schema, width int) bool {
	var names []string
	var schemas []*schema
	var required []bool
	ok := true
	var walk func(prefix string, s *schema)
	walk = func(prefix string, s *schema) {
		for _, n := range s.memberNames() {
			m := s.Properties[n]
			if m == nil {
				ok = false
				return
			}
			names = append(names, prefix+n)
			schemas = append(schemas, m)
			required = append(required, s.required(n))
			walk(prefix+n+".", m)
			if m.Items != nil {
				walk(prefix+n+"[].", m.Items)
			}
		}
	}
	walk("", s)
	if !ok {
		return false
	}
	if len(names) == 0 {
		b.WriteString("  none\n")
		return true
	}
	named := 0
	for _, n := range names {
		named = max(named, utf8.RuneCountInString(n))
	}
	col := 2 + named + 2
	pad := "\n" + strings.Repeat(" ", col)
	for i, n := range names {
		kind := schemas[i].typeName()
		if required[i] {
			kind += ", required"
		}
		b.WriteString("  " + n + strings.Repeat(" ", named-utf8.RuneCountInString(n)+2))
		b.WriteString(strings.ReplaceAll(wrap(kind, width-col), "\n", pad))
		if d := firstSentence(schemas[i].Description); d != "" {
			b.WriteString(pad + strings.ReplaceAll(wrap(d, width-col), "\n", pad))
		}
		b.WriteString("\n")
	}
	return true
}

func prettyRaw(v any) string {
	if r, ok := v.(json.RawMessage); ok {
		var v any
		if json.Unmarshal(r, &v) != nil {
			return string(r)
		}
		return prettyJSON(v)
	}
	return prettyJSON(v)
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}

// callLine is the command line that sends an example.
func callLine(service string, ep *endpoint, ex example, realm string) string {
	line := "sealab service call " + realmFlag(realm) + service + "/" + ep.Name
	if pairs, ok := examplePairs(ep.InputSchema, ex.Input); ok {
		for _, p := range pairs {
			line += " " + shellQuote(p)
		}
		return line
	}
	var compact strings.Builder
	var v any
	if json.Unmarshal(ex.Input, &v) == nil {
		b, _ := json.Marshal(v)
		compact.Write(b)
	} else {
		compact.Write(ex.Input)
	}
	return line + " " + shellQuote(compact.String())
}

var safeWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote quotes s for a POSIX shell when it needs quotes.
func shellQuote(s string) string {
	if safeWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// table prints rows under a header, each column as wide as its widest cell,
// with two spaces between columns and no space at the end of a line.
func table(w io.Writer, header []string, rows [][]string) error {
	widths := columnWidths(header, rows)
	var b strings.Builder
	for _, r := range append([][]string{header}, rows...) {
		b.WriteString(tableRow(widths, r))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// columnWidths is the width of each column of a table: that of its widest cell.
func columnWidths(header []string, rows [][]string) []int {
	widths := make([]int, len(header))
	for _, r := range append([][]string{header}, rows...) {
		for i, cell := range r {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	return widths
}

// tableRow is one row of a table as table prints it, with its newline. A cell
// wider than its column pushes the rest of the row.
func tableRow(widths []int, r []string) string {
	var line strings.Builder
	for i, cell := range r {
		if i > 0 {
			line.WriteString("  ")
		}
		line.WriteString(cell)
		if i < len(r)-1 {
			line.WriteString(strings.Repeat(" ", max(0, widths[i]-utf8.RuneCountInString(cell))))
		}
	}
	return strings.TrimRight(line.String(), " ") + "\n"
}

// size writes a number of bytes as the flag --memory takes it: 2G, 512M.
func size(n uint64) string {
	for _, u := range []struct {
		unit  string
		bytes uint64
	}{{"T", 1 << 40}, {"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10}} {
		if n >= u.bytes && n%u.bytes == 0 {
			return fmt.Sprintf("%d%s", n/u.bytes, u.unit)
		}
	}
	return fmt.Sprintf("%d", n)
}

// dash is s, or "-" for an empty cell.
func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// isBrokenPipe reports whether err is a write to a closed pipe.
func isBrokenPipe(err error) bool { return errors.Is(err, syscall.EPIPE) }
