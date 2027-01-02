package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A run runs the tests that its change needs, and no other. tableFile of the
// commit holds the table that says which, and the whole suite runs in each
// case of doubt.

const (
	// tableFile is the document with the table.
	tableFile = "docs/reference/testing.md"
	// tableHead is the start of the first line of the table.
	tableHead = "| Component | Paths | What runs |"
	// allElse is the row of a path that no other row names.
	allElse = "All else"
	// everything, users and direct are the words of "What runs" that name no
	// package: the whole suite, the packages that use that of the changed file,
	// through any number of others, and those that import it themselves. For a
	// test file, users and direct are its own package alone.
	everything = "everything"
	users      = "users"
	direct     = "direct"
	// cargoWord is before the colon of the word that runs the Rust tests of the
	// crate in the directory after it.
	cargoWord = "cargo"
	// choiceFile is the file of the directory of a run that says what the run
	// runs.
	choiceFile = "choice.json"
)

// Covers is what a result covers.
type Covers struct {
	Whole   bool                `json:"whole" jsonschema:"true when the run had the whole suite."`
	Why     string              `json:"why,omitempty" jsonschema:"Why the change needs the whole suite. Empty when it needs a part."`
	Rows    []string            `json:"rows" jsonschema:"The rows of the table of docs/reference/testing.md that the changed files are in."`
	LeftOut []string            `json:"left_out" jsonschema:"The import paths of the packages whose tests did not run, sealab-tether or sealab-bridge for the Rust tests of its crate, and nix:NAME for each Nix check that did not run, and in a run of a part for each Nix build that did not run."`
	Only    map[string][]string `json:"only,omitempty" jsonschema:"The packages of which only the tests that match one of these patterns ran."`
	Host    []string            `json:"host" jsonschema:"The checks of the rows that are left for the host. Empty when nothing is left: when the gate cannot tell, one entry says so."`
	Nix     []string            `json:"nix,omitempty" jsonschema:"The Nix checks and builds of the run, each as nix:NAME."`
	NoNix   string              `json:"no_nix,omitempty" jsonschema:"Why a run of the whole suite left the Nix checks out. Empty when it had them, and for a run of a part."`
	Race    bool                `json:"race,omitempty" jsonschema:"true when the Go tests of the suite ran with -race, as in the daily run of main."`
}

func wholeCovers() Covers {
	return Covers{Whole: true, Rows: []string{}, LeftOut: []string{}, Host: []string{}}
}

// noBase says that nobody can tell what a commit changes.
const noBase = "the commit has no merge base with main"

// hostUnknown is the entry of Covers.Host when the gate cannot tell what stays
// for the host. An empty list says that nothing stays, and a caller lands a
// commit on that word.
const hostUnknown = "the gate cannot tell what stays for the host: see why, and the column of the host in `" + tableFile + "`"

// choice is what a run runs.
type choice struct {
	Covers
	// Run holds the patterns of the tests of each package that runs, by
	// import path. A package with no pattern runs whole. Run is nil when the
	// whole suite runs.
	Run map[string][]string `json:"run,omitempty"`
	// Lint says that gofmt and go vet run.
	Lint bool `json:"lint,omitempty"`
	// Programs are the programs to build when the suite does not run whole.
	Programs []string `json:"programs,omitempty"`
	// Rust are the programs whose crates get their tests when the suite does
	// not run whole.
	Rust []string `json:"rust,omitempty"`
}

func (c choice) builds(p program) bool { return c.Whole || slices.Contains(c.Programs, p.name) }

func (c choice) tests(p program) bool { return c.Whole || slices.Contains(c.Rust, p.name) }

// needs says whether the run needs the crates of p.
func (c choice) needs(p program) bool { return c.builds(p) || c.tests(p) }

// readChoice reads the choice of the run in dir. A directory with none is of
// a run of the whole suite.
func readChoice(dir string) (choice, error) {
	c := choice{Covers: wholeCovers(), Lint: true}
	data, err := os.ReadFile(filepath.Join(dir, choiceFile))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err == nil {
		c = choice{}
		err = json.Unmarshal(data, &c)
	}
	return c, err
}

