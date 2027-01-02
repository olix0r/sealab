package main

import (
	"cmp"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/itemservice"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// table is the table of the module of a test.
const table = `# Tests

| Component | Paths | What runs | By hand, on the host |
|---|---|---|---|
| Documents | ` + "`docs/` `*.md`" + ` | ` + "`./d`" + ` | |
| Go code | ` + "`*.go`" + ` | ` + "`users`" + ` | |
| Runner | ` + "`b/`" + ` | ` + "`users`" + ` | the tests of b that need a network |
| Tether | ` + "`tether/`" + ` | ` + "`./a:^TestA` `nix:sealab-tether` `nix:tethers`" + ` | its Rust tests |
| All else | each path that no row names, ` + "`go.mod` `ci/gate/`" + ` | ` + "`everything`" + ` | |
`

// lib is a package of the module of a test, which has the function F and one
// test.
func lib(name string, imports ...string) string {
	src := "package " + name + "\n\n"
	for _, i := range imports {
		src += "import _ \"example.test/m/" + i + "\"\n"
	}
	return src + "\nfunc F() {}\n"
}

func oneTest(pkg, name string, imports ...string) string {
	src := "package " + pkg + "\n\nimport \"testing\"\n"
	for _, i := range imports {
		src += "import _ \"example.test/m/" + i + "\"\n"
	}
	return src + "\nfunc " + name + "(t *testing.T) {}\n"
}

// tableModule is a module of packages that use each other: b uses a, c uses a
// in its tests alone, d uses no package, and e uses gone.
func tableModule() map[string]string {
	return map[string]string{
		"docs/reference/testing.md": table,
		"docs/note.md":              "note\n",
		"a/a.go":                    lib("a"),
		"a/extra.go":                "package a\n\nfunc G() {}\n",
		"a/x_test.go":               oneTest("a", "TestA") + "\nfunc TestOtherA(t *testing.T) {}\n",
		"b/b.go":                    lib("b", "a"),
		"b/x_test.go":               oneTest("b", "TestB"),
		"c/c.go":                    lib("c"),
		"c/x_test.go":               oneTest("c", "TestC", "a"),
		"d/x_test.go":               oneTest("d", "TestD"),
		"gone/gone.go":              lib("gone"),
		"e/e.go":                    lib("e", "gone"),
		"e/x_test.go":               oneTest("e", "TestE"),
	}
}

// newTableHarness is a harness whose main has the table and tableModule.
func newTableHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.commit("main", tableModule())
	return h
}

// change commits on the branch "change", after it removes the files of gone.
func (h *harness) change(t *testing.T, files map[string]string, gone ...string) string {
	t.Helper()
	h.git("checkout", "-q", "-B", "change", "main")
	for _, name := range gone {
		h.git("rm", "-qr", name)
	}
	for name, text := range files {
		put(t, filepath.Join(h.repo.dir, name), text)
	}
	h.git("add", "-A")
	h.git("commit", "-q", "--allow-empty", "-m", "change")
	id := h.git("rev-parse", "HEAD")
	h.git("checkout", "-q", "main")
	return id
}

// orphan commits files on a branch that shares no commit with main.
func (h *harness) orphan(t *testing.T, files map[string]string) string {
	t.Helper()
	h.git("checkout", "-q", "--orphan", "orphan")
	for name, text := range files {
		put(t, filepath.Join(h.repo.dir, name), text)
	}
	h.git("add", "-A")
	h.git("commit", "-q", "-m", "orphan")
	id := h.git("rev-parse", "HEAD")
	h.git("checkout", "-q", "main")
	return id
}

// ran is the packages of the module that the run did not leave out.
func ran(t *testing.T, res Result) []string {
	t.Helper()
	if res.Covers == nil {
		t.Fatalf("no covers: %+v", res)
	}
	var all []string
	for _, p := range []string{"a", "b", "c", "d", "e", "f"} {
		if !slices.Contains(res.Covers.LeftOut, "example.test/m/"+p) {
			all = append(all, p)
		}
	}
	return all
}

