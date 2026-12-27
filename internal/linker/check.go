package linker

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// ErrNoCheck is in the error of a Check that cannot run, which says nothing of
// whether a Linker can start.
var ErrNoCheck = errors.New("cannot check")

// checkReads is the number of reads that must give one refusal, and
// checkPause the time between two.
const (
	checkReads = 3
	checkPause = 500 * time.Millisecond
)

// CheckConfig says what Check reads.
type CheckConfig struct {
	// StateDir and ServicesDir are the Linker's StateDir and the directory
	// of the host's services. Both are absolute paths, and either can be
	// absent.
	StateDir, ServicesDir string

	// pause replaces checkPause when it is not zero, and listed is
	// Linker.listed. Tests set them.
	pause  time.Duration
	listed func()
}

// Check returns the error with which a start of the Linker over what cfg names
// fails, or nil when it starts. It runs the code of the start that reads, and
// it writes nothing, makes no directory, opens no socket and asks no Runner.
// The error names no value of a variable, an attribute or an argument: a
// record that does not parse, whose decoder's error can quote one, is held and
// fails no start.
//
// It does not see what a start meets only after its reads: a Runner that does
// not list its tasks, a directory that cannot be made or changed, and a socket
// that cannot be bound.
//
// The Linker that runs writes meanwhile, and two records can be of two
// moments. So a refusal counts only when each of checkReads reads gives it.
// Do not take a lock or call the Linker in place of this: the check must not
// make the running Linker wait.
func Check(cfg CheckConfig) error {
	if cfg.pause == 0 {
		cfg.pause = checkPause
	}
	var first error
	for read := range checkReads {
		if read > 0 {
			time.Sleep(cfg.pause)
		}
		err := checkOnce(cfg)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, fs.ErrPermission):
			return fmt.Errorf("%w: %w", ErrNoCheck, err)
		case first == nil:
			first = err
		case err.Error() != first.Error():
			return fmt.Errorf("%w: two reads gave two refusals: %w; %w", ErrNoCheck, first, err)
		}
	}
	return first
}

// checkOnce is one read of Check. Its errors are those of New and of the
// command that makes a Linker, in their words.
func checkOnce(cfg CheckConfig) error {
	log := slog.New(slog.DiscardHandler)
	l := &Linker{state: cfg.StateDir, log: log, host: noHost{}, listed: cfg.listed}
	services, err := host.FindDir(cfg.ServicesDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// The unit of the Linker makes it before a start.
	case err != nil:
		return err
	default:
		// restoreRoot takes a listing that fails for no service.
		if _, err := services.Names(); errors.Is(err, fs.ErrPermission) {
			return err
		}
		l.host = HostDir(services, log)
	}
	if err := absState(cfg.StateDir); err != nil {
		return fmt.Errorf("linker: %w", err)
	}
	// A state directory that is not there holds no record: New makes it.
	if _, err := os.Stat(cfg.StateDir); !errors.Is(err, fs.ErrNotExist) {
		if _, _, err := l.readRecords(false); err != nil {
			return fmt.Errorf("linker: %w", err)
		}
	}
	if _, _, _, err := l.readRoot(); err != nil {
		return fmt.Errorf("linker: %w", err)
	}
	return nil
}
