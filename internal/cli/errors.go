package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/printable"
)

// An error of the command line is one line, "sealab: CODE: MESSAGE". After a
// misuse, an empty line, "Usage:" and the usage of the command follow when
// the caller supplies it. With --json it is one JSON object on standard output,
// {"code":...,"message":...}, and standard error stays empty. The exit status
// is 1 when a call failed and 2 for a misuse of the command line.
// The lines of "linker --check" about the host have no code (check.go).

// cliError is an error of the command line, with its code and its exit
// status.
type cliError struct {
	code, msg string
	exit      int
	// unreached says that the socket gave no answer: the connection
	// failed or closed before an answer came.
	unreached bool
}

func (e *cliError) Error() string { return e.code + ": " + e.msg }

// usagef is a misuse of the command line: invalid_argument, exit status 2.
// In text mode, report appends the usage after a misuse when the caller
// supplies it.
func usagef(format string, a ...any) error {
	return &cliError{code: "invalid_argument", msg: fmt.Sprintf(format, a...), exit: 2}
}

// failf is a call that failed: exit status 1.
func failf(code, format string, a ...any) error {
	return &cliError{code: code, msg: fmt.Sprintf(format, a...), exit: 1}
}

// apiError is an error answer from a socket, in the shape of
// docs/realm-contract.md, "Errors".
type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

// isCode reports whether err is an error answer of a socket with code.
func isCode(err error, code string) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Code == code
}

// isUnreached reports whether err is a call that the socket did not answer,
// as when the Linker restarts.
func isUnreached(err error) bool {
	var ce *cliError
	return errors.As(err, &ce) && ce.unreached
}

// exitError ends the command with a status and prints nothing: the status of
// a task, or of a write to a closed pipe.
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// asCLIError returns err with the code and the exit status that report gives
// it.
func asCLIError(err error) cliError {
	var (
		ce *cliError
		ae *apiError
	)
	switch {
	case errors.As(err, &ce):
		return *ce
	case errors.As(err, &ae):
		return cliError{code: ae.Code, msg: ae.Message, exit: 1}
	}
	return cliError{code: "internal", msg: err.Error(), exit: 1}
}

// report prints err and returns the exit status: as one JSON object on
// stdout when asJSON, and else as lines on stderr. In text mode, report
// appends the usage after a misuse when the caller supplies it.
func report(err error, asJSON bool, usage string, stdout, stderr io.Writer) int {
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return 0
	}
	var xe *exitError
	if errors.As(err, &xe) {
		return xe.code
	}
	e := asCLIError(err)
	if asJSON {
		out := struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}{e.code, e.msg}
		b, _ := json.Marshal(out)
		fmt.Fprintf(stdout, "%s\n", b)
		return e.exit
	}
	// The code and the message can be the text of a server.
	e.code, e.msg = printable.Line(e.code), printable.Line(oneLine(e.msg))
	fmt.Fprintf(stderr, "sealab: %s: %s\n", e.code, e.msg)
	if e.exit == 2 && usage != "" {
		fmt.Fprint(stderr, "\nUsage:\n"+usage)
	}
	return e.exit
}

// quoteArgs writes args as a shell reads them.
func quoteArgs(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = printable.Quote(a)
	}
	return strings.Join(q, " ")
}
