package runner

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// tetherReference returns the reference of sealab-tether, which owns the forms
// that the Runner shares with it.
func tetherReference(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile("../../tether/docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// variableBlock returns the names that the block of constants of stdoutVariable
// in seat.go holds, each without its "=".
func variableBlock(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "seat.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		block, ok := decl.(*ast.GenDecl)
		if !ok || block.Tok != token.CONST || !slices.ContainsFunc(block.Specs, func(s ast.Spec) bool { return s.(*ast.ValueSpec).Names[0].Name == "stdoutVariable" }) {
			continue
		}
		var names []string
		for _, spec := range block.Specs {
			literal, ok := spec.(*ast.ValueSpec).Values[0].(*ast.BasicLit)
			if !ok {
				t.Fatalf("%s is no literal", spec.(*ast.ValueSpec).Names[0])
			}
			value, err := strconv.Unquote(literal.Value)
			name, found := strings.CutSuffix(value, "=")
			if err != nil || !found {
				t.Fatalf("%s is no name of a variable with its \"=\"", literal.Value)
			}
			names = append(names, name)
		}
		return names
	}
	t.Fatal("seat.go has no block of constants with stdoutVariable")
	return nil
}

func TestTheReferenceOfTheTetherHasTheVariablesOfTheRunnerAndNoOther(t *testing.T) {
	_, section, found := strings.Cut(tetherReference(t), "\n## What the seat does\n")
	if !found {
		t.Fatal(`the reference has no section "What the seat does"`)
	}
	section, _, _ = strings.Cut(section, "\n#")
	// The names in backticks in the first column.
	var table []string
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		parts := strings.Split(strings.Split(line, "|")[1], "`")
		for i := 1; i < len(parts); i += 2 {
			table = append(table, parts[i])
		}
	}
	block := variableBlock(t)
	slices.Sort(table)
	slices.Sort(block)
	if !slices.Equal(table, block) {
		t.Errorf("the table of the reference holds %q, and the block of seat.go %q", table, block)
	}
}

func TestTheReferenceOfTheTetherStatesTheBoundsOfTheRunner(t *testing.T) {
	text := tetherReference(t)
	for _, part := range []string{
		fmt.Sprintf("A bound is a whole number of bytes from %d to %d.", minKeep, maxKeep),
		fmt.Sprintf("printable ASCII of at most %d bytes", servedMost),
	} {
		if !strings.Contains(text, part) {
			t.Errorf("the reference lacks: %s", part)
		}
	}
}
