package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// testFiles is the test files of one package of the repository.
type testFiles struct {
	// uses holds the names that each declaration at the top level refers to,
	// and says the strings that it holds, by the name of the declaration.
	uses, says map[string][]string
}

func readTests(t *testing.T, files []string) testFiles {
	t.Helper()
	p := testFiles{uses: map[string][]string{}, says: map[string][]string{}}
	for _, file := range files {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		add := func(name string, n ast.Node) {
			ast.Inspect(n, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					p.uses[name] = append(p.uses[name], x.Name)
				case *ast.BasicLit:
					if s, err := strconv.Unquote(x.Value); err == nil && x.Kind == token.STRING {
						p.says[name] = append(p.says[name], s)
					}
				case *ast.CallExpr:
					// filepath.Join of strings alone names one file.
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Join" {
						var parts []string
						for _, a := range x.Args {
							if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING {
								s, _ := strconv.Unquote(lit.Value)
								parts = append(parts, s)
							}
						}
						if len(parts) == len(x.Args) {
							p.says[name] = append(p.says[name], filepath.Join(parts...))
						}
					}
				}
				return true
			})
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				add(d.Name.Name, d.Body)
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok {
						for _, n := range v.Names {
							add(n.Name, v)
						}
					}
				}
			}
		}
	}
	return p
}

// testsThat are the tests of the package that reach a declaration for whose
// strings is is true.
func (p testFiles) testsThat(is func(string) bool) []string {
	reach := map[string]bool{}
	for name, said := range p.says {
		if slices.ContainsFunc(said, is) {
			reach[name] = true
		}
	}
	for grew := len(reach) > 0; grew; {
		grew = false
		for name, used := range p.uses {
			if !reach[name] && slices.ContainsFunc(used, func(u string) bool { return reach[u] }) {
				reach[name], grew = true, true
			}
		}
	}
	var tests []string
	for name := range reach {
		if strings.HasPrefix(name, "Test") && name != "TestMain" {
			tests = append(tests, name)
		}
	}
	slices.Sort(tests)
	return tests
}

