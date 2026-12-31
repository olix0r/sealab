package install

import (
	"slices"
	"strings"
	"testing"
)

// said reports whether a step of the install holds part.
func (f *fake) said(part string) bool {
	return slices.ContainsFunc(f.steps, func(s string) bool { return strings.Contains(s, part) })
}

// The Runner's unit names runsc when the PATH of the host holds one, and the
// install says so. With none, the unit has no such option, and the install
// says that too. A second install with runsc writes the option into the unit
// of an install without it. An install that changes no unit says it again.
func TestTheUnitNamesRunscWhenTheHostHasIt(t *testing.T) {
	f := newFake(t)
	f.must(Options{})
	if unit := f.read("sealab-runner"); strings.Contains(unit, "--sealab-runsc") || !strings.Contains(unit, " --sealab-image ") {
		t.Errorf("with no runsc the Runner's unit is:\n%s", unit)
	}
	if !f.said("the PATH holds no runsc") || f.said("--sealab-runsc /") {
		t.Errorf("with no runsc the install says %q", f.steps)
	}

	f.steps = nil
	f.must(Options{})
	if !f.said("the PATH holds no runsc") {
		t.Errorf("a second install with no runsc says %q", f.steps)
	}

	f.steps = nil
	f.h.Runsc = "/usr/local/bin/runsc"
	f.must(Options{})
	if unit := f.read("sealab-runner"); !strings.Contains(unit, " --sealab-runsc /usr/local/bin/runsc\n") {
		t.Errorf("with runsc the Runner's unit is:\n%s", unit)
	}
	if !f.said("--sealab-runsc /usr/local/bin/runsc") || f.said("the PATH holds no runsc") {
		t.Errorf("with runsc the install says %q", f.steps)
	}

	f.steps = nil
	f.must(Options{})
	if !f.said("--sealab-runsc /usr/local/bin/runsc") {
		t.Errorf("a second install with runsc says %q", f.steps)
	}
}

// A path of runsc that the Runner does not take stays out of the unit, and the
// install says why.
func TestTheUnitDoesNotNameAPathOfRunscThatTheRunnerRefuses(t *testing.T) {
	f := newFake(t)
	f.h.Runsc = "/opt/my programs/runsc"
	f.must(Options{})
	if unit := f.read("sealab-runner"); strings.Contains(unit, "--sealab-runsc") {
		t.Errorf("the Runner's unit is:\n%s", unit)
	}
	if !f.said("/opt/my programs/runsc") || !f.said("letters, digits") {
		t.Errorf("the install says %q", f.steps)
	}
}
