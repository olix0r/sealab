package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"sealab/internal/host"
	"sealab/internal/linker"
	"sealab/internal/runner"
)

// The text of a realm's inside: docs/reference/realms.md, "A realm's inside as
// a text". Its members are those of New and of NewDaemon.

// maxText bounds a text that a command reads.
const maxText = 1 << 20

// realmText is the inside of one realm.
type realmText struct {
	Protocol string `json:"protocol"`
	// Volumes are the names of the volumes that the realm owns.
	Volumes []string `json:"volumes,omitempty"`
	// Bind are the realm's inward names, each with its path.
	Bind   map[string]string      `json:"bind,omitempty"`
	Realms map[string]statedRealm `json:"realms,omitempty"`
}

// statedRealm is a realm directly below the realm of a text.
type statedRealm struct {
	members
	Daemons map[string]daemonMembers `json:"daemons,omitempty"`
}

// parseText reads a text, and refuses a wrong one with the place in it.
func parseText(data []byte) (*realmText, error) {
	if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("apply reads JSON alone, and a text in JSON starts with \"{\"")
	}
	var raw json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		var se *json.SyntaxError
		if !errors.As(err, &se) {
			return nil, err
		}
		before := data[:max(se.Offset-1, 0)]
		return nil, fmt.Errorf("line %d, column %d: %v", bytes.Count(before, []byte("\n"))+1, len(before)-bytes.LastIndexByte(before, '\n'), se)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := readValue(dec, "")
	if err != nil {
		return nil, err
	}
	top := v.(map[string]any) // The text starts with "{".
	switch p := top["protocol"].(type) {
	case nil:
		if _, ok := top["protocol"]; !ok {
			return nil, fmt.Errorf("the text: the member \"protocol\" is missing; it is %q", linker.RealmProtocol)
		}
	case string:
		if p != linker.RealmProtocol {
			return nil, fmt.Errorf("protocol: %q is no protocol that apply knows; it knows %q", p, linker.RealmProtocol)
		}
	}
	if err := bindObjects(top); err != nil {
		return nil, err
	}
	if err := fit("", top, reflect.TypeFor[realmText]()); err != nil {
		return nil, err
	}
	b, err := json.Marshal(top)
	if err != nil {
		return nil, err
	}
	var t realmText
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	return &t, t.check()
}