var everyPackage = []string{"a", "b", "c", "d", "e", "f"}

func TestAChangeThatMustRunEverythingDoes(t *testing.T) {
	broken := "| Component | Paths | What runs | By hand, on the host |\n|---|---|---|---|\n| Documents | `docs/` | |\n"
	for name, c := range map[string]struct {
		// main is committed to main before the change.
		main, change map[string]string
		gone         []string
		// orphan commits the change with no history.
		orphan bool
		why    string
		// unknown says that nobody can tell what stays for the host.
		unknown bool
	}{
		"a commit with no merge base": {orphan: true, change: map[string]string{"docs/note.md": "new\n"}, why: "no merge base", unknown: true},
		"a path with no row":          {change: map[string]string{"x/y.txt": "y"}, why: "x/y.txt"},
		"go.mod":                      {change: map[string]string{"go.mod": "module example.test/m\n\ngo 1.27\n\n"}, why: "go.mod"},
		"the gate":                    {change: map[string]string{"ci/gate/x.md": "x"}, why: "ci/gate/x.md"},
		"the table":                   {change: map[string]string{"docs/reference/testing.md": table + "\nMore.\n"}, why: "testing.md"},
		"a table that is gone":        {main: map[string]string{"docs/note.md": "old\n"}, gone: []string{"docs/reference/testing.md"}, why: "testing.md", unknown: true},
		"a table that does not parse": {
			main:   map[string]string{"docs/reference/testing.md": broken},
			change: map[string]string{"docs/note.md": "new\n"}, why: "parse", unknown: true,
		},
		"a row that names no package": {
			main:   map[string]string{"docs/reference/testing.md": strings.Replace(table, "`./d`", "`./nowhere`", 1)},
			change: map[string]string{"docs/note.md": "new\n"}, why: "nowhere",
		},
		"a change that leaves no package to run": {gone: []string{"d"}, why: "no package"},
		"a Go file with no package":              {change: map[string]string{"a/testdata/t.go": "package t\n"}, why: "a/testdata/t.go"},
		"a test file with no package":            {change: map[string]string{"a/testdata/t_test.go": "package t\n"}, why: "a/testdata/t_test.go"},
		"a Go file that does not parse": {
			change: map[string]string{"a/bad.go": "package a\n\nimport (\n"}, why: "go list",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTableHarness(t)
			if c.main != nil {
				h.commit("main", c.main)
			}
			var id string
			if c.orphan {
				id = h.orphan(t, c.change)
			} else {
				id = h.change(t, c.change, c.gone...)
			}
			res := h.check(t, id, false)
			cov := res.Covers
			if cov == nil || !cov.Whole || len(cov.LeftOut) != 0 || !strings.Contains(cov.Why, c.why) {
				t.Errorf("covers %+v, want the whole suite, for %q", cov, c.why)
			}
			if cov != nil && slices.Contains(cov.Host, hostUnknown) != c.unknown {
				t.Errorf("for the host %q, want the entry of a list that is not known: %v", cov.Host, c.unknown)
			}
		})
	}
}

func TestACommitOnMainGetsTheWholeSuite(t *testing.T) {
	h := newTableHarness(t)
	h.commit("main", map[string]string{"docs/note.md": "new\n"})
	for _, id := range []string{h.git("rev-parse", "main"), h.git("rev-parse", "main~1")} {
		if res := h.check(t, id, false); res.Covers == nil || !res.Covers.Whole {
			t.Errorf("covers %+v", res.Covers)
		}
	}
}

