package cli

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"tangled.org/olix0r.net/sealab/internal/secrets"
)

// The states of a difference.
const (
	statusMissing  = "missing"    // the text states it, and the realm lacks it
	statusDiffers  = "differs"    // both have it, each its own way
	statusUnstated = "not stated" // the realm has it, and the text does not state it
)

// difference is one difference of a text and a realm.
type difference struct {
	Kind string `json:"kind"`
	// Name is the name of a volume or of an inward name of the caller's realm,
	// or the key of a member of a stated realm or of a daemon.
	Name   string `json:"name,omitempty"`
	Realm  string `json:"realm,omitempty"`
	Daemon string `json:"daemon,omitempty"`
	Status string `json:"status"`
	// Text and Live are what the text and the realm say. A value of a variable
	// is in neither.
	Text any `json:"text,omitempty"`
	Live any `json:"live,omitempty"`
}

// thing names what d is about: its kind, its place and its name.
func (d difference) thing() string {
	place := d.Realm
	if d.Daemon != "" {
		place += "/" + d.Daemon
	}
	out := d.Kind
	for _, part := range []string{place, d.Name} {
		if part == "" {
			continue
		}
		if strings.ContainsFunc(part, func(r rune) bool { return r == ' ' || !unicode.IsPrint(r) }) {
			part = strconv.Quote(part)
		}
		out += " " + part
	}
	return out
}

// line is d as one line.
func (d difference) line() string {
	out := d.thing() + ": " + d.Status
	if d.Text != nil || d.Live != nil {
		out += ": text " + said(d.Text) + ", realm " + said(d.Live)
	}
	return out
}

// said writes a value as JSON writes it, and "-" for none.
func said(v any) string {
	if v == nil {
		return "-"
	}
	var b strings.Builder
	if err := encodeJSON(&b, v, ""); err != nil {
		return "-"
	}
	s := strings.TrimSuffix(b.String(), "\n")
	if strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(s)
	}
	return s
}

// compare returns a difference for each name that text and live do not agree
// on, in the order of the names, each with the name in Name. A nil value says
// nothing: a name alone, or in live a word that Show gave no source word for.
func compare(kind string, text, live map[string]any) []difference {
	var out []difference
	for _, name := range union(text, live) {
		t, inText := text[name]
		l, inLive := live[name]
		d := difference{Kind: kind, Name: name, Text: t, Live: l}
		switch {
		case !inLive:
			d.Status = statusMissing
		case !inText:
			d.Status = statusUnstated
		case !reflect.DeepEqual(t, l):
			d.Status = statusDiffers
		default:
			continue
		}
		out = append(out, d)
	}
	return out
}

// differences returns the differences of a text and the live inside, in the
// order of the text: the volumes, the inward names and the realms, and in a
// realm its members and then its daemons, each group by name.
func differences(text, live *realmText) []difference {
	out := compare("volume", names(text.Volumes), names(live.Volumes))
	out = append(out, compare("inward", byName(text.Bind), byName(live.Bind))...)
	for _, name := range union(text.Realms, live.Realms) {
		t, inText := text.Realms[name]
		l, inLive := live.Realms[name]
		if !inText || !inLive {
			for _, d := range compare("realm", present(name, inText), present(name, inLive)) {
				d.Name, d.Realm = "", name
				out = append(out, d)
			}
			continue
		}
		for _, d := range realmDifferences(t, l) {
			d.Realm = name
			out = append(out, d)
		}
	}
	return out
}

