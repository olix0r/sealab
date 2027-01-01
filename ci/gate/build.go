package main

import (
	"archive/tar"
	"bufio"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// "gate build" boots a machine with Nix from the disk of the volume of the
// disk, builds what the run needs in it, and hands out the closure of each
// test driver. "gate check" runs one test driver.

//go:embed job.sh
var jobScript []byte

const (
	cleanDisk = "clean.qcow2"
	keptDisk  = "kept.qcow2"
	// dirtyFile is there while a machine writes the kept disk, and after one
	// that left its store full.
	dirtyFile = "dirty"
	// outputSize is the size of the disk of the output of the machine, which
	// is sparse.
	outputSize = 32 << 30
)

// diskBound is the most bytes that the kept disk holds on the host. Above it,
// the next build starts from the clean disk. The job collects the garbage of
// the store well below it.
var diskBound int64 = 48 << 30

// bootLimit is the most time until the machine says that it is up.
var bootLimit = 5 * time.Minute

// storeDisk gives the disk that the next machine writes: the kept one, or a
// new one over the clean one when the kept one is over its bound, or when the
// mark of the last machine that wrote it is there.
func storeDisk(ctx context.Context, tools, disk string) (string, error) {
	kept, mark := filepath.Join(disk, keptDisk), filepath.Join(disk, dirtyFile)
	info, err := os.Lstat(kept)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return "", err
	default:
		stat, ok := info.Sys().(*syscall.Stat_t)
		_, merr := os.Lstat(mark)
		if merr == nil || ok && stat.Blocks*512 > diskBound {
			if err := os.Remove(kept); err != nil {
				return "", err
			}
		}
	}
	if _, err := os.Lstat(kept); errors.Is(err, fs.ErrNotExist) {
		out, err := exec.CommandContext(ctx, filepath.Join(tools, "qemu", "bin", "qemu-img"), "create", "-q", "-f", "qcow2",
			"-F", "qcow2", "-b", filepath.Join(disk, cleanDisk), kept).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("qemu-img: %v: %s", err, tail(string(out)))
		}
	}
	return kept, os.WriteFile(mark, nil, 0o600)
}

// A line of a log says that a download did not answer. A page that is not
// there is the fault of the commit.
var (
	// download matches such a line of Nix, or of Go about a module.
	download = regexp.MustCompile(`(?m)^.*(unable to download .*(\((6|7|18|28|35|52|56)\)|HTTP error (429|5\d\d))|` +
		`go: .*https://(proxy\.golang\.org|sum\.golang\.org|storage\.googleapis\.com)/.*(dial tcp|i/o timeout|TLS handshake timeout|connection reset|EOF|: (429|5\d\d) )).*$`)
	// curlDownload matches such a line of curl. A build in the sandbox has no
	// network, so the line counts only beside noMirror, which fetchurl says.
	curlDownload = regexp.MustCompile(`(?m)^.*curl: \(((6|7|18|28|35|52|56)\)|22\) .*error: (429|5\d\d)).*$`)
	noMirror     = regexp.MustCompile(`cannot download \S+ from any mirror`)
)

// unanswered is the line of log that says that a download did not answer, or "".
func unanswered(log string) string {
	line := download.FindString(log)
	if line == "" && noMirror.MatchString(log) {
		line = curlDownload.FindString(log)
	}
	return line
}

// runBuild builds the names of the directory job in the machine, puts the
// closure of the drivers in closure, and writes its log in out.
func runBuild(ctx context.Context, job, closure, out, disk, tools string, deadline time.Time) report {
	rep := report{Ran: []testName{}, Failures: []failure{}}
	err := os.MkdirAll(out, 0o700)
	var log *os.File
	if err == nil {
		log, err = os.Create(filepath.Join(out, logFile))
	}
	if err != nil {
		rep.Broken = err.Error()
		return rep
	}
	defer log.Close()
	if err := build(ctx, log, &rep, job, closure, disk, tools, deadline); err != nil {
		rep.Broken = "the machine of the Nix build: " + err.Error()
		fmt.Fprintf(log, "== broken\n%s\n", rep.Broken)
	}
	return rep
}

func build(ctx context.Context, log io.Writer, rep *report, job, closure, disk, tools string, deadline time.Time) error {
	data, err := os.ReadFile(filepath.Join(job, namesFile))
	if err != nil {
		return err
	}
	var names []nixName
	for _, name := range strings.Fields(string(data)) {
		n, ok := nixNamed(name)
		if !ok {
			return fmt.Errorf("the gate knows no Nix name %q", name)
		}
		names = append(names, n)
	}
	if err := emptyDir(closure); err != nil {
		return err
	}
	in, output := filepath.Join(disk, "in.tar"), filepath.Join(disk, "out.raw")
	defer os.Remove(in)
	defer os.Remove(output)
	if err := writeInput(in, filepath.Join(job, sourceFile), names); err != nil {
		return err
	}
	os.Remove(output)
	f, err := os.Create(output)
	if err == nil {
		err = cmp.Or(f.Truncate(outputSize), f.Close())
	}
	if err != nil {
		return err
	}
	kept, err := storeDisk(ctx, tools, disk)
	if err != nil {
		return err
	}
	full, err := boot(ctx, log, tools, kept, in, output, deadline)
	if err != nil {
		return err
	}
	if !full {
		if err := os.Remove(filepath.Join(disk, dirtyFile)); err != nil {
			return err
		}
	}
	f, err = os.Open(output)
	if err != nil {
		return err
	}
	defer f.Close()
	said, err := unpack(bufio.NewReader(f), closure)
	if err != nil {
		return fmt.Errorf("its output: %v", err)
	}
	return judgeBuild(log, rep, said, closure, names)
}