// runs is one word of "What runs": a package, by its directory, and a pattern
// of the names of its tests, or "" for all. Of the word cargo:DIR, dir is
// cargoWord and pattern is DIR, and of nix:NAME, nixWord and NAME.
type runs struct{ dir, pattern string }

type row struct {
	name  string
	paths []string
	runs  []runs
	// host says what is left to do by hand.
	host string
}

var codeSpan = regexp.MustCompile("`([^`]+)`")

func spans(cell string) []string {
	var all []string
	for _, m := range codeSpan.FindAllStringSubmatch(cell, -1) {
		all = append(all, m[1])
	}
	return all
}

// parseTable reads the table of the document text.
func parseTable(text string) ([]row, error) {
	_, after, ok := strings.Cut("\n"+text, "\n"+tableHead)
	if !ok {
		return nil, fmt.Errorf("no line that starts with %q", tableHead)
	}
	var rows []row
	// The first two lines are the rest of the head and the line below it.
	for i, line := range strings.Split(after, "\n") {
		if i < 2 {
			continue
		}
		if !strings.HasPrefix(line, "|") {
			break
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) != 4 {
			return nil, fmt.Errorf("a row has %d cells: %s", len(cells), line)
		}
		r := row{name: strings.TrimSpace(cells[0]), paths: spans(cells[1]), host: strings.TrimSpace(cells[3])}
		for _, word := range spans(cells[2]) {
			run := runs{dir: word}
			if word != everything && word != users && word != direct {
				run.dir, run.pattern, _ = strings.Cut(word, ":")
				dir, below := strings.CutPrefix(run.dir, "./")
				switch {
				case run.dir == cargoWord:
					if !slices.ContainsFunc(programs, func(p program) bool { return p.dir == run.pattern }) {
						return nil, fmt.Errorf("row %s: %q is no crate", r.name, word)
					}
				case run.dir == nixWord:
					if _, ok := nixNamed(run.pattern); !ok {
						return nil, fmt.Errorf("row %s: %q is no Nix check or build", r.name, word)
					}
				case !below && run.dir != ".":
					return nil, fmt.Errorf("row %s: %q is no package", r.name, word)
				}
				if run.dir != cargoWord && run.dir != nixWord {
					run.dir = dir
				}
				if _, err := regexp.Compile(run.pattern); err != nil {
					return nil, fmt.Errorf("row %s: %w", r.name, err)
				}
			}
			r.runs = append(r.runs, run)
		}
		if r.name == "" || len(r.runs) == 0 || len(r.paths) == 0 && r.name != allElse {
			return nil, fmt.Errorf("a row lacks its name, its paths or what runs: %s", line)
		}
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		return nil, errors.New("the table has no row")
	}
	return rows, nil
}

// matches says whether the pattern of a row names the file: a pattern that ends
// in "/" names each file below, one with no "/" names a file by its last part,
// and each other names a path.
func matches(pattern, file string) bool {
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(file, pattern)
	}
	if !strings.Contains(pattern, "/") {
		file = path.Base(file)
	}
	ok, _ := path.Match(pattern, file)
	return ok
}

// pick gives the rows of the file, and whether the file needs the whole suite:
// a row says so, no row names it, or it is the table, which no row can change.
func pick(rows []row, file string) (picked []row, whole bool) {
	for _, r := range rows {
		if slices.ContainsFunc(r.paths, func(p string) bool { return matches(p, file) }) {
			picked = append(picked, r)
			whole = whole || slices.Contains(r.runs, runs{dir: everything})
		}
	}
	if len(picked) == 0 {
		return []row{{name: allElse}}, true
	}
	return picked, whole || file == tableFile
}

// goPackage is what go list says of a package.
type goPackage struct {
	ImportPath                         string
	Module                             *struct{ Path string }
	Imports, TestImports, XTestImports []string
	Error                              *struct{ Err string }
}

// dir is the directory of p below the root of its module.
func (p goPackage) dir() string {
	if p.Module == nil {
		return p.ImportPath
	}
	if p.ImportPath == p.Module.Path {
		return "."
	}
	return strings.TrimPrefix(p.ImportPath, p.Module.Path+"/")
}