func realmDifferences(t, l statedRealm) []difference {
	var out []difference
	out = append(out, compare("bind", byName(t.Bind), byName(l.Bind))...)
	out = append(out, compare("image", byName(t.Images), byName(l.Images))...)
	out = append(out, compare("network", byName(t.Networks), byName(l.Networks))...)
	out = append(out, compare("device", byName(t.Devices), byName(l.Devices))...)
	out = append(out, compare("tether", byName(t.Tethers), byName(l.Tethers))...)
	out = append(out, compare("mount", mounts(t.Volumes), mounts(l.Volumes))...)
	out = append(out, variables(t.Env, l.Env)...)
	out = append(out, compare("workdir", one(t.Workdir), one(l.Workdir))...)
	out = append(out, compare("memory_max", one(t.MemoryMax), one(l.MemoryMax))...)
	out = append(out, compare("processes_max", one(t.ProcessesMax), one(l.ProcessesMax))...)
	out = append(out, compare("cpu_max", one(t.CPUMax), one(l.CPUMax))...)
	out = append(out, compare("live_max", one(t.LiveMax), one(l.LiveMax))...)
	out = append(out, compare("sandbox", one(t.Sandbox), one(l.Sandbox))...)
	for _, name := range union(t.Daemons, l.Daemons) {
		td, inText := t.Daemons[name]
		ld, inLive := l.Daemons[name]
		var in []difference
		if inText && inLive {
			in = daemonDifferences(td, ld)
		} else {
			in = compare("daemon", present(name, inText), present(name, inLive))
			in[0].Name = ""
		}
		for _, d := range in {
			d.Daemon = name
			out = append(out, d)
		}
	}
	return out
}

func daemonDifferences(t, l daemonMembers) []difference {
	// A schedule is compared as the Linker writes it.
	schedule := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	// The image of a daemon with no word is "": see liveInside.
	image := func(word string) map[string]any { return byName(map[string]string{"": word}) }
	var out []difference
	out = append(out, compare("image", image(t.Image), image(l.Image))...)
	out = append(out, compare("args", list(t.Args), list(l.Args))...)
	out = append(out, compare("network", one(t.Network), one(l.Network))...)
	out = append(out, compare("devices", set(t.Devices), set(l.Devices))...)
	out = append(out, variables(t.Env, l.Env)...)
	out = append(out, compare("workdir", one(t.Workdir), one(l.Workdir))...)
	out = append(out, compare("serve", set(t.Serve), set(l.Serve))...)
	out = append(out, compare("local", one(t.Local), one(l.Local))...)
	out = append(out, compare("secrets", set(fullRefs(t.Secrets)), set(fullRefs(l.Secrets)))...)
	return append(out, compare("cron", one(schedule(t.Cron)), one(schedule(l.Cron)))...)
}

// fullRefs writes each --secret option as NAME=SOURCE, as the Linker records
// it. One that is no option stays as the text wrote it, for NewDaemon to
// refuse.
func fullRefs(refs []string) []string {
	var out []string
	for _, s := range refs {
		if ref, err := secrets.ParseRef(s); err == nil {
			s = ref.String()
		}
		out = append(out, s)
	}
	return out
}

func union[V any](a, b map[string]V) []string {
	names := append(sortedNames(a), sortedNames(b)...)
	slices.Sort(names)
	return slices.Compact(names)
}

// The forms of a member as compare reads it. A member that is not set has no
// entry, and a member that is no map has its one value under the name "".

func present(name string, ok bool) map[string]any {
	if !ok {
		return nil
	}
	return map[string]any{name: nil}
}

func names(list []string) map[string]any {
	out := map[string]any{}
	for _, name := range list {
		out[name] = nil
	}
	return out
}

func byName(m map[string]string) map[string]any {
	out := map[string]any{}
	for name, v := range m {
		out[name] = nil
		if v != "" {
			out[name] = v
		}
	}
	return out
}

func mounts(volumes []string) map[string]any {
	out := map[string]any{}
	for _, v := range volumes {
		name, full, _ := mount(v)
		out[name] = full
	}
	return out
}

// variables compares two environments by name. No difference holds a value.
func variables(text, live map[string]string) []difference {
	found := compare("env", byName(text), byName(live))
	for i := range found {
		found[i].Text, found[i].Live = nil, nil
	}
	return found
}

func one[V comparable](v V) map[string]any {
	var zero V
	if v == zero {
		return nil
	}
	return map[string]any{"": v}
}

func list(v []string) map[string]any {
	if len(v) == 0 {
		return nil
	}
	return map[string]any{"": v}
}

func set(v []string) map[string]any { return list(slices.Sorted(slices.Values(v))) }