// writeInput writes the disk that gives the machine its job.
func writeInput(to, source string, names []nixName) error {
	f, err := os.Create(to)
	if err != nil {
		return err
	}
	defer f.Close()
	var lines strings.Builder
	for _, n := range names {
		kind := "-"
		if n.driver {
			kind = "driver"
		}
		fmt.Fprintln(&lines, n.name, n.attr(), kind)
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	w := tar.NewWriter(f)
	for _, file := range []struct {
		name string
		size int64
		data io.Reader
	}{
		{"job.sh", int64(len(jobScript)), strings.NewReader(string(jobScript))},
		{namesFile, int64(lines.Len()), strings.NewReader(lines.String())},
		{sourceFile, info.Size(), src},
	} {
		if err := w.WriteHeader(&tar.Header{Name: file.name, Mode: 0o600, Size: file.size}); err != nil {
			return err
		}
		if _, err := io.Copy(w, file.data); err != nil {
			return err
		}
	}
	return cmp.Or(w.Close(), f.Close())
}

// boot runs the machine until it powers off. full says that its store stays
// full, and an error that its job did not come to its end.
func boot(ctx context.Context, log io.Writer, tools, disk, in, output string, deadline time.Time) (full bool, err error) {
	limited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	cmd := exec.CommandContext(limited, filepath.Join(tools, "qemu", "bin", "qemu-system-x86_64"),
		"-machine", "q35", "-accel", "kvm", "-cpu", "host", "-smp", "6", "-m", "10240", "-nographic", "-no-reboot",
		"-drive", "file="+disk+",if=none,id=root,cache=unsafe,discard=unmap", "-device", "virtio-blk-pci,drive=root,bootindex=1",
		"-drive", "file="+in+",if=none,id=in,format=raw,readonly=on", "-device", "virtio-blk-pci,drive=in,serial=in",
		"-drive", "file="+output+",if=none,id=out,format=raw,cache=unsafe", "-device", "virtio-blk-pci,drive=out,serial=out",
		"-nic", "user,model=virtio-net-pci", "-device", "virtio-rng-pci")
	// A process that qemu starts ends with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	console, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return false, err
	}
	late := time.AfterFunc(bootLimit, func() { cmd.Cancel() })
	defer late.Stop()
	up, ok, end := false, false, ""
	for lines := bufio.NewReader(console); ; {
		line, err := lines.ReadString('\n')
		io.WriteString(log, line)
		if end += line; len(end) > maxText {
			end = strings.ToValidUTF8(end[len(end)-maxText:], "")
		}
		if strings.Contains(line, "GATE-UP") {
			up = true
			late.Stop()
		}
		ok = ok || strings.Contains(line, "GATE-OK")
		full = full || strings.Contains(line, "GATE-FULL")
		if err != nil {
			break
		}
	}
	err = cmd.Wait()
	switch {
	case limited.Err() != nil && ctx.Err() == nil:
		return false, errors.New("it has no end at its limit")
	case !up:
		return false, fmt.Errorf("it did not boot: %v: %s", err, end)
	case err != nil || !ok:
		return false, fmt.Errorf("its job did not come to its end: %v: %s", err, end)
	}
	return full, nil
}

// unpack puts the store paths of the tar of the machine in closure, and gives
// what the files of its directory gate hold. The machine writes the tar, so
// no entry leaves closure.
func unpack(r io.Reader, closure string) (map[string]string, error) {
	said := map[string]string{}
	root, err := os.OpenRoot(closure)
	if err != nil {
		return said, err
	}
	defer root.Close()
	for t := tar.NewReader(r); ; {
		h, err := t.Next()
		if err == io.EOF {
			return said, nil
		}
		if err != nil {
			return said, err
		}
		name := path.Clean(h.Name)
		if name == "gate" {
			continue
		}
		if file, ok := strings.CutPrefix(name, "gate/"); ok && h.Typeflag == tar.TypeReg {
			data, err := io.ReadAll(io.LimitReader(t, 1<<20))
			if err != nil {
				return said, err
			}
			said[file] = string(data)
			continue
		}
		if !strings.HasPrefix(name, "nix/store/") {
			return said, fmt.Errorf("%q is not in the store", h.Name)
		}
		name = strings.TrimPrefix(name, "nix/")
		// A machine of a driver sees these modes, and each of its processes
		// enters a directory of the store.
		if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
			return said, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			// A directory of the store has no right to write, and the next
			// build removes it.
			err = root.MkdirAll(name, 0o755)
		case tar.TypeReg:
			var f *os.File
			if f, err = root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(h.Mode)&0o777|0o400); err == nil {
				_, err = io.Copy(f, t)
				err = cmp.Or(err, f.Close())
			}
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, name)
		case tar.TypeLink:
			err = root.Link(strings.TrimPrefix(path.Clean(h.Linkname), "nix/"), name)
		default:
			err = fmt.Errorf("%q has the type %q", h.Name, h.Typeflag)
		}
		if err != nil {
			return said, err
		}
	}
}

