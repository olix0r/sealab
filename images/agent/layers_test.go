package agent

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// layerStage is a stage of a Containerfile for this test: the image or stage
// that it stands on, and its instructions.
type layerStage struct {
	from string
	body []string
}

// instructions reads a Containerfile into its instructions, one string for
// each, with the continuations joined and the comments left out.
func instructions(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	cur := ""
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if cont, ok := strings.CutSuffix(line, `\`); ok {
			cur += cont
			continue
		}
		cur += line
		if s := strings.Join(strings.Fields(cur), " "); s != "" {
			out = append(out, s)
		}
		cur = ""
	}
	return out
}

// copiesBinary reports whether an instruction is a COPY of the binary: one to
// /usr/local/bin/sealab, or one of a source with the name sealab.
func copiesBinary(in string) bool {
	args, ok := strings.CutPrefix(in, "COPY ")
	if !ok {
		return false
	}
	f := strings.Fields(args)
	for len(f) > 0 && strings.HasPrefix(f[0], "--") {
		f = f[1:]
	}
	if len(f) < 2 {
		return false
	}
	for _, src := range f[:len(f)-1] {
		if path.Base(src) == "sealab" {
			return true
		}
	}
	return f[len(f)-1] == "/usr/local/bin/sealab"
}

// Each task image copies sealab above its packages and tools. Only the image
// of the agents adds a layer above it, for the skill. A change of a layer makes
// anew each layer that stands on it, so a change of sealab's code then keeps
// the layers of the packages and tools. After the COPY of the binary, the last
// stage holds only instructions that make no layer, and the skill that the
// binary writes. No stage that the last stage stands on copies the binary, and
// the first of those stages stands on no image that holds it. Above the base
// image, the default of BASE is the base image without the binary.
func TestTheBinaryIsAboveThePackagesAndToolsOfEachTaskImage(t *testing.T) {
	noLayer := map[string]bool{"ENV": true, "ENTRYPOINT": true, "CMD": true, "USER": true, "WORKDIR": true, "LABEL": true}
	withBinary := map[string]bool{"localhost/sealab-base:dev": true, "localhost/sealab-work:dev": true}
	const lower = "localhost/sealab-base-lower:dev"
	for _, dir := range []string{"base", "work", "agent"} {
		name := "images/" + dir + "/Containerfile"
		ins := instructions(t, filepath.Join("..", dir, "Containerfile"))
		args := map[string]string{}
		// The instructions of each named stage, and the image or stage that
		// it stands on.
		stages := map[string]*layerStage{}
		var cur *layerStage
		last := -1
		for i, in := range ins {
			if rest, ok := strings.CutPrefix(in, "ARG "); ok && last < 0 {
				k, v, _ := strings.Cut(rest, "=")
				args[k] = v
			}
			if rest, ok := strings.CutPrefix(in, "FROM "); ok {
				last = i
				f := strings.Fields(rest)
				cur = &layerStage{from: f[0]}
				if len(f) == 3 && strings.EqualFold(f[1], "AS") {
					stages[f[2]] = cur
				}
				continue
			}
			if cur != nil {
				cur.body = append(cur.body, in)
			}
		}
		if last < 0 {
			t.Errorf("%s has no FROM", name)
			continue
		}
		if base := args["BASE"]; dir != "base" && base != lower {
			t.Errorf("%s: the default of ARG BASE is %q, not %s", name, base, lower)
		}
		// The image agent has tags after it: its stage is the one to follow.
		if a := stages["agent"]; dir == "agent" && a != nil {
			cur = a
		}
		// Follow the last stage through the stages of this file to the image
		// that the first of them stands on. A stage name leaves the map when
		// it is followed, so the walk ends.
		from := cur.from
		for parent := stages[from]; parent != nil; parent = stages[from] {
			delete(stages, from)
			for _, in := range parent.body {
				if copiesBinary(in) {
					t.Errorf("%s: the stage %s, which the last stage stands on, copies the binary: %q", name, from, in)
				}
			}
			from = parent.from
		}
		if arg, ok := strings.CutPrefix(from, "${"); ok {
			from = args[strings.TrimSuffix(arg, "}")]
		}
		if withBinary[from] {
			t.Errorf("%s: the last stage stands on %s, which holds the binary", name, from)
		}
		top := cur.body
		at := -1
		for i, in := range top {
			if strings.HasPrefix(in, "COPY ") && strings.HasSuffix(in, " /usr/local/bin/sealab") {
				at = i
			}
		}
		if at < 0 {
			t.Errorf("%s: the last stage has no COPY of the binary to /usr/local/bin/sealab", name)
			continue
		}
		for _, in := range top[at+1:] {
			if noLayer[strings.Fields(in)[0]] || in == "RUN /usr/local/bin/sealab skill setup" {
				continue
			}
			t.Errorf("%s: %q is above the binary", name, in)
		}
	}
}