// goList gives the packages of the source in src, by directory. An error says
// that it cannot tell.
func goList(ctx context.Context, src string) (map[string]goPackage, error) {
	cache, err := os.MkdirTemp("", "list")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cache)
	cmd := exec.CommandContext(ctx, "go", "list", "-e", "-json=ImportPath,Module,Imports,TestImports,XTestImports,Error", "./...")
	cmd.Dir = src
	// As the suite builds them, with cgo, and with nothing that the gate has
	// and the commit does not.
	cmd.Env = append(os.Environ(), "CGO_ENABLED=1", "GOCACHE="+cache, "GOWORK=off", "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go list: %v: %s", err, tail(stderr.String()))
	}
	all := map[string]goPackage{}
	for d := json.NewDecoder(&out); ; {
		var p goPackage
		if err := d.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list: %v", err)
		}
		if p.Error != nil {
			return nil, fmt.Errorf("go list: %s: %s", p.ImportPath, p.Error.Err)
		}
		all[p.dir()] = p
	}
	if len(all) == 0 {
		return nil, errors.New("go list gives no package")
	}
	return all, nil
}

// usersOf gives the import paths of the packages that use one of changed, in
// their code or in their tests, and changed itself.
func usersOf(all map[string]goPackage, changed map[string]bool) []string {
	uses := maps.Clone(changed)
	for grew := true; grew; {
		grew = false
		for _, p := range all {
			if !uses[p.ImportPath] && slices.ContainsFunc(p.Imports, func(i string) bool { return uses[i] }) {
				uses[p.ImportPath], grew = true, true
			}
		}
	}
	var found []string
	for _, p := range all {
		test := slices.Concat(p.TestImports, p.XTestImports)
		if uses[p.ImportPath] || slices.ContainsFunc(test, func(i string) bool { return uses[i] }) {
			found = append(found, p.ImportPath)
		}
	}
	return found
}

// directOf gives the import paths of the packages that import one of changed
// themselves, in their code or in their tests, and changed itself.
func directOf(all map[string]goPackage, changed map[string]bool) []string {
	var found []string
	for _, p := range all {
		if changed[p.ImportPath] || slices.ContainsFunc(slices.Concat(p.Imports, p.TestImports, p.XTestImports), func(i string) bool { return changed[i] }) {
			found = append(found, p.ImportPath)
		}
	}
	return found
}

// nixPaths are the files that the recipes of the Nix checks read beside the Go
// code, as the paths of a row. CHANGES.md is not here: the programs only carry
// it. go.mod and go.sum are also the input of a hash in nix/.
var nixPaths = []string{"nix/", "flake.*", "tether/", "bridge/", "units/", "go.mod", "go.sum", "docs/team/driver.md",
	"images/agent/Containerfile", "images/sealab/sealab.py", "images/sealab/sealab-agy-login"}

// noNix is why a run of the whole suite has no Nix check.
const noNix = "the change has no file that the Nix checks build or read"

// nixReads says whether the Nix checks build or read one of the files: one of
// nixPaths, or one of a package that a program of cmd/ or its tests hold. The
// recipes run the tests of each program that they build, and no other Go test.
// all are the packages of the commit. A Go file whose package is gone counts when it was
// below a directory that the recipes take.
func nixReads(files map[string]bool, all map[string]goPackage) bool {
	byPath := map[string]goPackage{}
	for _, p := range all {
		byPath[p.ImportPath] = p
	}
	built := map[string]bool{}
	var hold func(p goPackage)
	hold = func(p goPackage) {
		if built[p.dir()] {
			return
		}
		built[p.dir()] = true
		for _, i := range p.Imports {
			if q, ok := byPath[i]; ok {
				hold(q)
			}
		}
	}
	for dir, p := range all {
		if strings.HasPrefix(dir, "cmd/") {
			hold(p)
			for _, i := range slices.Concat(p.TestImports, p.XTestImports) {
				if q, ok := byPath[i]; ok {
					hold(q)
				}
			}
		}
	}
	for file := range files {
		if slices.ContainsFunc(nixPaths, func(p string) bool { return matches(p, file) }) {
			return true
		}
		isGo := strings.HasSuffix(file, ".go")
		if strings.HasPrefix(file, "cmd/") && !strings.HasSuffix(file, ".md") {
			return true
		}
		if strings.HasSuffix(file, "_test.go") || strings.HasSuffix(file, ".md") || strings.Contains(file, "testdata/") {
			continue
		}
		dir := path.Dir(file)
		if _, ok := all[dir]; isGo && !ok {
			top, _, _ := strings.Cut(file, "/")
			if slices.Contains([]string{"internal", "service", file}, top) {
				return true
			}
			continue
		}
		// A file that is no Go code can be embedded in the package above it.
		for !isGo && dir != "." {
			if _, ok := all[dir]; ok {
				break
			}
			dir = path.Dir(dir)
		}
		if (isGo || dir != ".") && built[dir] {
			return true
		}
	}
	return false
}