// The status of a build that met its own limit, and of a try that the limit of
// all builds cut, or that had no time to start.
const (
	statusLimit  = "124"
	statusNoTime = "late"
)

// judgeBuild reads what the machine said of each name. A build that failed
// and then passed counts as a flake. A name whose last try had no time is not
// in Ran and has no failure: rep.Late names one.
func judgeBuild(log io.Writer, rep *report, said map[string]string, closure string, names []nixName) error {
	if err := os.MkdirAll(filepath.Join(closure, "drivers"), 0o700); err != nil {
		return err
	}
	for _, n := range names {
		status, first := strings.TrimSpace(said[n.name+".1.status"]), said[n.name+".1.log"]
		if status == "" {
			return fmt.Errorf("it gave no status of %s", n.name)
		}
		if status == statusNoTime || strings.TrimSpace(said[n.name+".2.status"]) == statusNoTime {
			rep.Late = n.name
			continue
		}
		alone := strings.TrimSpace(said[n.name+".2.status"]) == "0"
		word := testName{nixWord + ":" + n.name, ""}
		rep.Ran = append(rep.Ran, word)
		if status != "0" {
			fmt.Fprintf(log, "== nix build %s: exit %s\n%s", n.name, status, first)
			// Either try can be the one with no download.
			switch line := cmp.Or(unanswered(first), unanswered(said[n.name+".2.log"])); {
			case line != "" && !alone:
				rep.Network = line
			case unanswered(first) == "":
				text := tail(first)
				if status == statusLimit {
					text = "it has no end at its limit of 40 minutes\n" + text
				}
				rep.Failures = append(rep.Failures, failure{testName: word, Text: text, PassedAlone: alone})
			}
		}
		if n.driver && (status == "0" || alone) {
			driver := strings.TrimSpace(said[n.name+".driver"])
			if driver == "" {
				return fmt.Errorf("it gave no driver of %s", n.name)
			}
			if err := os.Symlink(driver, filepath.Join(closure, "drivers", n.name)); err != nil {
				return err
			}
		}
	}
	if sh := strings.TrimSpace(said["sh"]); sh != "" {
		return os.Symlink(sh, filepath.Join(closure, "sh"))
	}
	return nil
}

// runCheck runs the test driver of name from closure until deadline, and
// writes its log in out. A driver that has no end fails its check.
func runCheck(ctx context.Context, closure, out, name string, deadline time.Time) report {
	rep := report{Ran: []testName{}, Failures: []failure{}}
	broken := func(err error) report {
		rep.Broken = "the check " + name + ": " + err.Error()
		return rep
	}
	// The task writes its report in out, also when it cannot run the driver.
	if err := os.MkdirAll(out, 0o700); err != nil {
		return broken(err)
	}
	link, err := os.Readlink(filepath.Join(closure, "drivers", name))
	if err != nil {
		return broken(err)
	}
	// The disks of the machines of a driver grow, and /tmp is memory. A
	// socket in there has a path of at most 107 bytes.
	tmp := filepath.Join(out, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return broken(err)
	}
	defer removeAll(tmp)
	path := filepath.Join(out, logFile)
	log, err := os.Create(path)
	if err != nil {
		return broken(err)
	}
	defer log.Close()
	limited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	cmd := exec.CommandContext(limited, filepath.Join(closure, "store", filepath.Base(link), "bin", "nixos-test-driver"), "--no-interactive")
	cmd.Dir = out
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp, "XDG_RUNTIME_DIR="+tmp)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	err = cmd.Run()
	var exit *exec.ExitError
	why := ""
	switch {
	case limited.Err() != nil && ctx.Err() == nil:
		why = "it has no end at its limit\n"
	case errors.As(err, &exit):
	case err != nil:
		return broken(err)
	default:
		return rep
	}
	info, err := log.Stat()
	if err != nil {
		return broken(err)
	}
	end := make([]byte, min(info.Size(), int64(maxText-len(why))))
	r, err := os.Open(path)
	if err == nil {
		_, err = r.ReadAt(end, info.Size()-int64(len(end)))
		r.Close()
	}
	if err != nil && err != io.EOF {
		return broken(err)
	}
	rep.Failures = append(rep.Failures, failure{testName: testName{nixWord + ":" + name, ""}, Text: why + strings.ToValidUTF8(string(end), "")})
	return rep
}
