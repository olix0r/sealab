package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

// realm apply reads: --print writes the inside of the caller's realm as one
// text (realm_text.go, realm_live.go), and --check compares a text with it
// (realm_diff.go). Neither makes a call that writes.

// differsStatus is the exit status of a --check that finds a difference.
const differsStatus = 3

func realmApply(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	file, check := a.vals["check"]
	switch {
	case len(a.pos) > 0:
		return usagef("\"sealab realm apply\" takes no argument, and %q is one; a text to compare goes after --check", a.pos[0])
	case a.bools["print"] && check:
		return usagef("\"sealab realm apply\" takes --print or --check, not both")
	case !a.bools["print"] && !check:
		return usagef("\"sealab realm apply\" needs --print or --check FILE")
	}
	// A wrong text is refused before the first call.
	var text *realmText
	if check {
		var err error
		if text, err = c.readText(file); err != nil {
			return err
		}
	}
	switch host, err := c.onHost(); {
	case err != nil:
		return err
	case host:
		return usagef("\"sealab realm apply\" acts in the realm of a task: the root has no text")
	}
	live, stopped, unserved, err := c.liveInside()
	if err != nil {
		return err
	}
	if check {
		return c.printDifferences(differences(text, live))
	}
	return c.printText(live, stopped, unserved)
}

// readText reads and parses the text of file, or of standard input for "-".
func (c *client) readText(file string) (*realmText, error) {
	name, src := file, c.stdin
	if file == "-" {
		name = "standard input"
	} else {
		f, err := os.Open(file)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, failf("not_found", "%v", err)
		} else if err != nil {
			return nil, failf("internal", "%v", err)
		}
		defer f.Close()
		src = f
	}
	data, err := io.ReadAll(io.LimitReader(src, maxText+1))
	switch {
	case errors.Is(err, syscall.EISDIR):
		return nil, failf("invalid_argument", "%v", err)
	case err != nil:
		return nil, failf("internal", "%s: %v", name, err)
	case len(data) > maxText:
		return nil, failf("invalid_argument", "%s: the text is larger than %d MiB", name, maxText>>20)
	}
	text, err := parseText(data)
	if err != nil {
		return nil, failf("invalid_argument", "%s: %v", name, err)
	}
	return text, nil
}

// printedRealm is a stated realm as --print writes it: Bind takes the place of
// the member of members, in a short form of New where there is one.
type printedRealm struct {
	Bind any `json:"bind,omitempty"`
	statedRealm
}

// shortBind is bind as a list of names when each name is lent under itself,
// and bind itself when any is not.
func shortBind(bind map[string]string) any {
	if len(bind) == 0 {
		return nil
	}
	for name, source := range bind {
		if name != source {
			return bind
		}
	}
	return sortedNames(bind)
}

// printText prints live as a text, in the short forms of New. What Show gave no
// word for is left out and named on standard error, and the status is then 1.
// A daemon that is stopped, which stopped names, is in the text and is named
// too. A name in unserved is named, and changes no status.
func (c *client) printText(live *realmText, stopped map[string]map[string]bool, unserved []string) error {
	for _, name := range unserved {
		fmt.Fprintf(c.stderr, "sealab: nothing serves the name %s of the realm now; the text leaves it out\n", name)
	}
	left := false
	realms := map[string]printedRealm{}
	for _, realm := range sortedNames(live.Realms) {
		r := live.Realms[realm]
		leave := func(what, why string) {
			left = true
			fmt.Fprintf(c.stderr, "sealab: %s of realm %s is left out: %s/Show gives no word for %s\n", what, realm, realmService, why)
		}
		for _, k := range []struct {
			one   string
			words map[string]string
		}{{"image", r.Images}, {"network", r.Networks}, {"device", r.Devices}} {
			for _, word := range sortedNames(k.words) {
				if k.words[word] == "" {
					leave(k.one+" "+word, "it")
					delete(k.words, word)
				}
			}
		}
		for _, name := range sortedNames(r.Daemons) {
			switch {
			case r.Daemons[name].Image == "":
				leave("daemon "+name, "its image")
				delete(r.Daemons, name)
			case stopped[realm][name]:
				fmt.Fprintf(c.stderr, "sealab: daemon %s of realm %s is stopped; the text holds its definition\n", name, realm)
			}
		}
		// A mount with no mode is rw.
		for i, v := range r.Volumes {
			r.Volumes[i] = strings.TrimSuffix(v, ":rw")
		}
		realms[realm] = printedRealm{shortBind(r.Bind), r}
	}
	text := struct {
		*realmText
		Realms map[string]printedRealm `json:"realms,omitempty"`
	}{live, realms}
	if err := c.write(encodeJSON(c.stdout, text, "  ")); err != nil {
		return err
	}
	if left {
		return &exitError{code: 1}
	}
	return nil
}

// printDifferences prints each difference on a line, or with --json all of
// them as one object.
func (c *client) printDifferences(all []difference) error {
	var err error
	if c.json {
		if all == nil {
			all = []difference{}
		}
		err = encodeJSON(c.stdout, struct {
			Differences []difference `json:"differences"`
		}{all}, "")
	} else {
		var b strings.Builder
		for _, d := range all {
			b.WriteString(d.line() + "\n")
		}
		_, err = io.WriteString(c.stdout, b.String())
	}
	if err := c.write(err); err != nil {
		return err
	}
	if len(all) > 0 {
		return &exitError{code: differsStatus}
	}
	return nil
}

// encodeJSON writes v and a newline, with no escape of <, > and &, which a
// person reads in a text.
func encodeJSON(w io.Writer, v any, indent string) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.SetIndent("", indent)
	return e.Encode(v)
}