func TestAChangeRunsThePackagesThatUseIt(t *testing.T) {
	for name, c := range map[string]struct {
		change map[string]string
		gone   []string
		ran    []string
		rows   []string
		host   []string
	}{
		"its code and its tests": {
			change: map[string]string{"a/a.go": lib("a") + "\nfunc H() {}\n"},
			ran:    []string{"a", "b", "c"}, rows: []string{"Go code"},
		},
		"a file that is gone": {
			gone: []string{"a/extra.go"},
			ran:  []string{"a", "b", "c"}, rows: []string{"Go code"},
		},
		"a package that is gone": {
			gone: []string{"gone"},
			ran:  []string{"e"}, rows: []string{"Go code"},
		},
		"a document": {
			change: map[string]string{"docs/note.md": "new\n"},
			ran:    []string{"d"}, rows: []string{"Documents"},
		},
		"two rows": {
			change: map[string]string{"docs/note.md": "new\n", "b/b.go": lib("b", "a") + "\nfunc H() {}\n"},
			ran:    []string{"b", "d"}, rows: []string{"Documents", "Go code", "Runner"},
			host: []string{"the tests of b that need a network"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTableHarness(t)
			res := h.check(t, h.change(t, c.change, c.gone...), false)
			if res.Covers == nil || res.Covers.Whole {
				t.Fatalf("covers %+v", res.Covers)
			}
			if got := ran(t, res); !slices.Equal(got, c.ran) || !slices.Equal(res.Covers.Rows, c.rows) || !slices.Equal(res.Covers.Host, append([]string{}, c.host...)) {
				t.Errorf("ran %v for rows %v, by hand %q: want %v, %v, %q", got, res.Covers.Rows, res.Covers.Host, c.ran, c.rows, c.host)
			}
		})
	}
}

// No package can import a test file, so a changed one runs its own package.
// A row of the file that names a package still adds that package.
// direct stops after the packages that import the changed one themselves. One
// of these, of which a row of the change names some tests, runs those alone,
// and runs whole when the change is its own.
func TestDirectRunsThePackagesThatImportTheChangedOne(t *testing.T) {
	core := "| Go code | `*.go` | `direct` `./c:^TestC$` | |\n| Deep | `gone/` | `users` | |\n"
	h := newTableHarness(t)
	h.commit("main", map[string]string{
		"docs/reference/testing.md": strings.Replace(table, "| Go code | `*.go` | `users` | |\n", core, 1),
		"c/y_test.go":               oneTest("c", "TestOtherC"),
		"f/f.go":                    lib("f", "b"),
		"f/x_test.go":               oneTest("f", "TestF"),
		"d/d.go":                    lib("d", "e"),
	})
	some := map[string][]string{"example.test/m/c": {"^TestC$"}}
	for name, c := range map[string]struct {
		change string
		ran    []string
		only   map[string][]string
	}{
		"f uses a through b alone":      {"a/a.go", []string{"a", "b", "c"}, some},
		"the change is c's own":         {"c/c.go", []string{"c"}, nil},
		"a test file":                   {"b/x_test.go", []string{"b", "c"}, some},
		"users goes on, here to d by e": {"gone/gone.go", []string{"c", "d", "e"}, some},
	} {
		t.Run(name, func(t *testing.T) {
			old := h.git("show", "main:"+c.change)
			res := h.check(t, h.change(t, map[string]string{c.change: old + "\n\nvar _ = 1\n"}), false)
			if res.Result != passed || res.Covers.Whole || !slices.Equal(ran(t, res), c.ran) || !reflect.DeepEqual(res.Covers.Only, c.only) {
				t.Errorf("ran %v with %v, want %v with %v: %+v", ran(t, res), res.Covers.Only, c.ran, c.only, res)
			}
		})
	}
}

