package service

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// MaxKey bounds the key file that ReadKey reads, in bytes. A key is about a
// hundred bytes.
const MaxKey = 4 << 10

// keyError says why the key file cannot serve. Its text names the mode of a file or a directory that has the wrong one, or
// the kind of any other failure. It never holds the file's path or its content,
// so that it may reach a log line and the message of a refused start.
type keyError struct{ reason string }

func (e *keyError) Error() string { return e.reason }

func fileError(reason string) error { return &keyError{"the key file " + reason} }
func dirError(reason string) error  { return &keyError{"the directory of the key file " + reason} }

// ReadKey reads the key from the file at path, without the white space
// around it. It reads the file as ReadKeyFile does, with the limit MaxKey,
// and the file must hold one key that a header can carry: see ParseKey. No
// error names the path or the content.
func ReadKey(path string) ([]byte, error) {
	data, err := ReadKeyFile(path, MaxKey)
	if err != nil {
		return nil, err
	}
	return ParseKey(data)
}

// ParseKey returns the key that data holds, without the white space around
// it. A key is at most MaxKey bytes of visible ASCII and spaces. No error
// holds the content.
func ParseKey(data []byte) ([]byte, error) {
	if len(data) > MaxKey {
		return nil, fileError(fmt.Sprintf("is larger than %d bytes", MaxKey))
	}
	key := bytes.TrimSpace(data)
	if len(key) == 0 {
		return nil, fileError("is empty")
	}
	for _, c := range key {
		// A header value carries visible ASCII and spaces. The key
		// itself is never quoted, so no message says which byte failed.
		if c < 0x20 || c > 0x7e {
			return nil, fileError("holds a character that a header cannot carry")
		}
	}
	return key, nil
}

// ReadKeyFile reads the whole file at path, which holds at most limit bytes.
// It is for a file that is a secret and may be more than one key. No error
// names the path or the content.
//
// The file must be a regular file of mode 0600 or 0400 exactly. Its directory
// must be a directory of mode 0700 or 0500 exactly.
//
// The key rests in a directory of its own because a replacement renames a new
// file onto the key file, and a mount of the directory shows that rename at
// once. A mount of the file alone pins the old file until a restart. Whoever
// can write in the directory can replace the key, and whoever can list it
// sees the new file before the rename: so the group and others get no access.
//
// Neither open follows a link at its last part. The file is opened relative
// to the open directory, so the file that is read is in the directory that
// was checked. The open of the file does not wait: an open of a FIFO for
// reading waits for a writer, and O_NONBLOCK returns at once. Each mode is
// checked on the open file, so the file that is read is the file that was
// checked.
func ReadKeyFile(path string, limit int) ([]byte, error) {
	// filepath.Dir and not filepath.Split: a trailing slash makes the
	// kernel follow a link at the last part, whatever O_NOFOLLOW says.
	d, err := os.OpenFile(filepath.Dir(path), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, dirError("cannot be opened: " + reasonOf(err))
	}
	defer d.Close()
	dinfo, err := d.Stat()
	if err != nil {
		return nil, dirError("cannot be read: " + reasonOf(err))
	}
	if mode := dinfo.Mode(); mode != fs.ModeDir|0o700 && mode != fs.ModeDir|0o500 {
		return nil, dirError(fmt.Sprintf("has mode %04o; give it mode 0700 or 0500", unixMode(mode)))
	}
	f, err := openAt(d, filepath.Base(path))
	if err != nil {
		return nil, fileError("cannot be opened: " + reasonOf(err))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fileError("cannot be read: " + reasonOf(err))
	}
	if !info.Mode().IsRegular() {
		return nil, fileError("is not a regular file")
	}
	if mode := info.Mode(); mode != 0o600 && mode != 0o400 {
		return nil, fileError(fmt.Sprintf("has mode %04o; give it mode 0600 or 0400", unixMode(mode)))
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, fileError("cannot be read: " + reasonOf(err))
	}
	if len(data) > limit {
		return nil, fileError(fmt.Sprintf("is larger than %d bytes", limit))
	}
	return data, nil
}

// openAt opens the file name in the open directory d for reading, follows
// no link, and does not wait.
func openAt(d *os.File, name string) (*os.File, error) {
	rc, err := d.SyscallConn()
	if err != nil {
		return nil, err
	}
	var fd int
	var oerr error
	if err := rc.Control(func(dfd uintptr) {
		for {
			fd, oerr = syscall.Openat(int(dfd), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
			if oerr != syscall.EINTR {
				return
			}
		}
	}); err != nil {
		return nil, err
	}
	if oerr != nil {
		return nil, &fs.PathError{Op: "openat", Path: name, Err: oerr}
	}
	return os.NewFile(uintptr(fd), name), nil
}

// reasonOf names the kind of a failure of the file system without the path
// that the error of package os carries.
func reasonOf(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return "an error of the file system"
}

// unixMode returns the permission bits of mode with the setuid, setgid and
// sticky bits as chmod writes them.
func unixMode(mode fs.FileMode) uint32 {
	m := uint32(mode.Perm())
	for bit, v := range map[fs.FileMode]uint32{fs.ModeSetuid: 0o4000, fs.ModeSetgid: 0o2000, fs.ModeSticky: 0o1000} {
		if mode&bit != 0 {
			m |= v
		}
	}
	return m
}