// changes are the files by which commit differs from its merge bases with
// main, each with whether it is gone, and the bases. With no file it says why.
func (m *mirror) changes(ctx context.Context, commit, main string) (files map[string]bool, bases []string, why string, err error) {
	out, err := git(ctx, "-C", m.dir, "merge-base", "--all", commit, main)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, nil, noBase, nil
		}
		return nil, nil, "", err
	}
	bases = strings.Fields(out)
	if slices.Contains(bases, commit) {
		return nil, nil, "the commit is on main", nil
	}
	files = map[string]bool{}
	for _, base := range bases {
		out, err := git(ctx, "-C", m.dir, "diff", "--no-renames", "--name-status", "-z", base, commit)
		if err != nil {
			return nil, nil, "", err
		}
		f := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
		for i := 0; i+1 < len(f); i += 2 {
			files[f[i+1]] = files[f[i+1]] || f[i] == "D"
		}
	}
	if len(files) == 0 {
		return nil, nil, "the change has no file", nil
	}
	return files, bases, "", nil
}

// choose says what the run of commit runs. src holds the source of commit, and
// tmp is a directory for that of a merge base. full asks for the whole suite,
// and the choice still says the rows of the change.
func (g *gate) choose(ctx context.Context, commit, main, src, tmp string, full bool) (choice, error) {
	c := choice{Covers: wholeCovers(), Lint: true}
	files, bases, why, err := g.git.changes(ctx, commit, main)
	if err != nil || why != "" {
		c.Why = why
		if why == noBase {
			c.Host = []string{hostUnknown}
		}
		return c, err
	}
	text, err := git(ctx, "-C", g.git.dir, "show", commit+":"+tableFile)
	if err != nil {
		c.Why, c.Host = "the commit has no "+tableFile, []string{hostUnknown}
		return c, nil
	}
	rows, err := parseTable(text)
	if err != nil {
		c.Why, c.Host = tableFile+" does not parse: "+err.Error(), []string{hostUnknown}
		return c, nil
	}

	var doubt string
	named := map[runs]string{} // the packages of the rows, each with its row
	used := map[string]bool{}  // the files whose packages have users to run: true for all users, false for the direct ones
	goFile, gone := false, false
	crates := map[string]bool{} // the directories of the crates of the rows
	for _, file := range slices.Sorted(maps.Keys(files)) {
		goFile = goFile || strings.HasSuffix(file, ".go")
		gone = gone || files[file]
		picked, whole := pick(rows, file)
		if whole {
			doubt = cmp.Or(doubt, "the change has "+file)
		}
		for _, r := range picked {
			if !slices.Contains(c.Rows, r.name) {
				c.Rows = append(c.Rows, r.name)
				if r.host != "" {
					c.Host = append(c.Host, r.host)
				}
			}
			for _, run := range r.runs {
				switch run.dir {
				case everything:
				case users:
					used[file] = true
				case direct:
					used[file] = used[file]
				case cargoWord:
					crates[run.pattern] = true
				case nixWord:
					if word := nixWord + ":" + run.pattern; !slices.Contains(c.Nix, word) {
						c.Nix = append(c.Nix, word)
					}
				default:
					named[run] = r.name
				}
			}
		}
	}
	slices.Sort(c.Rows)
	slices.Sort(c.Host)
	if full {
		c.Why = cmp.Or(doubt, "full asks for it")
		return c, nil
	}

	all, err := goList(ctx, src)
	if err != nil {
		c.Why = cmp.Or(doubt, err.Error())
		return c, ctx.Err()
	}
	if doubt != "" {
		c.Why = doubt
		if !nixReads(files, all) {
			c.NoNix = noNix
		}
		return c, nil
	}
	graphs := []map[string]goPackage{all}
	// A file that is gone can leave no trace of its users.
	if gone && len(used) > 0 {
		for _, base := range bases {
			dir := filepath.Join(tmp, "base")
			if err := g.git.export(ctx, base, dir); err != nil {
				return c, err
			}
			old, err := goList(ctx, dir)
			if rerr := removeAll(dir); rerr != nil {
				return c, rerr
			}
			if err != nil {
				c.Why = "at the merge base, " + err.Error()
				return c, ctx.Err()
			}
			graphs = append(graphs, old)
		}
	}

	run := map[string][]string{}
	// add puts a package in run. With no pattern it runs whole, whatever
	// other rows name of it.
	add := func(pkg, pattern string) {
		old, there := run[pkg]
		switch {
		case pattern == "":
			run[pkg] = nil
		case !there || old != nil:
			run[pkg] = append(old, pattern)
		}
	}
	changed := map[string]bool{} // the packages of used, and true when one of their files asks for all users
	for _, file := range slices.Sorted(maps.Keys(used)) {
		// No package can import a test file, so only its own package runs.
		if strings.HasSuffix(file, "_test.go") {
			if p, ok := all[path.Dir(file)]; ok {
				add(p.ImportPath, "")
				continue
			}
			// The package is gone with its last file.
			if files[file] {
				continue
			}
		}
		found := false
		for _, graph := range graphs {
			if p, ok := graph[path.Dir(file)]; ok {
				changed[p.ImportPath], found = changed[p.ImportPath] || used[file], true
			}
		}
		if !found {
			c.Why = "no package holds " + file
			return c, nil
		}
	}
	there := map[string]bool{}
	for _, p := range all {
		there[p.ImportPath] = true
	}
	far, near := map[string]bool{}, map[string]bool{}
	for pkg, all := range changed {
		near[pkg] = true
		if all {
			far[pkg] = true
		}
	}
	// A package that the change reaches only by direct, and of which a row of
	// the change names some tests, runs those tests alone.
	some := map[string]bool{}
	for r := range named {
		if p, ok := all[r.dir]; ok && r.pattern != "" {
			some[p.ImportPath] = true
		}
	}
	for _, graph := range graphs {
		for _, pkg := range usersOf(graph, far) {
			if there[pkg] {
				add(pkg, "")
			}
		}
		for _, pkg := range directOf(graph, near) {
			if there[pkg] && (near[pkg] || !some[pkg]) {
				add(pkg, "")
			}
		}
	}
	for r, name := range named {
		p, ok := all[r.dir]
		if !ok {
			c.Why = fmt.Sprintf("row %s names %s, which the commit lacks", name, r.dir)
			return c, nil
		}
		add(p.ImportPath, r.pattern)
	}

	if len(run) == 0 {
		c.Why = "no package is left to run"
		return c, nil
	}

	c.Whole, c.Lint, c.Run = false, goFile, run
	for _, p := range all {
		patterns, ok := run[p.ImportPath]
		switch {
		case !ok:
			c.LeftOut = append(c.LeftOut, p.ImportPath)
		case patterns != nil:
			if c.Only == nil {
				c.Only = map[string][]string{}
			}
			slices.Sort(patterns)
			c.Only[p.ImportPath] = patterns
		}
	}
	for _, pr := range programs {
		if crates[pr.dir] {
			c.Rust = append(c.Rust, pr.name)
		} else if _, ok := manifest(src, pr.dir); ok {
			c.LeftOut = append(c.LeftOut, pr.name)
		}
	}
	slices.Sort(c.LeftOut)
	// A program is for the tests that the rows of its sources name.
	for _, pr := range programs {
		picked, _ := pick(rows, pr.dir+"/src/main.rs")
		for _, r := range picked {
			for _, want := range r.runs {
				if p, ok := all[want.dir]; ok {
					if _, ok := run[p.ImportPath]; ok && !slices.Contains(c.Programs, pr.name) {
						c.Programs = append(c.Programs, pr.name)
					}
				}
			}
		}
	}
	return c, nil
}