func TestAChangedTestFileRunsItsOwnPackageAlone(t *testing.T) {
	read := strings.Replace(table, "| All else |", "| Read by d | `a/x_test.go` | `./d` | |\n| All else |", 1)
	test := oneTest("a", "TestA") + "\nfunc TestOtherA(t *testing.T) {}\n\nfunc helper() {}\n"
	for name, c := range map[string]struct {
		main, change map[string]string
		gone         []string
		ran          []string
		host         []string
	}{
		"a test file": {change: map[string]string{"a/x_test.go": test}, ran: []string{"a"}},
		"a test file of a row": {
			change: map[string]string{"b/x_test.go": oneTest("b", "TestB2")},
			ran:    []string{"b"}, host: []string{"the tests of b that need a network"},
		},
		"a test file that another package reads": {
			main:   map[string]string{"docs/reference/testing.md": read},
			change: map[string]string{"a/x_test.go": test}, ran: []string{"a", "d"},
		},
		"a test file and a code file": {
			change: map[string]string{"a/x_test.go": test, "a/a.go": lib("a") + "\nfunc H() {}\n"},
			ran:    []string{"a", "b", "c"},
		},
		"a test file that is gone": {gone: []string{"a/x_test.go"}, ran: []string{"a"}},
		"the last file of a package": {
			change: map[string]string{"c/x_test.go": oneTest("c", "TestC2", "a")},
			// d is gone, so the result does not name it as left out.
			gone: []string{"d"}, ran: []string{"c", "d"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTableHarness(t)
			if c.main != nil {
				h.commit("main", c.main)
			}
			res := h.check(t, h.change(t, c.change, c.gone...), false)
			if res.Covers == nil || res.Covers.Whole {
				t.Fatalf("covers %+v", res.Covers)
			}
			if got := ran(t, res); !slices.Equal(got, c.ran) || !slices.Equal(res.Covers.Host, append([]string{}, c.host...)) {
				t.Errorf("ran %v, by hand %q: want %v, %q", got, res.Covers.Host, c.ran, c.host)
			}
		})
	}
}

// What main got after the branch left it is no part of the change.
func TestAChangeIsMeasuredFromTheMergeBase(t *testing.T) {
	h := newTableHarness(t)
	id := h.change(t, map[string]string{"docs/note.md": "new\n"})
	h.commit("main", map[string]string{"b/b.go": lib("b", "a") + "\nfunc H() {}\n"})
	res := h.check(t, id, false)
	if res.Covers == nil || res.Covers.Whole || !slices.Equal(res.Covers.Rows, []string{"Documents"}) || !slices.Equal(ran(t, res), []string{"d"}) {
		t.Errorf("covers %+v, want the row Documents alone", res.Covers)
	}
}

// A run of a part for Go code has gofmt and go vet.
func TestARunOfAPartForGoCodeHasGofmtAndVet(t *testing.T) {
	h := newTableHarness(t)
	id := h.change(t, map[string]string{"a/a.go": "package a\n\nfunc  F() {}\n"})
	res := h.check(t, id, false)
	out, err := h.g.log(t.Context(), commitInput{Commit: id})
	if res.Covers == nil || res.Covers.Whole || res.Result != failed || err != nil || !strings.Contains(out.Log, "== gofmt") || !strings.Contains(out.Log, "== vet") {
		t.Errorf("%+v, %+v, %v\n%s", res, res.Covers, err, out.Log)
	}
}

// A test that the choice left out is in no count, and the count of the runs of
// a flaky test counts only runs that had it.
func TestARunOfAPartCountsItsOwnTestsAlone(t *testing.T) {
	h := newTableHarness(t)
	h.unmark("fTestFlaky")
	h.check(t, h.git("rev-parse", "main"), false)
	res := h.check(t, h.change(t, map[string]string{"docs/note.md": "new\n"}), false)
	if res.Result != passed || res.Passed != 1 || res.NotRun != 0 {
		t.Errorf("the result: %+v", res)
	}
	if flakes, _ := h.g.flakes(t.Context(), none{}); len(flakes.Flakes) != 1 || flakes.Flakes[0].Runs != 1 {
		t.Errorf("Flakes: %+v", flakes)
	}
}

