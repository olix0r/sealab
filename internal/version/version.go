// Package version says which build a binary is. The command prints it, and the
// Linker and the Runner answer it.
package version

import (
	"cmp"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// The linker sets these with -X, for a build of Nix (nix/packages.nix), which
// has no directory of a VCS for Go to read. BuildBy names what made the
// binary: a release sets BuildBy and no other (release/build), and a build that sets none
// is one of "go". They are variables of type string
// with no value, because -X can set no other. The linker drops a -X that names
// no variable and says nothing, so a move or a new name changes
// nix/packages.nix and release/build too.
var BuildVersion, BuildCommit, BuildDate, BuildBy string

// Build says which build a binary is. An empty Version, Commit or Date is a
// value that the build does not hold.
type Build struct {
	Version  string `json:"version,omitempty" jsonschema:"The version of the binary. Absent when the build does not hold it."`
	Commit   string `json:"commit,omitempty" jsonschema:"The commit of the tree of the build. Absent when the build does not hold it."`
	Date     string `json:"date,omitempty" jsonschema:"The date of the commit. Absent when the build does not hold it."`
	Modified bool   `json:"modified" jsonschema:"true when the tree of the build had changes that no commit holds."`
	Platform string `json:"platform" jsonschema:"The operating system and the architecture of the binary, such as linux/amd64."`
	BuiltBy  string `json:"built_by" jsonschema:"What made the binary: nix for a build of Nix, release for a release of sealab, go for each other build. A later sealab can have more words."`
}

// Current returns the build of this binary.
func Current() Build {
	info, _ := debug.ReadBuildInfo()
	return Of(info, BuildVersion, BuildCommit, BuildDate, BuildBy)
}

// Of takes the version, the commit and the date from the linker, and else from
// Go's information, which may be nil. builtBy is that of the linker. A commit of the linker ends with -dirty when its tree had
// changes, as the dirtyRev of a flake does.
func Of(info *debug.BuildInfo, version, commit, date, builtBy string) Build {
	var revision, time string
	var modified bool
	if info != nil {
		// Go gives "(devel)" for a version that it does not know.
		if version == "" && info.Main.Version != "(devel)" {
			version = info.Main.Version
		}
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				revision = s.Value
			case "vcs.time":
				time = s.Value
			case "vcs.modified":
				modified = s.Value == "true"
			}
		}
	}
	// The changes are those of the tree of the commit that is printed.
	if commit != "" {
		commit, modified = strings.CutSuffix(commit, "-dirty")
	}
	return Build{Version: version, Commit: cmp.Or(commit, revision), Date: cmp.Or(date, time), Modified: modified,
		Platform: runtime.GOOS + "/" + runtime.GOARCH, BuiltBy: cmp.Or(builtBy, "go")}
}

// Text is the five lines of "sealab version".
func (b Build) Text() string {
	commit := cmp.Or(b.Commit, "unknown")
	if b.Modified {
		commit += " with changes"
	}
	return fmt.Sprintf("version   %s\ncommit    %s\ndate      %s\nplatform  %s\nbuilt by  %s\n",
		cmp.Or(b.Version, "unknown"), commit, cmp.Or(b.Date, "unknown"), b.Platform, b.BuiltBy)
}