// The table of the repository names paths, packages, tests, and Nix checks and
// builds that are there.
// And a test that reads a file of another package, builds a program of another
// package, or starts sealab-tether or sealab-bridge, is in a row of that file or
// of that program.
func TestTheTableOfTheRepository(t *testing.T) {
	const root = "../.."
	text, err := os.ReadFile(filepath.Join(root, tableFile))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseTable(string(text))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	tests := map[string][]string{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); path != root && (strings.HasPrefix(n, ".") || n == "target" || n == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		files = append(files, filepath.ToSlash(rel))
		if dir := filepath.ToSlash(filepath.Dir(rel)); strings.HasSuffix(rel, "_test.go") {
			tests[dir] = append(tests[dir], path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	packages := map[string]testFiles{}
	for dir, names := range tests {
		packages[dir] = readTests(t, names)
	}
	// selects says whether the rows of file run the test of the package dir.
	selects := func(file, dir, test string) bool {
		picked, whole := pick(rows, file)
		if whole {
			return true
		}
		for _, r := range picked {
			for _, run := range r.runs {
				if run.dir == dir && (run.pattern == "" || regexp.MustCompile(run.pattern).MatchString(test)) {
					return true
				}
			}
		}
		return false
	}

	for _, r := range rows {
		for _, pattern := range r.paths {
			if !slices.ContainsFunc(files, func(f string) bool { return matches(pattern, f) }) {
				t.Errorf("row %s: the path %s names no file", r.name, pattern)
			}
		}
		for _, run := range r.runs {
			if n, ok := nixNamed(run.pattern); ok && run.dir == nixWord {
				def, file := n.name+" =", "nix/packages.nix"
				if n.check {
					def, file = "checks.x86_64-linux."+def, "flake.nix"
				}
				if data, err := os.ReadFile(filepath.Join(root, file)); err != nil || !strings.Contains(string(data), def) {
					t.Errorf("row %s: %s does not define %s", r.name, file, n.name)
				}
			}
			if run.dir == everything || run.dir == users || run.dir == direct || run.dir == cargoWord || run.dir == nixWord {
				continue
			}
			p, ok := packages[run.dir]
			if !ok {
				t.Errorf("row %s: %s is no package with tests", r.name, run.dir)
				continue
			}
			if run.pattern != "" && !slices.ContainsFunc(p.testsThat(func(string) bool { return true }), regexp.MustCompile(run.pattern).MatchString) {
				t.Errorf("row %s: %s names no test of %s", r.name, run.pattern, run.dir)
			}
		}
	}

	isFile := func(name string) bool { return slices.Contains(files, name) }
	for dir, p := range packages {
		if dir == "ci/gate" {
			// Its tests name files of the modules that they make, and a change
			// of it runs everything.
			continue
		}
		// named gives the files that s names outside the package: a path of a
		// file, a glob, the directory of documents, or, as a path that starts
		// with "./" or "../", the directory of a package.
		named := func(s string) []string {
			at := filepath.ToSlash(filepath.Join(dir, s))
			if strings.HasPrefix(at, "../") || at == "." {
				return nil
			}
			var found []string
			switch {
			case strings.ContainsAny(at, "*"):
				for _, f := range files {
					if ok, _ := filepath.Match(at, f); ok {
						found = append(found, f)
					}
				}
			case isFile(at):
				found = []string{at}
			case strings.HasPrefix(at+"/", "docs/"):
				for _, f := range files {
					if strings.HasPrefix(f, at+"/") {
						found = append(found, f)
					}
				}
			case strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../"):
				for _, f := range files {
					if filepath.ToSlash(filepath.Dir(f)) == at && strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, "_test.go") {
						found = append(found, f)
					}
				}
			}
			return slices.DeleteFunc(found, func(f string) bool {
				return filepath.ToSlash(filepath.Dir(f)) == dir && !strings.HasSuffix(f, ".md")
			})
		}
		seen := map[string]bool{}
		for _, said := range p.says {
			for _, s := range said {
				if seen[s] || len(s) > 200 || strings.ContainsAny(s, "\n ") {
					continue
				}
				seen[s] = true
				for _, file := range named(s) {
					for _, test := range p.testsThat(func(x string) bool { return x == s }) {
						if !selects(file, dir, test) {
							t.Errorf("%s %s names %s, and no row of that file runs it", dir, test, file)
						}
					}
				}
			}
		}
		for _, program := range programs {
			for _, test := range p.testsThat(func(s string) bool { return slices.Contains(program.variables, s) }) {
				if !selects(program.dir+"/src/main.rs", dir, test) {
					t.Errorf("%s %s starts %s, and the row of %s/ does not run it", dir, test, program.name, program.dir)
				}
			}
		}
	}
}

// The build of a program with Nix runs the tests of its packages in the
// sandbox. A change of one of them runs that build, or a test that passes only
// outside the sandbox reaches main.
func TestAChangeOfAPackageThatNixTestsRunsItsBuild(t *testing.T) {
	recipe, err := os.ReadFile("../../nix/packages.nix")
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join("../..", tableFile))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseTable(string(text))
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]bool{}
	for _, m := range regexp.MustCompile(`"((?:cmd|internal)/[\w-]+)"`).FindAllStringSubmatch(string(recipe), -1) {
		dirs[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`serviceImage "(\w+)"`).FindAllStringSubmatch(string(recipe), -1) {
		dirs["cmd/sealab-svc-"+m[1]] = true
	}
	for _, m := range regexp.MustCompile(`binary "([\w-]+)"`).FindAllStringSubmatch(string(recipe), -1) {
		dirs["cmd/"+m[1]] = true
	}
	if len(dirs) < 9 {
		t.Fatalf("the recipe names %v", dirs)
	}
	for dir := range dirs {
		built := slices.ContainsFunc(rows, func(r row) bool {
			return slices.ContainsFunc(r.paths, func(p string) bool { return matches(p, dir+"/x.go") }) &&
				slices.ContainsFunc(r.runs, func(w runs) bool { return w.dir == nixWord })
		})
		if !built {
			t.Errorf("%s: no row of %s builds it with Nix", dir, tableFile)
		}
	}
}