// A row with a pattern runs the tests that it names, and no other of the
// package. A pattern that names no test runs the package whole.
func TestARowWithAPatternRunsTheTestsThatItNames(t *testing.T) {
	for pattern, want := range map[string]int{"`./a:^TestA$`": 1, "`./a:^TestNone`": 6} {
		h := newTableHarness(t)
		h.commit("main", map[string]string{"docs/reference/testing.md": strings.Replace(table, "`./a:^TestA`", pattern, 1)})
		res := h.check(t, h.change(t, map[string]string{"tether/x.rs": "x"}), false)
		if res.Result != passed || res.Passed != want || !slices.Equal(ran(t, res), []string{"a"}) {
			t.Errorf("%s: %+v, %+v", pattern, res, res.Covers)
		}
	}
}

func TestFullRunsEverything(t *testing.T) {
	h := newTableHarness(t)
	id := h.change(t, map[string]string{"docs/note.md": "new\n"})
	full := func() Result {
		t.Helper()
		res, err := h.g.check(t.Context(), checkInput{Commit: id, Full: true})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	part := h.check(t, id, false)
	if h.check(t, id, false); h.tasks.started() != 1 || part.Covers.Whole {
		t.Fatalf("a kept part ran again, or was whole: %d tasks, %+v", h.tasks.started(), part.Covers)
	}
	whole := full()
	if h.tasks.started() != 2 || !whole.Covers.Whole || len(whole.Covers.LeftOut) != 0 || !slices.Equal(whole.Covers.Rows, []string{"Documents"}) {
		t.Fatalf("full: %d tasks, %+v", h.tasks.started(), whole.Covers)
	}
	full()
	if res := h.check(t, id, false); h.tasks.started() != 2 || !res.Covers.Whole {
		t.Errorf("a kept whole result ran again: %d tasks, %+v", h.tasks.started(), res.Covers)
	}
}

// A call with full does not get the part that a run under way will give.
func TestFullJoinsNoRunOfAPart(t *testing.T) {
	h := newTableHarness(t)
	h.tasks.hold = make(chan struct{})
	id := h.change(t, map[string]string{"docs/note.md": "new\n"})
	var all sync.WaitGroup
	var part, whole Result
	all.Go(func() { part = h.check(t, id, false) })
	await(t, "task", func() bool { return h.tasks.started() == 1 })
	all.Go(func() {
		var err error
		if whole, err = h.g.check(t.Context(), checkInput{Commit: id, Full: true}); err != nil {
			t.Error(err)
		}
	})
	await(t, "queue", func() bool { l, _ := h.g.list(t.Context(), none{}); return len(l.Waiting) == 1 })
	close(h.tasks.hold)
	all.Wait()
	if part.Covers == nil || part.Covers.Whole || whole.Covers == nil || !whole.Covers.Whole {
		t.Errorf("part %+v, whole %+v", part.Covers, whole.Covers)
	}
}

// A documents run builds no Rust program and runs neither gofmt nor go vet. A
// run that needs a program builds that one alone.
func TestARunBuildsWhatItsTestsNeed(t *testing.T) {
	cargo := standinCargo(t)
	h := newTableHarness(t)
	h.commit("main", merge(crate("tether", "sealab-tether", "x"), crate("bridge", "sealab-bridge", "x")))
	calls := func() string {
		data, _ := os.ReadFile(filepath.Join(cargo, "calls"))
		os.Remove(filepath.Join(cargo, "calls"))
		return string(data)
	}
	id := h.change(t, map[string]string{"docs/note.md": "new\n"})
	res := h.check(t, id, false)
	out, _ := h.g.log(t.Context(), commitInput{Commit: id})
	if got := calls(); got != "" || res.Result != passed || strings.Contains(out.Log, "== gofmt") || strings.Contains(out.Log, "== vet") || h.tasks.started() != 1 {
		t.Errorf("documents: cargo %q, %d tasks, %+v\n%s", got, h.tasks.started(), res, out.Log)
	}
	id = h.change(t, map[string]string{"tether/src/main.rs": "fn main() {}\n"})
	res = h.check(t, id, false)
	out, _ = h.g.log(t.Context(), commitInput{Commit: id})
	if got := calls(); !strings.Contains(got, "/tether build") || strings.Contains(got, "bridge") || res.Result != passed || strings.Contains(out.Log, "== vet") {
		t.Errorf("tether: cargo %q, %+v\n%s", got, res, out.Log)
	}
}

// The machine boots only when a chosen test skipped in the suite.
func TestTheMachineBootsOnlyForASkippedTest(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.commit("main", tableModule())
	// The stand-in of the driver notes the boot.
	h.driver(t, strings.Replace(standinDriver, "def start(self):\n        pass", "def start(self):\n        note(\"boot\")", 1))
	res := h.check(t, h.change(t, map[string]string{"docs/note.md": "new\n"}), false)
	if res.Result != passed || res.Machine != noSkip || h.booted() {
		t.Errorf("a documents run booted the machine: %+v", res)
	}
	res = h.check(t, h.git("rev-parse", "main"), false)
	if res.Result != passed || res.Machine != machineRan || !h.booted() {
		t.Errorf("a whole run booted no machine: %+v", res)
	}
}

// booted says whether the machine of the last run booted.
func (h *harness) booted() bool {
	files, _ := filepath.Glob(filepath.Join(h.cfg.VM, "*", "commands"))
	return slices.ContainsFunc(files, func(f string) bool {
		data, _ := os.ReadFile(f)
		return strings.Contains(string(data), "boot\n")
	})
}

// A gate reads the state that the gate before it wrote: its line, its results
// and its flakes. A result with no covers is of the whole suite.
func TestAGateReadsTheStateOfTheGateBeforeIt(t *testing.T) {
	h := newTableHarness(t)
	h.stop()
	id := h.change(t, map[string]string{"docs/note.md": "new\n"})
	waits := h.git("rev-parse", "main")
	old := `{"queue":[{"commit":"` + waits + `"}],` +
		`"results":[{"commit":"` + id + `","result":"passed","passed":7,"failed":0,"not_run":0,"machine":"ran","seconds":900,"failures":[],"flaky":[]}],` +
		`"flakes":[{"package":"example.test/m/f","test":"TestFlaky","flaked":1,"runs":3,"last":"2026-12-30T10:00:00Z","at":[],"commits":[],"said":"x"}],` +
		`"logs":[]}`
	put(t, filepath.Join(h.cfg.State, "state.json"), old)
	h.start(t)
	res, err := h.g.check(t.Context(), checkInput{Commit: id, Full: true})
	if err != nil || res.Passed != 7 || res.Covers == nil || !res.Covers.Whole || !slices.Equal(res.Covers.Host, []string{hostUnknown}) {
		t.Errorf("the kept result: %+v, %v", res, err)
	}
	if res = h.check(t, waits, false); res.Result != passed {
		t.Errorf("the line: %+v", res)
	}
	if flakes, _ := h.g.flakes(t.Context(), none{}); len(flakes.Flakes) != 1 || flakes.Flakes[0].Runs != 4 {
		t.Errorf("Flakes: %+v", flakes)
	}
}

// itemList is a list of items for the gate, and gives what it holds.
func itemList(t *testing.T, linker *connecttest.Linker) func() string {
	t.Helper()
	items, err := itemservice.New("ci", t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	inner := items.Handler()
	linker.Discovery(`{"services":[{"service":"/items/ci","protocol":"`+itemservice.Protocol+`"}]}`, nil)
	linker.Serve("/items/ci", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/ci" + r.URL.Path
		r.Header.Set(service.ScopeHeader, "/")
		inner.ServeHTTP(w, r)
	}))
	return func() string {
		return servicetest.Serve(inner, "/", "POST", "/ci/List", "{}").Body.String()
	}
}

