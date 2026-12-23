// Package internal_test holds a rule about the packages of the module.
package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The Bluesky service, the label service and the checks of their tokens are
// for a module of their own, so that a move of their files is the whole move.
// Of this module they import the public packages and each other, in their
// tests too, and no package that stays imports one of them.
func TestThePackagesThatLeaveImportOnlyThePublicPackagesOfTheModule(t *testing.T) {
	leaving := []string{"internal/bsky", "internal/label", "internal/servicetoken", "cmd/sealab-svc-bsky", "cmd/sealab-svc-label"}
	public := []string{"service", "service/servicetest"}
	mod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(mod), "\n")
	module, ok := strings.CutPrefix(line, "module ")
	if !ok {
		t.Fatalf("go.mod starts with %q", line)
	}
	found := map[string]bool{}
	// The files are parsed, and not built: a build tag hides no import.
	err = filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		dir := path.Dir(strings.TrimPrefix(filepath.ToSlash(p), "../"))
		leaves := slices.Contains(leaving, dir)
		found[dir] = true
		for _, spec := range f.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			rel, ours := strings.CutPrefix(name, module+"/")
			switch {
			case !ours:
			case leaves && !slices.Contains(leaving, rel) && !slices.Contains(public, rel):
				t.Errorf("%s imports %s, which stays in this module and is not public", p, rel)
			case !leaves && slices.Contains(leaving, rel):
				t.Errorf("%s imports %s, which leaves this module", p, rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range leaving {
		if !found[dir] {
			t.Errorf("no Go file in %s", dir)
		}
	}
}
