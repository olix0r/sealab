package secrets

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var testKey = bytes.Repeat([]byte{7}, 32)

func open(t *testing.T) *Store {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "secrets"))
	if err := s.Init(testKey, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	return s
}

func set(t *testing.T, s *Store, name, value string) {
	t.Helper()
	if err := s.Set(name, []byte(value)); err != nil {
		t.Fatalf("set %s: %v", name, err)
	}
}

// files returns the content of each file below the store.
func files(t *testing.T, s *Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(s.dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(s.dir, p)
			out[rel] = string(data)
		}
		return nil
	})
	return out
}

func TestAValueIsEncryptedAndReadsBack(t *testing.T) {
	s := open(t)
	set(t, s, "sealab/git/main", "made-up-value-77")
	got, err := s.Read("sealab/git/main")
	if err != nil || len(got) != 1 || got[0].Path != "" || string(got[0].Value) != "made-up-value-77" {
		t.Fatalf("read %v %v", got, err)
	}
	for name, data := range files(t, s) {
		if strings.Contains(data, "made-up-value") || bytes.Contains([]byte(data), testKey) {
			t.Fatalf("%s holds the value or the key in clear text", name)
		}
	}
}

func TestADirectoryReadsAsItsFiles(t *testing.T) {
	s := open(t)
	set(t, s, "sealab/git/main", "a")
	set(t, s, "sealab/git/dev", "b")
	set(t, s, "sealab/git/more/deep", "c")
	got, err := s.Read("sealab/git")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range got {
		paths = append(paths, f.Path+"="+string(f.Value))
	}
	if want := []string{"dev=b", "main=a", "more/deep=c"}; !slices.Equal(paths, want) {
		t.Fatalf("read %v, want %v", paths, want)
	}
	names, err := s.List()
	if want := []string{"sealab/git/dev", "sealab/git/main", "sealab/git/more/deep"}; err != nil || !slices.Equal(names, want) {
		t.Fatalf("list %v %v", names, err)
	}
}

func TestANameIsASecretOrADirectory(t *testing.T) {
	s := open(t)
	set(t, s, "a/b", "1")
	if err := s.Set("a", []byte("2")); !errors.Is(err, ErrConflict) {
		t.Fatalf("set of a directory: %v", err)
	}
	if err := s.Set("a/b/c", []byte("2")); !errors.Is(err, ErrConflict) {
		t.Fatalf("set below a secret: %v", err)
	}
	if err := s.Remove("a"); !errors.Is(err, ErrConflict) {
		t.Fatalf("remove of a directory: %v", err)
	}
	if err := s.Remove("a/b"); err != nil {
		t.Fatal(err)
	}
	// The directory goes with its last secret.
	set(t, s, "a", "2")
	if err := s.Remove("a/x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove of what is not there: %v", err)
	}
}

func TestAFileThatIsMovedToAnotherNameDoesNotOpen(t *testing.T) {
	s := open(t)
	set(t, s, "a", "one")
	set(t, s, "b", "two")
	if err := os.Rename(filepath.Join(s.dir, "values", "a"), filepath.Join(s.dir, "values", "b")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Read("b"); !errors.Is(err, ErrDamaged) {
		t.Fatalf("read %v %v, want damaged", got, err)
	}
	if _, err := s.Read("a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read of a: %v", err)
	}
}

func TestNamesThatAreNoNames(t *testing.T) {
	s := open(t)
	for _, name := range []string{"", "/a", "a/", "a//b", ".", "..", "a/..", ".a", "a/.b", "a b", "a\x00", strings.Repeat("a", 65), strings.Repeat("a/", 8) + "a"} {
		if err := s.Set(name, []byte("v")); !errors.Is(err, ErrName) {
			t.Errorf("set %q: %v", name, err)
		}
		if _, err := s.Read(name); !errors.Is(err, ErrName) {
			t.Errorf("read %q: %v", name, err)
		}
	}
	set(t, s, "A-1_b.c/"+strings.Repeat("a", 64), "v")
}