// The gate runs the whole suite on a main that moved. When it fails, it files
// an item that says which tests the runs since the last whole one left out,
// and it closes the item with the next whole run of main that passes.
func TestTheGateRunsMainWholeOnceADay(t *testing.T) {
	h := newTableHarness(t)
	h.stop()
	items := itemList(t, h.linker)
	h.cfg.Daily = 200 * time.Millisecond
	h.start(t)
	first := h.git("rev-parse", "main")
	await(t, "whole run of main", func() bool { r, ok := h.kept(first); return ok && r.Covers.Whole })
	// A run of a part leaves a out, and main moves with a test of a that fails.
	h.stop()
	h.check0(t, h.change(t, map[string]string{"docs/note.md": "new\n"}))
	h.commit("main", map[string]string{"a/fail_test.go": "package a\n\nimport \"testing\"\n\nfunc TestBad(t *testing.T) { t.Error(\"bad\") }\n"})
	h.start(t)
	await(t, "item", func() bool { return strings.Contains(items(), "main-fails") })
	if got := items(); !strings.Contains(got, `"for":"sealab"`) || !strings.Contains(got, "example.test/m/a TestBad: left out by 1 of 1 runs") {
		t.Errorf("the item: %s", got)
	}
	h.commit("main", map[string]string{"a/fail_test.go": oneTest("a", "TestBad")})
	await(t, "close", func() bool { return !strings.Contains(items(), "main-fails") })
}

