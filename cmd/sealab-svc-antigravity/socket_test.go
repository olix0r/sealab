package main

import (
	"encoding/json"
	"os"
	"testing"
)

// TestMain lets a test run the command in a process of its own, as the
// image's entry point does: SEALAB_TEST_MAIN holds the arguments as JSON.
func TestMain(m *testing.M) {
	if args := os.Getenv("SEALAB_TEST_MAIN"); args != "" {
		var argv []string
		if err := json.Unmarshal([]byte(args), &argv); err != nil {
			os.Exit(99)
		}
		os.Exit(run(argv, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}
