// Package sealab holds the files of the top of the repository that the binary
// carries. Go embeds no file from above its package, so this package stands
// where they do.
package sealab

import _ "embed"

// Changes is CHANGES.md, which "sealab skill changes" prints, and "sealab
// skill upgrade" in part. changes_test.go holds its form.
//
//go:embed CHANGES.md
var Changes string