// Only the run of the day has -race. Its item of a main that fails stays when a
// run of the same main without -race passes.
func TestOnlyTheRunOfTheDayHasRace(t *testing.T) {
	h := newTableHarness(t)
	h.stop()
	items := itemList(t, h.linker)
	h.commit("main", map[string]string{
		"a/race_test.go": "//go:build race\n\npackage a\n\nimport \"testing\"\n\nfunc TestRace(t *testing.T) { t.Error(\"with -race\") }\n",
	})
	main := h.git("rev-parse", "main")
	id := h.change(t, map[string]string{"a/a.go": "package a\n\n// A change.\n"})
	daily := h.cfg.Daily
	h.cfg.Daily = 0
	h.start(t)
	for _, commit := range []string{id, main} {
		if res := h.check(t, commit, false); res.Result != passed || res.Covers.Race {
			t.Errorf("a run that somebody asked for: %+v, %+v", res, res.Covers)
		}
	}
	h.stop()
	h.cfg.Daily = cmp.Or(daily, time.Hour)
	h.start(t)
	await(t, "the run of the day", func() bool { r, _ := h.kept(main); return r.Result == failed && r.Covers.Race })
	await(t, "item", func() bool { return strings.Contains(items(), "main-fails") })
	if res := h.check(t, main, true); res.Result != passed || res.Covers.Race {
		t.Errorf("a run of main again: %+v, %+v", res, res.Covers)
	}
	// The gate writes its items before it takes the next run.
	h.check(t, id, true)
	if got := items(); !strings.Contains(got, "TestRace") {
		t.Errorf("a run with no -race closed the item: %s", got)
	}
}

// A run that somebody asked for goes before the run of the day.
func TestARunThatWasAskedForGoesFirst(t *testing.T) {
	h := newTableHarness(t)
	h.stop()
	id := h.change(t, map[string]string{"docs/note.md": "new\n"})
	if _, _, err := h.g.join(checkInput{Commit: id}); err != nil {
		t.Fatal(err)
	}
	h.cfg.Daily = time.Hour
	h.start(t)
	main := h.git("rev-parse", "main")
	await(t, "run of main", func() bool { _, ok := h.kept(main); return ok })
	if !slices.Equal(h.tasks.order, []string{id, main}) {
		t.Errorf("the tasks: %v", h.tasks.order)
	}
}

// daily says whether a gate whose last whole run of main was of commit, age
// ago, asks for another one. The worker of h has ended.
func (h *harness) daily(t *testing.T, commit string, age time.Duration) bool {
	t.Helper()
	h.g.cfg.Daily = time.Hour
	h.g.st.Whole = whole{commit, time.Now().Add(-age)}
	return h.g.lane(true).daily(t.Context())
}