// readValue reads the next value of dec, which holds valid JSON. It refuses an
// object that gives a member twice, of which encoding/json keeps the last.
func readValue(dec *json.Decoder, place string) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		out := map[string]any{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name := tok.(string)
			if _, twice := out[name]; twice {
				return nil, fmt.Errorf("%s: the member %q is given twice", placeName(place), name)
			}
			if out[name], err = readValue(dec, below(place, name)); err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return out, err
	case json.Delim('['):
		out := []any{}
		for dec.More() {
			v, err := readValue(dec, at1(place, len(out)))
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err = dec.Token()
		return out, err
	}
	return tok, nil
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// below is the place of the member name of the object at place, and at1 that of
// an element of a list.
func below(place, name string) string {
	switch {
	case !plainName.MatchString(name):
		return place + "[" + strconv.Quote(name) + "]"
	case place == "":
		return name
	}
	return place + "." + name
}

func at1(place string, i int) string { return place + "[" + strconv.Itoa(i) + "]" }

func placeName(place string) string {
	if place == "" {
		return "the text"
	}
	return place
}

// kindOf names the kind of a value that readValue gave.
func kindOf(v any) string {
	switch v.(type) {
	case map[string]any:
		return "an object"
	case []any:
		return "a list"
	case string:
		return "a string"
	case json.Number:
		return "a number"
	case bool:
		return "a boolean"
	}
	return "null"
}

// bindObjects writes each list of the bind of a stated realm as the object
// that New reads it as, each name bound under itself. A value that is no
// object of realms is left for fit to refuse.
func bindObjects(top map[string]any) error {
	realms, _ := top["realms"].(map[string]any)
	for _, realm := range sortedNames(realms) {
		r, _ := realms[realm].(map[string]any)
		v, ok := r["bind"]
		if !ok {
			continue
		}
		place := below(below("realms", realm), "bind")
		switch v := v.(type) {
		case map[string]any:
		case []any:
			out := map[string]any{}
			for i, e := range v {
				name, ok := e.(string)
				switch {
				case !ok:
					return fmt.Errorf("%s: want a string, not %s", at1(place, i), kindOf(e))
				case strings.Contains(name, "/"):
					return pathBound(at1(place, i), name)
				case out[name] != nil:
					return fmt.Errorf("%s: %q is given twice", at1(place, i), name)
				}
				out[name] = name
			}
			r["bind"] = out
		default:
			return fmt.Errorf("%s: want a list or an object, not %s", place, kindOf(v))
		}
	}
	return nil
}

func pathBound(place, source string) error {
	return fmt.Errorf("%s: %q is a path, and a stated realm takes only a name that its maker lends; its inward names are in its own text", place, source)
}

// fit refuses a value that does not fit the type t, byte for byte in the names
// of members.
func fit(place string, v any, t reflect.Type) error {
	want := func(what string) error {
		return fmt.Errorf("%s: want %s, not %s", placeName(place), what, kindOf(v))
	}
	switch t.Kind() {
	case reflect.String:
		if _, ok := v.(string); !ok {
			return want("a string")
		}
	case reflect.Uint64:
		n, ok := v.(json.Number)
		if !ok {
			return want("a whole number of 0 or more")
		}
		if _, err := strconv.ParseUint(n.String(), 10, 64); err != nil {
			return fmt.Errorf("%s: want a whole number of 0 or more, not %s", place, n)
		}
	case reflect.Slice:
		list, ok := v.([]any)
		if !ok {
			return want("a list")
		}
		for i, e := range list {
			if err := fit(at1(place, i), e, t.Elem()); err != nil {
				return err
			}
		}
	case reflect.Map:
		object, ok := v.(map[string]any)
		if !ok {
			return want("an object")
		}
		for _, name := range sortedNames(object) {
			if err := fit(below(place, name), object[name], t.Elem()); err != nil {
				return err
			}
		}
	case reflect.Struct:
		object, ok := v.(map[string]any)
		if !ok {
			return want("an object")
		}
		fields := map[string]reflect.Type{}
		for _, f := range reflect.VisibleFields(t) {
			if !f.Anonymous {
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				fields[name] = f.Type
			}
		}
		for _, name := range sortedNames(object) {
			field, ok := fields[name]
			if !ok {
				return fmt.Errorf("%s: unknown member %q", placeName(place), name)
			}
			if err := fit(below(place, name), object[name], field); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("%s: apply cannot read a %s", placeName(place), t)
	}
	return nil
}

// check refuses what fits the types and cannot be the inside of a realm.
func (t *realmText) check() error {
	for i, v := range t.Volumes {
		if strings.Contains(v, ":") {
			return fmt.Errorf("%s: %q is a mount, and the top lists the names of the volumes that the realm owns", at1("volumes", i), v)
		}
		// host.ValidName passes two names of the system's, which are names
		// of services of the host alone.
		if !host.ValidName(v) || v == host.TelemetryWriteName || v == host.TelemetryReadName {
			return fmt.Errorf("%s: %q is not the name of a volume: one or more parts joined by \".\", each an ASCII letter, then ASCII letters, digits or \"_\", at most %d bytes in all, and no start with sealab in any case", at1("volumes", i), v, host.MaxNameLength)
		}
	}
	if err := once("volumes", t.Volumes); err != nil {
		return err
	}
	for _, name := range sortedNames(t.Bind) {
		if to := t.Bind[name]; strings.HasPrefix(to, "/") || !strings.Contains(to, "/") {
			return fmt.Errorf("%s: %q is no path REALM/.../NAME with no leading \"/\"", below("bind", name), to)
		}
	}
	for _, name := range sortedNames(t.Realms) {
		place := below("realms", name)
		if !runner.ValidNamePart(name) {
			return notAName(place, name, "realm")
		}
		if err := t.Realms[name].check(place); err != nil {
			return err
		}
	}
	return nil
}

func (r statedRealm) check(place string) error {
	for _, name := range sortedNames(r.Bind) {
		if strings.Contains(r.Bind[name], "/") {
			return pathBound(below(below(place, "bind"), name), r.Bind[name])
		}
	}
	for _, m := range []struct {
		member  string
		sources map[string]string
	}{{"bind", r.Bind}, {"images", r.Images}, {"networks", r.Networks}, {"devices", r.Devices}} {
		for _, name := range sortedNames(m.sources) {
			if m.sources[name] == "" {
				return fmt.Errorf("%s: the source is empty", below(below(place, m.member), name))
			}
		}
	}
	names := map[string]bool{}
	for i, v := range r.Volumes {
		at := at1(below(place, "volumes"), i)
		name, _, ok := mount(v)
		switch {
		case !ok:
			return fmt.Errorf("%s: %q is no mount: a realm takes SOURCE:NAME, SOURCE:NAME:ro or SOURCE:NAME:rw", at, v)
		case names[name]:
			return fmt.Errorf("%s: the name %s is given twice", at, name)
		}
		names[name] = true
	}
	for _, name := range sortedNames(r.Daemons) {
		at, d := below(below(place, "daemons"), name), r.Daemons[name]
		switch {
		case !runner.ValidNamePart(name):
			return notAName(at, name, "daemon")
		case d.Image == "":
			return fmt.Errorf("%s: the member \"image\" is missing", at)
		}
		if err := once(below(at, "devices"), d.Devices); err != nil {
			return err
		}
		if err := once(below(at, "serve"), d.Serve); err != nil {
			return err
		}
	}
	return nil
}

func notAName(place, name, what string) error {
	return fmt.Errorf("%s: %q is not the name of a %s: one part, a lower-case letter, then lower-case letters, digits or \"-\", at most %d bytes", place, name, what, runner.MaxNamePart)
}

// once refuses a list that gives an element twice.
func once(place string, list []string) error {
	for i, e := range list {
		if slices.Contains(list[:i], e) {
			return fmt.Errorf("%s: %q is given twice", at1(place, i), e)
		}
	}
	return nil
}

// mount reads SOURCE:NAME[:MODE], and returns the name and the mount with its
// mode.
func mount(v string) (name, full string, ok bool) {
	parts := strings.Split(v, ":")
	if len(parts) == 2 {
		parts = append(parts, "rw")
	}
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] != "ro" && parts[2] != "rw" {
		return "", "", false
	}
	return parts[1], strings.Join(parts, ":"), true
}

func sortedNames[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
