package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/find"
)

// realm apply FILE brings the inside of the caller's realm to a text
// (realm_write.go), and with --replace it replaces daemons (realm_replace.go).
// --print writes that inside as one text (realm_text.go, realm_live.go), and
// --check compares a text with it (realm_diff.go). Those two make no call that
// writes.

// differsStatus is the exit status of an apply or a --check that leaves or
// finds a difference.
const differsStatus = 3

func realmApply(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	file, check := a.vals["check"]
	print, write := a.bools["print"], len(a.pos) > 0
	replace := a.bools["replace"]
	switch {
	case len(a.pos) > 1:
		return usagef("\"sealab realm apply\" takes one FILE, and %q is a second", a.pos[1])
	case print && check || write && (print || check):
		return usagef("\"sealab realm apply\" takes FILE, --print or --check, one of them")
	case replace && (print || check):
		return usagef("\"sealab realm apply\" takes --replace with FILE alone")
	case !write && !print && !check:
		return usagef("\"sealab realm apply\" needs FILE, --print or --check FILE")
	case write:
		file = a.pos[0]
	}
	// A wrong text is refused before the first call.
	var text *realmText
	if check || write {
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
	if write {
		return c.applyText(file, text, replace)
	}
	live, daemons, unserved, held, err := c.liveInside()
	if err != nil {
		return err
	}
	if check {
		if err := text.settle(live, held); err != nil {
			return failf("invalid_argument", "%s: %v", textName(file), err)
		}
		return c.printDifferences(nil, differences(text, live))
	}
	return c.printText(live, daemons, unserved)
}

// settle writes each name of today in a bind of the text as the Linker reads
// it against live, the live inside, where held are the names of the caller's
// realm: as its path, and as the name where the realm that holds that side
// holds the name as a path of its own. A path of the text stays as it is.
//
// Do not ask what the caller's own path of the service leads to. A left side
// is a path of the realm below, and a right side is what the text gives: the
// Linker reads both, whatever the caller reaches.
//
// A left side that its realm holds in neither form stays the name only with
// that very name as its right side, which the caller then holds: a Linker
// from before the paths binds such a name under itself alone. The Linker
// reads what apply sends, so apply settles the text again after its calls.
func (t *realmText) settle(live *realmText, held []string) error {
	own := func(name string) bool { return slices.Contains(held, name) }
	read := func(place string, bind map[string]string, left, right func(name, to string) bool) (map[string]string, error) {
		if bind == nil {
			return nil, nil
		}
		out := make(map[string]string, len(bind))
		for _, name := range sortedNames(bind) {
			to := bind[name]
			if !isLocal(to) {
				to = readName(to, func(n string) bool { return right(n, to) })
			}
			name = readName(name, func(n string) bool { return left(n, to) })
			if _, twice := out[name]; twice {
				return nil, fmt.Errorf("%s: the path %s is given twice", place, name)
			}
			out[name] = to
		}
		return out, nil
	}
	lends := func(name, _ string) bool { return own(name) }
	var err error
	if t.Bind, err = read("bind", t.Bind, lends, nil); err != nil {
		return err
	}
	for realm, r := range t.Realms {
		has := live.Realms[realm].Bind
		r.Bind, err = read(below(below("realms", realm), "bind"), r.Bind, func(name, to string) bool {
			if _, ok := has[name]; ok {
				return true
			}
			_, path := has[find.Path(name)]
			return !path && to == name
		}, lends)
		if err != nil {
			return err
		}
		t.Realms[realm] = r
	}
	return nil
}

// readName returns the path name as the Linker reads it: a name of today is
// its path, but where holds says that the name is a path of its own.
func readName(name string, holds func(name string) bool) string {
	if path := find.Path(name); path != name && !holds(name) {
		return path
	}
	return name
}

// readText reads and parses the text of file, or of standard input for "-".
func (c *client) readText(file string) (*realmText, error) {
	name, src := textName(file), c.stdin
	if file != "-" {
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
	if text.droppedAttrs {
		fmt.Fprintf(c.stderr, "sealab: %s: the member attrs of a realm is ignored: a realm has no attributes\n", name)
	}
	return text, nil
}

// textName names the text of file in a refusal.
func textName(file string) string {
	if file == "-" {
		return "standard input"
	}
	return file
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
// A daemon that daemons gives as stopped is in the text and is named
// too. A name in unserved is named, and changes no status.
func (c *client) printText(live *realmText, daemons map[string]map[string]daemonOut, unserved []string) error {
	for _, name := range unserved {
		fmt.Fprintf(c.stderr, "sealab: nothing serves the name %s of the realm now; the text leaves it out\n", name)
	}
	left := false
	realms := map[string]printedRealm{}
	for _, realm := range sortedNames(live.Realms) {
		r := live.Realms[realm]
		leave := func(what, why string) {
			left = true
			fmt.Fprintf(c.stderr, "sealab: %s of realm %s is left out: %s/Show gives no word for %s\n", what, realm, c.named(realmService), why)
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
			case daemons[realm][name].State == "stopped":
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

// printDifferences prints each change and then each difference on a line, or
// with --json all of them as one object. A --check has no changes, which is
// nil.
func (c *client) printDifferences(changes, all []difference) error {
	var err error
	if c.json {
		if all == nil {
			all = []difference{}
		}
		out := struct {
			Changes     any          `json:"changes,omitempty"`
			Differences []difference `json:"differences"`
		}{Differences: all}
		if changes != nil {
			out.Changes = changes
		}
		err = encodeJSON(c.stdout, out, "")
	} else {
		var b strings.Builder
		for _, d := range slices.Concat(changes, all) {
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
