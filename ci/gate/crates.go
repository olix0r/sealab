package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// program is a program of a commit that the tests run, with the directory of
// its crate and the variables that give a test its path.
type program struct {
	name, dir string
	variables []string
}

// No test reads SEALAB_BRIDGE_BIN: the tests of a bridge read
// SEALAB_TEST_BRIDGE.
var programs = []program{
	{"sealab-tether", "tether", []string{"SEALAB_TEST_TETHER", "SEALAB_TETHER_BIN"}},
	{"sealab-bridge", "bridge", []string{"SEALAB_BRIDGE_BIN", "SEALAB_TEST_BRIDGE"}},
}

// The files and the directories of the builds. The build directory is in the
// volume of the runs, beside the directory of a run, and stays between runs.
const (
	fetchFile = "fetch.json"
	targetDir = "target"
)

// maxTarget is the most bytes of the build directory at the start of a build. A
// larger one goes whole. A build of both programs from nothing takes about 580
// MiB.
const maxTarget = 4 << 30

// fetchLimit is the most time of one cargo fetch. A test sets a shorter one.
var fetchLimit = 10 * time.Minute

// fetchTries is the most fetches of a commit that meet fetchLimit.
const fetchTries = 3

// networkFault matches the cause that cargo gives for a registry that does not
// answer: an error of curl, or a status of its server.
var networkFault = regexp.MustCompile(`(?m)^\s*\[\d+\] |, got (5\d\d|429)\b`)

// registry matches the name that cargo gives a registry that it cannot update.
var registry = regexp.MustCompile("unable to update registry `([^`]*)`")

// warned matches the warning of cargo that crates.io does not answer. A cargo
// that the limit ends can have said no error yet.
var warned = regexp.MustCompile(`(?m)^warning: spurious network error .*(\[\d+\] .*\.crates\.io\b|, got (5\d\d|429)\b)`)

// cannotFinish are what cargo and rustc say when the realm has no memory,
// process or disk left, or lacks a crate that the fetch was to bring.
var cannotFinish = []string{"(signal: 9, SIGKILL", "(os error 11)", "(os error 28)", "but --offline was specified"}

// fetched is what the fetch writes for the gate and for the suite. At most one
// of Broken, Network and Late is set, and each ends the fetch.
type fetched struct {
	// Broken says why the fetch could not tell.
	Broken string `json:"broken,omitempty"`
	// Network is what cargo said of crates.io when it does not answer.
	Network string `json:"network,omitempty"`
	// Late says that cargo met fetchLimit, and named no such outage.
	Late string `json:"late,omitempty"`
	// Failed holds what cargo said of each program whose crates the commit
	// states wrong, by the name of the program.
	Failed map[string]string `json:"failed,omitempty"`
}

// manifest is the path of the manifest of the crate in dir of the source src,
// and whether the source has one.
func manifest(src, dir string) (string, bool) {
	path := filepath.Join(src, dir, "Cargo.toml")
	_, err := os.Stat(path)
	return path, err == nil
}

// cause is what cargo said from its first error on.
func cause(stderr []byte) string {
	if text, ok := from(string(stderr), "error"); ok {
		return text
	}
	return tail(string(stderr))
}

func unfinished(said string) bool {
	return slices.ContainsFunc(cannotFinish, func(s string) bool { return strings.Contains(said, s) })
}

// noAnswer says whether said is of crates.io when it does not answer. The
// tether reaches no other registry, so a wait for one has no end.
func noAnswer(said string) bool {
	m := registry.FindStringSubmatch(said)
	return networkFault.MatchString(said) && (m == nil || m[1] == "crates-io")
}

// fetch brings the crates of the source in dir to CARGO_HOME. It runs no code of
// the commit: cargo reads .cargo/config.toml, which can name programs to run,
// from the directory in which it starts and from those above, and not from that
// of the manifest. So it starts at the root.
func fetch(ctx context.Context, dir string) fetched {
	out := fetched{Failed: map[string]string{}}
	c, err := readChoice(dir)
	if err != nil {
		return fetched{Broken: err.Error()}
	}
	for _, p := range programs {
		path, ok := manifest(filepath.Join(dir, srcDir), p.dir)
		if !ok || !c.builds(p) {
			continue
		}
		limited, cancel := context.WithTimeout(ctx, fetchLimit)
		s := &suite{ctx: limited}
		args := []string{"cargo", "fetch", "--locked", "--manifest-path", path}
		// With the crates there, cargo needs no registry.
		d, err := s.command("/", nil, append(args, "--offline")...)
		if err == nil && d.code != 0 {
			d, err = s.command("/", nil, args...)
		}
		late := limited.Err() != nil
		cancel()
		switch said := cause(d.stderr); {
		case late && (noAnswer(said) || warned.Match(d.stderr)):
			return fetched{Network: said}
		case late:
			return fetched{Late: fmt.Sprintf("cargo fetch of %s has no end in %v", p.name, fetchLimit)}
		case err != nil:
			return fetched{Broken: fmt.Sprintf("cargo fetch of %s: %v", p.name, err)}
		case d.code == 0:
		case d.code < 0 || unfinished(said):
			return fetched{Broken: fmt.Sprintf("cargo fetch of %s: exit %d: %s", p.name, d.code, said)}
		case noAnswer(said):
			return fetched{Network: said}
		default:
			out.Failed[p.name] = said
		}
	}
	return out
}

// size is the bytes of the files below dir.
func size(dir string) (n int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// build builds each program of the source, and gives each command that follows
// the path of those that it built. failed holds the programs whose crates the
// fetch could not bring. An error says that a build could not tell.
func (s *suite) build(failed map[string]string) error {
	target := filepath.Join(filepath.Dir(s.dir), targetDir)
	if size(target) > maxTarget {
		if err := removeAll(target); err != nil {
			return err
		}
	}
	for _, p := range programs {
		if _, ok := manifest(s.src, p.dir); !ok || !s.choice.builds(p) {
			continue
		}
		text, ok := failed[p.name]
		if ok {
			s.section("fetch "+p.name, text)
		} else {
			// The program of an earlier commit must not stand for one that
			// this build does not make.
			bin := filepath.Join(target, "release", p.name)
			if err := os.Remove(bin); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			d, err := s.command(filepath.Join(s.src, p.dir), []string{"CARGO_TARGET_DIR=" + target},
				"cargo", "build", "--release", "--locked", "--offline")
			if err != nil {
				return fmt.Errorf("cargo build of %s: %v", p.name, err)
			}
			s.section(fmt.Sprintf("build %s: exit %d, %d s", p.name, d.code, d.seconds), string(d.out)+string(d.stderr))
			_, missing := os.Stat(bin)
			switch said := cause(d.stderr); {
			case d.code < 0 || d.code != 0 && unfinished(said):
				return fmt.Errorf("cargo build of %s: exit %d: %s", p.name, d.code, said)
			case d.code != 0:
				text = said
			case missing != nil:
				text = fmt.Sprintf("cargo build made no release/%s", p.name)
			default:
				for _, v := range p.variables {
					s.env = append(s.env, v+"="+bin)
				}
				if s.offers != nil {
					if err := s.offers.program(bin, p.name, p.variables); err != nil {
						return err
					}
				}
				continue
			}
		}
		s.rep.Failures = append(s.rep.Failures, failure{testName: testName{"", p.name}, Text: text})
	}
	return nil
}
