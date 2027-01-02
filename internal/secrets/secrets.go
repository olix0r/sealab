// Package secrets is the store of the secrets of a host: each value in a file
// of its own, encrypted with AES-256-GCM by the one key of the store.
//
// A name is a path of parts, and the store holds it as that path below the
// directory values, so the file system keeps a name from being a secret and a
// directory at once. The name is the associated data of the encryption, so a
// file that is moved to another name does not open.
//
// The key of the store is nowhere in the store in clear text. The file key
// holds it as systemd-creds of the host encrypted it, and the file recovery
// encrypted by the recovery key. The file check says whether a key is the
// store's. A directory with another part of a store and no check is a damaged
// store, which no key opens.
//
// The package makes no call of systemd-creds: it takes and gives the sealed
// bytes.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// The limits of a value and of the values of one start.
const (
	// MaxValue is the most bytes of one value. A private key of ssh has a
	// few KiB.
	MaxValue = 64 << 10
	// MaxRefs is the most --secret options of one start, MaxFiles the most
	// files that they give together, and MaxBytes the most bytes of those
	// files. The files are memory of the host.
	MaxRefs  = 16
	MaxFiles = 64
	MaxBytes = 1 << 20

	// KeySize is the size of the key of a store, in bytes.
	KeySize = 32

	// A name has at most maxParts parts of at most maxPart bytes each, and
	// maxName bytes in all.
	maxPart  = 64
	maxParts = 8
	maxName  = 256
)

// NameRule says what ValidName takes, for a refusal.
const NameRule = "one to 8 parts joined by \"/\", each of ASCII letters, digits, \".\", \"_\" or \"-\", of at most 64 bytes and not starting with \".\", at most 256 bytes in all"

var (
	ErrNoStore  = errors.New("the host has no store of secrets")
	ErrLocked   = errors.New("the store of secrets is not open")
	ErrKey      = errors.New("the key does not open the store of secrets")
	ErrExists   = errors.New("the store of secrets is there already")
	ErrName     = errors.New("no name of a secret: " + NameRule)
	ErrNotFound = errors.New("not there")
	ErrConflict = errors.New("a name is a secret or a directory, and never both")
	ErrDamaged  = errors.New("the store of secrets is damaged")
	ErrTooLarge = errors.New("over a limit of the secrets")
	ErrNoCheck  = errors.New("the store of secrets is damaged: its file check is missing: docs/reference/volumes.md, \"A secret that the host stores\", says how to start a new store")
)

const (
	checkFile    = "check"
	sealedFile   = "key"
	recoveryFile = "recovery"
	valuesDir    = "values"

	checkData    = "sealab.store/1"
	recoveryData = "sealab.recovery/1"
	valueData    = "sealab.value/1\x00"

	// overhead is what the encryption adds to a value: the nonce, which comes
	// first in each file, and the tag.
	overhead = 12 + 16
)

// SealedPath returns the file of the store at dir that holds the key as
// systemd-creds encrypted it.
func SealedPath(dir string) string { return filepath.Join(dir, sealedFile) }

// ValidName reports whether name can name a secret or a directory of secrets.
func ValidName(name string) bool {
	parts := strings.Split(name, "/")
	return len(name) <= maxName && len(parts) <= maxParts && !slices.ContainsFunc(parts, func(p string) bool { return !validPart(p) })
}

