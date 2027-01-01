package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Uninstall stops and removes the units that Install wrote, or only says the
// steps in a dry run. It returns what it leaves on the host, and where.
func (h *Host) Uninstall(ctx context.Context, dry bool) ([]string, error) {
	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	manager := h.checkManager(ctx, bad)

	// present are the units that have a file, in the order of their stops.
	var present []string
	for _, unit := range slices.Backward(units) {
		have, err := h.readUnit(unit)
		var changed *changedError
		switch {
		case errors.As(err, &changed):
			// The text that Install would write for the image of the file.
			var want string
			for line := range strings.Lines(changed.text) {
				if ref, ok := strings.CutPrefix(strings.TrimSpace(line), "Image="); ok {
					want, _ = h.unitText(unit, ref, h.tether(), false)
				}
			}
			bad("%s: %s. Keep what you want of it elsewhere, then remove the file. The difference to the file that \"sealab host install\" writes:\n%s", h.unitPath(unit), changed.why, diff(changed.text, want))
		case err != nil:
			bad("%v", err)
		case have != "":
			present = append(present, unit)
		}
	}
	if manager && len(present) > 0 {
		tasks, err := h.tasks(ctx)
		if err != nil {
			bad("cannot list the tasks that run: %v", err)
		}
		for _, t := range tasks {
			bad("the %s runs, and an uninstall leaves it with no Runner: wait for it, or stop it with \"sealab task stop %s\". When a daemon runs it, stop the daemon with \"sealab daemon stop NAME --realm %s\"", t, t.id, t.realm)
		}
	}
	if len(problems) > 0 {
		return nil, &Refusal{problems}
	}

	step := func(say string, do func() error) error {
		h.Step(say)
		if dry {
			return nil
		}
		if err := do(); err != nil {
			return fmt.Errorf("%s: %w", say, err)
		}
		return nil
	}
	systemctl := func(args ...string) error {
		return step("systemctl --user "+strings.Join(args, " "), func() error {
			_, err := h.systemctl(ctx, args...)
			return err
		})
	}
	for _, unit := range present {
		// systemd refuses a stop of a unit that it did not read.
		if load, _ := h.show(ctx, "LoadState", unit+".service"); load == "loaded" {
			if err := systemctl("stop", unit+".service"); err != nil {
				return nil, err
			}
		}
	}
	for _, unit := range present {
		if err := step("remove "+h.unitPath(unit), func() error { return os.Remove(h.unitPath(unit)) }); err != nil {
			return nil, err
		}
	}
	if len(present) > 0 {
		if err := systemctl("daemon-reload"); err != nil {
			return nil, err
		}
	}
	// The unit of the Linker decrypts the key of the store of secrets there,
	// in clear text, and memory keeps it until a reboot.
	key := filepath.Join(h.RuntimeDir, "sealab", "key", "store")
	if _, err := os.Lstat(key); err == nil {
		if err := step("remove "+key, func() error { return os.Remove(key) }); err != nil {
			return nil, err
		}
	}
	return h.left(filepath.Join(filepath.Dir(h.Exe), "sealab-tether")), nil
}

// left is what an uninstall leaves, and where.
func (h *Host) left(tether string) []string {
	state := filepath.Join(h.StateHome, "sealab")
	return []string{
		"the records of the realms and tasks in " + filepath.Join(state, "state"),
		"the store of secrets, when the host has one, in " + filepath.Join(state, "state", "secrets"),
		"what tasks printed in " + filepath.Join(state, "output"),
		"the telemetry store in " + filepath.Join(state, "services"),
		"the volumes of realms in podman: podman volume ls --filter label=sealab.realm",
		"the images in podman: podman images 'localhost/sealab*'",
		"the keys in " + filepath.Join(h.ConfigHome, "sealab", "secrets"),
		"each unit that this command did not write, in " + filepath.Dir(h.unitPath("x")),
		fmt.Sprintf("the programs %s and %s, and the files in %s", h.Exe, tether, filepath.Join(filepath.Dir(h.Exe), "..", "share", "sealab")),
		"linger, which is on: loginctl disable-linger turns it off",
	}
}