func TestTheLimits(t *testing.T) {
	s := open(t)
	if err := s.Set("big", make([]byte, MaxValue+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a value above the limit: %v", err)
	}
	if err := s.Set("empty", nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("an empty value: %v", err)
	}
	set(t, s, "big", strings.Repeat("x", MaxValue))
	for i := range MaxFiles {
		set(t, s, fmt.Sprintf("many/f%02d", i), "v")
	}
	if got, err := s.Read("many"); err != nil || len(got) != MaxFiles {
		t.Fatalf("%d files: %v", len(got), err)
	}
	set(t, s, "many/one-more", "v")
	if _, err := s.Read("many"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a directory above the limit of files: %v", err)
	}
	for i := range MaxBytes/MaxValue + 1 {
		set(t, s, "wide/"+string(rune('a'+i)), strings.Repeat("x", MaxValue))
	}
	if _, err := s.Read("wide"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a directory above the limit of bytes: %v", err)
	}
}

// The cost of a write of a value of MaxValue bytes, and of its removal, does not
// grow with the number of secrets beside it.
func TestTheCostOfAWriteDoesNotGrowWithTheStore(t *testing.T) {
	value := make([]byte, MaxValue)
	// costs returns the median cost of each in a directory of n secrets.
	costs := func(n int) (setCost, removeCost time.Duration) {
		s := open(t)
		set(t, s, "many/kept", "v")
		// No write reads the other secrets, so plain files stand in for
		// them, without the syncs of Set.
		for i := range n {
			if err := os.WriteFile(filepath.Join(s.dir, "values", "many", fmt.Sprint("f", i)), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var sets, removes []time.Duration
		for range 21 {
			start := time.Now()
			if err := s.Set("many/new", value); err != nil {
				t.Fatal(err)
			}
			sets = append(sets, time.Since(start))
			start = time.Now()
			if err := s.Remove("many/new"); err != nil {
				t.Fatal(err)
			}
			removes = append(removes, time.Since(start))
		}
		slices.Sort(sets)
		slices.Sort(removes)
		return sets[len(sets)/2], removes[len(removes)/2]
	}
	smallSet, smallRemove := costs(100)
	largeSet, largeRemove := costs(20000)
	for what, c := range map[string][2]time.Duration{"set": {smallSet, largeSet}, "remove": {smallRemove, largeRemove}} {
		if c[1] > 5*c[0]+2*time.Millisecond {
			t.Errorf("%s costs %v beside 100 secrets and %v beside 20000", what, c[0], c[1])
		}
	}
}

// A directory that holds only what writes that ended half way left, more than
// one read of it gives, takes the value of a secret.
func TestADirectoryOfWritesThatEndedHalfWayTakesASecret(t *testing.T) {
	s := open(t)
	dir := filepath.Join(s.dir, "values", "a")
	if err := os.MkdirAll(filepath.Join(dir, "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(".new-", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set(t, s, "a", "v")
}

func TestAKeyThatDoesNotOpenAndAStoreThatIsDamaged(t *testing.T) {
	s := open(t)
	set(t, s, "a", "v")
	other := New(s.dir)
	if _, err := other.Read("a"); !errors.Is(err, ErrLocked) {
		t.Fatalf("read with no key: %v", err)
	}
	if names, err := other.List(); err != nil || !slices.Equal(names, []string{"a"}) {
		t.Fatalf("list with no key: %v %v", names, err)
	}
	if err := other.Set("b", []byte("v")); !errors.Is(err, ErrLocked) {
		t.Fatalf("set with no key: %v", err)
	}
	if err := other.Unlock(bytes.Repeat([]byte{8}, 32)); !errors.Is(err, ErrKey) {
		t.Fatalf("unlock with another key: %v", err)
	}
	if err := other.Unlock([]byte("short")); !errors.Is(err, ErrKey) {
		t.Fatalf("unlock with a short key: %v", err)
	}
	if other.Open() {
		t.Fatal("the store is open")
	}
	if err := other.Init(testKey, []byte("x")); !errors.Is(err, ErrExists) {
		t.Fatalf("init of a store that is there: %v", err)
	}
	if err := other.Unlock(testKey); err != nil || !other.Open() {
		t.Fatalf("unlock: %v", err)
	}
	if err := New(filepath.Join(t.TempDir(), "none")).Unlock(testKey); !errors.Is(err, ErrNoStore) {
		t.Fatalf("unlock of no store: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "values", "a"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Read("a"); !errors.Is(err, ErrDamaged) {
		t.Fatalf("read of a damaged file: %v", err)
	}
}

func TestTheRecoveryKeyOpensTheStore(t *testing.T) {
	s := open(t)
	if s.HasRecovery() {
		t.Fatal("a new store has a recovery key")
	}
	if _, err := s.RecoveryBlob(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("blob: %v", err)
	}
	first, err := s.NewRecovery()
	if err != nil || !s.HasRecovery() {
		t.Fatal(err)
	}
	second, err := s.NewRecovery()
	if err != nil || first == second {
		t.Fatalf("%v: two keys are one", err)
	}
	blob, err := s.RecoveryBlob()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Unwrap(blob, first); !errors.Is(err, ErrKey) {
		t.Fatalf("the replaced key: %v", err)
	}
	if _, err := Unwrap(blob, "nonsense"); !errors.Is(err, ErrKey) {
		t.Fatalf("nonsense: %v", err)
	}
	got, err := Unwrap(blob, " "+strings.ToLower(second)+"\n")
	if err != nil || !bytes.Equal(got, testKey) {
		t.Fatalf("unwrap: %v", err)
	}
	if err := s.Reseal(bytes.Repeat([]byte{8}, 32), []byte("new")); !errors.Is(err, ErrKey) {
		t.Fatalf("reseal with a key that does not open: %v", err)
	}
	other := New(s.dir)
	if err := other.Reseal(got, []byte("new-sealed")); err != nil || !other.Open() {
		t.Fatalf("reseal: %v", err)
	}
	if data, err := os.ReadFile(SealedPath(s.dir)); err != nil || string(data) != "new-sealed" {
		t.Fatalf("sealed: %q %v", data, err)
	}
}

func TestParseRef(t *testing.T) {
	for in, want := range map[string]string{"git": "git=git", "git=sealab/git": "git=sealab/git"} {
		if r, err := ParseRef(in); err != nil || r.String() != want {
			t.Errorf("%q: %v %v", in, r, err)
		}
	}
	for _, in := range []string{"", "a/b", "=a", "a=", "a/b=c", "..=a", ".a=a", "a=../b", "a=b=c"} {
		if r, err := ParseRef(in); err == nil {
			t.Errorf("%q: %v", in, r)
		}
	}
}

// Any part of a store makes a store: Init writes no new key over a store that
// lost its file check, which no key opens after that.
func TestAPartOfAStoreIsAStore(t *testing.T) {
	for _, part := range []string{"key", "recovery", filepath.Join("values", "sealab", "git")} {
		t.Run(part, func(t *testing.T) {
			s := New(filepath.Join(t.TempDir(), "secrets"))
			path := filepath.Join(s.dir, part)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("made-up"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := files(t, s)
			if made, err := s.Initialized(); err != nil || !made {
				t.Fatalf("initialized: %v %v", made, err)
			}
			if err := s.Init(testKey, []byte("new")); !errors.Is(err, ErrExists) {
				t.Errorf("init: %v", err)
			}
			for what, err := range map[string]error{"set": s.Set("b", []byte("v")), "unlock": s.Unlock(testKey)} {
				if !errors.Is(err, ErrNoCheck) {
					t.Errorf("%s: %v", what, err)
				}
			}
			if after := files(t, s); !maps.Equal(before, after) {
				t.Errorf("the files are %q, and were %q", after, before)
			}
		})
	}
	// What a write that ended half way leaves is no part of a store.
	s := New(filepath.Join(t.TempDir(), "secrets"))
	if err := os.MkdirAll(filepath.Join(s.dir, "values", "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(s.dir, "values", "a", ".new-1"), []byte("x"), 0o600)
	if made, err := s.Initialized(); err != nil || made {
		t.Errorf("an empty store: %v %v", made, err)
	}
}