func TestAMainThatDidNotMoveGetsNoSecondRun(t *testing.T) {
	h := newTableHarness(t)
	h.stop()
	if h.daily(t, h.git("rev-parse", "main"), 2*time.Hour) {
		t.Error("the gate asks for a second run of main")
	}
}

func TestAMainThatMovedWithinTheDayGetsNoRunYet(t *testing.T) {
	h := newTableHarness(t)
	h.stop()
	last := h.git("rev-parse", "main")
	h.commit("main", map[string]string{"docs/note.md": "new\n"})
	if h.daily(t, last, time.Minute) {
		t.Error("the gate asks for a run within the day")
	}
	// The same main gets its run when the day is over.
	if !h.daily(t, last, 2*time.Hour) {
		t.Error("the gate asks for no run after the day")
	}
}

// kept is the result that the gate keeps of the commit.
func (h *harness) kept(commit string) (Result, bool) {
	h.g.mu.Lock()
	defer h.g.mu.Unlock()
	return h.g.result(commit)
}

// check0 runs the commit with a worker of its own, while h has none.
func (h *harness) check0(t *testing.T, commit string) {
	t.Helper()
	daily := h.cfg.Daily
	h.cfg.Daily = 0
	h.start(t)
	h.check(t, commit, false)
	h.stop()
	h.cfg.Daily = daily
}

// A word cargo: of a row runs the Rust tests of one crate, also of a program
// that no package of the run needs, and covers names the crate that it left
// out.
func TestARowRunsTheRustTestsOfItsCrate(t *testing.T) {
	cargo := standinCargo(t)
	h := newTableHarness(t)
	rows := strings.Replace(table, "| All else", "| Bridge | `bridge/` | `cargo:bridge` | |\n| All else", 1)
	h.commit("main", merge(crate("tether", "sealab-tether", "x"), crate("bridge", "sealab-bridge", "x"), map[string]string{"docs/reference/testing.md": rows}))
	res := h.check(t, h.change(t, map[string]string{"bridge/src/main.rs": "fn main() {}\n", "docs/note.md": "new\n"}), false)
	tests := calls(t, cargo, "test")
	if res.Result != passed || res.Covers.Whole || len(tests) != 1 || !strings.Contains(tests[0], "/bridge test ") ||
		online(t, cargo) != 1 || len(calls(t, cargo, "build")) != 0 {
		t.Errorf("%+v, tests %q, %d fetches", res.Covers, tests, online(t, cargo))
	}
	if !slices.Contains(res.Covers.LeftOut, "sealab-tether") || slices.Contains(res.Covers.LeftOut, "sealab-bridge") {
		t.Errorf("left out: %q", res.Covers.LeftOut)
	}
}

// A change of a crate runs its Rust tests by the table of the repository, and a
// change of a Cargo file runs those of both.
func TestTheRowsOfTheCratesRunTheirRustTests(t *testing.T) {
	text, err := os.ReadFile(filepath.Join("../..", tableFile))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseTable(string(text))
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string][]string{
		"tether/src/main.rs": {"tether"},
		"bridge/src/main.rs": {"bridge"},
		"tether/Cargo.lock":  {"bridge", "tether"},
		"bridge/Cargo.toml":  {"bridge", "tether"},
	} {
		picked, _ := pick(rows, file)
		var got []string
		for _, r := range picked {
			for _, run := range r.runs {
				if run.dir == cargoWord {
					got = append(got, run.pattern)
				}
			}
		}
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
}

// A word cargo: names the directory of a program.
func TestACargoWordOfNoProgramDoesNotParse(t *testing.T) {
	_, err := parseTable(strings.Replace(table, "`./a:^TestA`", "`cargo:nope`", 1))
	if err == nil || !strings.Contains(err.Error(), `"cargo:nope" is no crate`) {
		t.Errorf("%v", err)
	}
}