func validPart(p string) bool {
	if p == "" || len(p) > maxPart || p[0] == '.' {
		return false
	}
	for _, c := range []byte(p) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// Ref is what one --secret option of a start gives: the secret or the
// directory Source, at /secrets/Name.
type Ref struct{ Name, Source string }

// String writes r as NAME=SOURCE.
func (r Ref) String() string { return r.Name + "=" + r.Source }

// ParseRef reads NAME[=SOURCE]. With no SOURCE, the source is the name.
func ParseRef(s string) (Ref, error) {
	name, source, ok := strings.Cut(s, "=")
	if !ok {
		source = name
	}
	if !validPart(name) || !ValidName(source) {
		return Ref{}, fmt.Errorf("%.80q is not NAME[=SOURCE]: NAME is one part of a name, and SOURCE %s", s, NameRule)
	}
	return Ref{name, source}, nil
}

// File is one file of what a start takes: the path below the source, or "" for
// a source that is a secret, and the value.
type File struct {
	Path  string
	Value []byte
}

// Store is the store in one directory. Its methods are safe for use at once.
type Store struct {
	dir string
	mu  sync.Mutex
	// key is nil while the store is not open.
	key []byte
}

// New returns the store at dir. It reads and writes nothing.
func New(dir string) *Store { return &Store{dir: dir} }

// Initialized reports whether the directory holds a store, or a part of one:
// the check, the sealed key, the recovery file or a value.
func (s *Store) Initialized() (bool, error) {
	for _, name := range []string{checkFile, sealedFile, recoveryFile} {
		_, err := os.Lstat(filepath.Join(s.dir, name))
		if !errors.Is(err, fs.ErrNotExist) {
			return err == nil, err
		}
	}
	found := errors.New("a value")
	switch err := walk(filepath.Join(s.dir, valuesDir), "", func(_, _ string) error { return found }); {
	case errors.Is(err, found):
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}

// CheckMissing reports whether the store has a part and not its check.
func (s *Store) CheckMissing() bool {
	_, err := os.Lstat(filepath.Join(s.dir, checkFile))
	made, _ := s.Initialized()
	return made && errors.Is(err, fs.ErrNotExist)
}

// Open reports whether the store has its key.
func (s *Store) Open() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.key != nil
}

// Unlock opens the store with key.
func (s *Store) Unlock(key []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unlockLocked(key)
}

func (s *Store) unlockLocked(key []byte) error {
	data, err := readBounded(filepath.Join(s.dir, checkFile), overhead)
	if errors.Is(err, fs.ErrNotExist) {
		if s.CheckMissing() {
			return ErrNoCheck
		}
		return ErrNoStore
	}
	if err != nil {
		return err
	}
	if _, err := decrypt(key, data, checkData); err != nil {
		return ErrKey
	}
	s.key = slices.Clone(key)
	return nil
}

// Init makes the store with key, and keeps sealed, the key as the host
// encrypted it. It refuses a directory that holds a store, or a part of one.
func (s *Store) Init(key, sealed []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(key) != KeySize {
		return ErrKey
	}
	if made, err := s.Initialized(); err != nil || made {
		return cmpErr(err, ErrExists)
	}
	if err := os.MkdirAll(filepath.Join(s.dir, valuesDir), 0o700); err != nil {
		return err
	}
	// The directory above has the entry of the store. writeFile syncs the
	// store, which has the others.
	if err := syncDir(filepath.Dir(s.dir)); err != nil {
		return err
	}
	check, err := encrypt(key, nil, checkData)
	if err != nil {
		return err
	}
	// The check comes last. An Init that fails takes the sealed key away
	// again. One that is killed between the two leaves a part of a store,
	// which the next Init refuses.
	if err := writeFile(SealedPath(s.dir), sealed); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(s.dir, checkFile), check); err != nil {
		os.Remove(SealedPath(s.dir))
		return err
	}
	s.key = slices.Clone(key)
	return nil
}

func cmpErr(err, otherwise error) error {
	if err != nil {
		return err
	}
	return otherwise
}

// Reseal opens the store with key, and keeps sealed in place of the sealed key.
func (s *Store) Reseal(key, sealed []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	had := s.key
	if err := s.unlockLocked(key); err != nil {
		return err
	}
	if err := writeFile(SealedPath(s.dir), sealed); err != nil {
		s.key = had
		return err
	}
	return nil
}

// path returns the file of name. name is a valid name, so it leads to no
// place outside the values.
func (s *Store) path(name string) (string, error) {
	if !ValidName(name) {
		return "", ErrName
	}
	return filepath.Join(s.dir, valuesDir, filepath.FromSlash(name)), nil
}

