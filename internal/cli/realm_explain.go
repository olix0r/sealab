package cli

import (
	"fmt"
	"io"
	"strings"
)

// explainOut is the answer of sealab.realm/Explain.
type explainOut struct {
	Steps []struct {
		Realm string `json:"realm"`
		From  string `json:"from"`
		To    string `json:"to"`
	} `json:"steps"`
	End    string `json:"end"`
	Realm  string `json:"realm"`
	Daemon string `json:"daemon"`
	Task   string `json:"task"`
	Name   string `json:"name"`
	Rest   string `json:"rest"`
	Reason string `json:"reason"`
}

func realmExplain(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	if len(a.pos) != 1 {
		return usagef("\"sealab realm explain\" takes one PATH")
	}
	in := map[string]string{"path": a.pos[0]}
	if a.realm != "" {
		in["realm"] = a.realm
	}
	var out explainOut
	answer, err := c.call(realmService, "Explain", in, &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error { return printExplain(w, &out) })
}

// printExplain prints a line for each step, then what the path leads to.
func printExplain(w io.Writer, e *explainOut) error {
	var b strings.Builder
	for _, s := range e.Steps {
		// A step with no right side leads above the caller.
		bind := s.From
		if s.To != "" {
			bind += "=" + s.To
		}
		if s.Realm != "" {
			bind += "  (realm " + s.Realm + ")"
		}
		fmt.Fprintf(&b, "step    %s\n", bind)
	}
	fmt.Fprintf(&b, "end     %s\n", e.End)
	for _, m := range [][2]string{{"realm", e.Realm}, {"daemon", e.Daemon}, {"task", e.Task}, {"name", e.Name}, {"rest", e.Rest}, {"reason", e.Reason}} {
		if m[1] != "" {
			fmt.Fprintf(&b, "%-8s%s\n", m[0], m[1])
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}