// Set writes the value of the secret name, and replaces the one that is there.
func (s *Store) Set(name string, value []byte) error {
	path, err := s.path(name)
	if err != nil {
		return err
	}
	if len(value) == 0 || len(value) > MaxValue {
		return fmt.Errorf("%w: a value has 1 to %d bytes", ErrTooLarge, MaxValue)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A store that is open has its key in memory, and no next start of the
	// Linker opens it without its check.
	if s.CheckMissing() {
		return ErrNoCheck
	}
	if s.key == nil {
		return ErrLocked
	}
	data, err := encrypt(s.key, value, valueData+name)
	if err != nil {
		return err
	}
	// A write that ended half way can leave a directory with no secret.
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		if !removeIfEmpty(path) {
			return ErrConflict
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		if errors.Is(err, syscall.ENOTDIR) {
			return ErrConflict
		}
		return err
	}
	if err := writeFile(path, data); err != nil {
		s.prune(dir)
		return err
	}
	// The entry of each directory on the way is in the one above it. Sync
	// each one, also one that this call did not make: a Set that was killed
	// leaves directories that no one synced.
	for d, top := dir, filepath.Join(s.dir, valuesDir); d != top; {
		d = filepath.Dir(d)
		if err := syncDir(d); err != nil {
			return err
		}
	}
	return nil
}

// Remove removes the secret name, and each directory that it leaves empty.
func (s *Store) Remove(name string) error {
	path, err := s.path(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return ErrNotFound
	case err != nil:
		return err
	case info.IsDir():
		if removeIfEmpty(path) {
			return ErrNotFound
		}
		return ErrConflict
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	// The directories that prune removes need no sync: the one that stays
	// had the entry of the highest of them.
	return syncDir(s.prune(filepath.Dir(path)))
}

// prune removes dir and each directory above it that holds no secret, up to
// the values, and returns the one that stays.
func (s *Store) prune(dir string) string {
	top := filepath.Join(s.dir, valuesDir)
	for dir != top && removeIfEmpty(dir) {
		dir = filepath.Dir(dir)
	}
	return dir
}

// removeIfEmpty removes the directory dir when it holds no secret, also when it
// holds a temporary file of a write that ended half way, and reports whether it
// did.
func removeIfEmpty(dir string) bool {
	// The first try reads nothing, and the reads after it stop at the first
	// secret: a directory can hold many, and a write must not read them all.
	if syscall.Rmdir(dir) == nil {
		return true
	}
	d, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer d.Close()
	for {
		entries, err := d.ReadDir(16)
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if !strings.HasPrefix(e.Name(), ".") && !(e.IsDir() && removeIfEmpty(p)) {
				return false
			}
			if !e.IsDir() {
				os.Remove(p)
			}
		}
		if err != nil {
			return errors.Is(err, io.EOF) && syscall.Rmdir(dir) == nil
		}
	}
}

// A DamagedError is ErrDamaged for the one secret Name.
type DamagedError struct{ Name string }

func (e *DamagedError) Error() string { return ErrDamaged.Error() + ": " + e.Name }

func (e *DamagedError) Unwrap() error { return ErrDamaged }

// walk calls f for each secret at or below the directory dir, sorted by path,
// with its path below dir.
func walk(dir, below string, f func(path, rel string) error) error {
	entries, err := os.ReadDir(filepath.Join(dir, filepath.FromSlash(below)))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !validPart(e.Name()) {
			continue
		}
		rel := e.Name()
		if below != "" {
			rel = below + "/" + rel
		}
		if e.IsDir() {
			err = walk(dir, rel, f)
		} else {
			err = f(filepath.Join(dir, filepath.FromSlash(rel)), rel)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// List returns the name of each secret, sorted. It needs no key.
func (s *Store) List() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := []string{}
	err := walk(filepath.Join(s.dir, valuesDir), "", func(_, rel string) error {
		names = append(names, rel)
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	slices.Sort(names)
	return names, err
}

// Read returns the files of source: one with no path for a secret, and one for
// each secret below a directory. It refuses more than MaxFiles files or
// MaxBytes bytes.
func (s *Store) Read(source string) ([]File, error) {
	path, err := s.path(source)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	made, err := s.Initialized()
	switch {
	case err != nil:
		return nil, err
	case !made:
		return nil, ErrNoStore
	case s.key == nil:
		return nil, ErrLocked
	}
	var out []File
	total := 0
	read := func(path, rel string) error {
		if len(out) == MaxFiles {
			return fmt.Errorf("%w: a start takes at most %d files", ErrTooLarge, MaxFiles)
		}
		name := source
		if rel != "" {
			name += "/" + rel
		}
		data, err := readBounded(path, MaxValue+overhead)
		if err != nil {
			return &DamagedError{name}
		}
		value, err := decrypt(s.key, data, valueData+name)
		if err != nil {
			return &DamagedError{name}
		}
		if total += len(value); total > MaxBytes {
			return fmt.Errorf("%w: a start takes at most %d bytes", ErrTooLarge, MaxBytes)
		}
		out = append(out, File{rel, value})
		return nil
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return nil, ErrNotFound
	case err != nil:
		return nil, err
	case info.IsDir():
		err = walk(path, "", read)
		if err == nil && len(out) == 0 {
			err = ErrNotFound
		}
	default:
		err = read(path, "")
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// base32Key writes a recovery key, which a person copies by hand.
var base32Key = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewRecovery makes a recovery key, which replaces the one before, and returns
// it. The store holds its key encrypted by it, and not the recovery key.
func (s *Store) NewRecovery() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key == nil {
		return "", ErrLocked
	}
	recovery := make([]byte, KeySize)
	if _, err := rand.Read(recovery); err != nil {
		return "", err
	}
	data, err := encrypt(recovery, s.key, recoveryData)
	if err != nil {
		return "", err
	}
	if err := writeFile(filepath.Join(s.dir, recoveryFile), data); err != nil {
		return "", err
	}
	text := base32Key.EncodeToString(recovery)
	var groups []string
	for len(text) > 4 {
		groups, text = append(groups, text[:4]), text[4:]
	}
	return strings.Join(append(groups, text), "-"), nil
}

// HasRecovery reports whether the store has a recovery key.
func (s *Store) HasRecovery() bool {
	_, err := os.Lstat(filepath.Join(s.dir, recoveryFile))
	return err == nil
}

// RecoveryBlob returns the key of the store as the recovery key encrypted it.
func (s *Store) RecoveryBlob() ([]byte, error) {
	data, err := readBounded(filepath.Join(s.dir, recoveryFile), KeySize+overhead)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err == nil && len(data) != KeySize+overhead {
		err = ErrDamaged
	}
	return data, err
}

// Unwrap returns the key of the store from blob and the recovery key as a
// person writes it: the case, "-" and white space count for nothing.
func Unwrap(blob []byte, recoveryKey string) ([]byte, error) {
	text := strings.ToUpper(strings.Join(strings.Fields(strings.ReplaceAll(recoveryKey, "-", " ")), ""))
	recovery, err := base32Key.DecodeString(text)
	if err != nil || len(recovery) != KeySize {
		return nil, ErrKey
	}
	key, err := decrypt(recovery, blob, recoveryData)
	if err != nil {
		return nil, ErrKey
	}
	return key, nil
}

func aead(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, ErrKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// encrypt returns a fresh nonce and what follows it: plain, encrypted by key
// and bound to data.
func encrypt(key, plain []byte, data string) ([]byte, error) {
	a, err := aead(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return a.Seal(nonce, nonce, plain, []byte(data)), nil
}

func decrypt(key, sealed []byte, data string) ([]byte, error) {
	a, err := aead(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < a.NonceSize() {
		return nil, ErrDamaged
	}
	return a.Open(nil, sealed[:a.NonceSize()], sealed[a.NonceSize():], []byte(data))
}

// readBounded reads the regular file at path, of at most most bytes. It
// follows no link.
func readBounded(path string, most int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(most)+1))
	if err == nil && len(data) > most {
		err = ErrDamaged
	}
	return data, err
}

// writeFile puts data at path, whole or not at all, and syncs the file and its
// directory. The file is of mode 0600.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	return syncDir(filepath.Dir(path))
}

// syncDir writes the entries of dir to the disk. A test sets another, to see
// which directories are synced.
var syncDir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
