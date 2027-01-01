package linker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/secrets"
	"tangled.org/olix0r.net/sealab/service"
)

// SecretPath is the path of the calls of the store of secrets. The host's
// socket alone has it: see Realm.find.
const SecretPath = "sealab.secret"

const (
	// secretStoreDir is the directory of the store below the state
	// directory.
	secretStoreDir = "secrets"
	// secretsName is the directory of a task's secrets in its realm
	// directory, which the Runner mounts at /secrets.
	secretsName = "secrets"
)

// openSecrets opens the store with the key that the unit of the Linker
// decrypted. A store that does not open stops a start that names a secret, and
// nothing else, so it is a line in the log and no error.
func (l *Linker) openSecrets() {
	made, err := l.secrets.Initialized()
	if err != nil {
		l.log.Warn("the store of secrets cannot be read; no start gets a secret", slog.Any("error", err))
		return
	}
	if !made {
		return
	}
	var key []byte
	if l.secretKey == "" {
		err = errors.New("the Linker has no --secret-key")
	} else if key, err = os.ReadFile(l.secretKey); err == nil {
		err = l.secrets.Unlock(key)
	}
	if err != nil {
		l.log.Warn("no start gets a secret: "+l.closedStore(), slog.Any("error", err))
	}
}

// closedStore says that the store is not open, and what the operator can do.
func (l *Linker) closedStore() string {
	// No key opens a store with no check, so the recovery key does not help.
	if l.secrets.CheckMissing() {
		return secrets.ErrNoCheck.Error() + ": restore the file from a backup, or start a new store as docs/reference/volumes.md, \"A secret that the host stores\", says"
	}
	if l.secrets.HasRecovery() {
		return "the store of secrets is not open: the journal of sealab-linker says why, and sealab secret recover opens it with the recovery key"
	}
	return "the store of secrets is not open, and it has no recovery key: the journal of sealab-linker says why, and docs/reference/volumes.md, \"A secret that the host stores\", says how to start a new store"
}

// secretError is the answer for err of the store about name. No error of the
// store holds a value or a key.
func (l *Linker) secretError(name string, err error) error {
	var damaged *secrets.DamagedError
	switch {
	case errors.Is(err, secrets.ErrNoStore):
		return service.Errorf(service.Unavailable, "the host has no store of secrets: sealab secret set makes it")
	case errors.Is(err, secrets.ErrLocked), errors.Is(err, secrets.ErrNoCheck):
		return service.Errorf(service.Unavailable, "%s", l.closedStore())
	case errors.Is(err, secrets.ErrNotFound):
		return service.Errorf(service.NotFound, "the store holds no secret %s", name)
	case errors.As(err, &damaged):
		return service.Errorf(service.Internal, "the secret %s is damaged: sealab secret set writes it again", damaged.Name)
	case errors.Is(err, secrets.ErrExists):
		return service.Errorf(service.AlreadyExists, "%v", err)
	case errors.Is(err, secrets.ErrConflict):
		return service.Errorf(service.AlreadyExists, "%s: %v", name, err)
	case errors.Is(err, secrets.ErrKey), errors.Is(err, secrets.ErrName), errors.Is(err, secrets.ErrTooLarge):
		return service.Errorf(service.InvalidArgument, "%v", err)
	}
	l.log.Error("the store of secrets fails", slog.Any("error", err))
	return service.Errorf(service.Internal, "the store of secrets fails: the journal of sealab-linker says why")
}

// checkSecretsCaller refuses refs from any caller but the host, which passes
// nil.
func checkSecretsCaller(caller *child, refs []string) error {
	if caller != nil && len(refs) > 0 {
		return service.Errorf(service.PermissionDenied, "only the host gives a task a secret")
	}
	return nil
}

// A secretMount is what one --secret option gives a task.
type secretMount struct {
	name  string
	files []secrets.File
}

// loadSecrets reads what refs, the --secret options of a start, give, within
// the limits of one start. It returns each option as NAME=SOURCE.
func (l *Linker) loadSecrets(refs []string) ([]string, []secretMount, error) {
	if len(refs) > secrets.MaxRefs {
		return nil, nil, service.Errorf(service.InvalidArgument, "a start takes at most %d secrets", secrets.MaxRefs)
	}
	var full []string
	var mounts []secretMount
	named := map[string]bool{}
	files, size := 0, 0
	for _, s := range refs {
		ref, err := secrets.ParseRef(s)
		if err != nil {
			return nil, nil, service.Errorf(service.InvalidArgument, "%v", err)
		}
		if named[ref.Name] {
			return nil, nil, service.Errorf(service.InvalidArgument, "two secrets have the name %s", ref.Name)
		}
		named[ref.Name] = true
		read, err := l.secrets.Read(ref.Source)
		if err != nil {
			return nil, nil, l.secretError(ref.Source, err)
		}
		for _, f := range read {
			files, size = files+1, size+len(f.Value)
		}
		if files > secrets.MaxFiles || size > secrets.MaxBytes {
			return nil, nil, service.Errorf(service.InvalidArgument, "the secrets of a start are at most %d files and %d bytes", secrets.MaxFiles, secrets.MaxBytes)
		}
		full = append(full, ref.String())
		mounts = append(mounts, secretMount{ref.Name, read})
	}
	return full, mounts, nil
}

// writeSecrets writes mounts below the directory secrets of the task's
// directory dir: each file of mode 0400, and each directory of mode 0500. It
// replaces what an earlier try wrote.
func writeSecrets(dir string, mounts []secretMount) error {
	if err := removeSecrets(dir); err != nil {
		return err
	}
	top := filepath.Join(dir, secretsName)
	if err := os.Mkdir(top, 0o700); err != nil {
		return err
	}
	dirs := map[string]bool{top: true}
	for _, m := range mounts {
		for _, f := range m.files {
			path := filepath.Join(top, m.name, filepath.FromSlash(f.Path))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			for d := filepath.Dir(path); d != top; d = filepath.Dir(d) {
				dirs[d] = true
			}
			if err := os.WriteFile(path, f.Value, 0o400); err != nil {
				return err
			}
		}
	}
	for d := range dirs {
		if err := os.Chmod(d, 0o500); err != nil {
			return err
		}
	}
	return nil
}

// removeSecrets removes the secrets of the task's directory dir. A directory
// that has none is no error.
func removeSecrets(dir string) error {
	err := emptyDirIn(dir, secretsName)
	if err == nil {
		err = os.Remove(filepath.Join(dir, secretsName))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// sweepSecrets removes the secrets of each task that is gone: one that ended
// while no Linker ran, or that a killed Linker left half made.
func (l *Linker) sweepSecrets() {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		l.log.Error("the realm directory cannot be read, and secrets of ended tasks may stay", slog.Any("error", err))
		return
	}
	for _, e := range entries {
		l.mu.Lock()
		c := l.realms[e.Name()]
		live := c != nil && c.isTask() && !c.ended
		l.mu.Unlock()
		if live || !e.IsDir() {
			continue
		}
		if err := removeSecrets(filepath.Join(l.dir, e.Name())); err != nil {
			l.log.Error("the secrets of a task that is gone cannot be removed", slog.String("realm", e.Name()), slog.Any("error", err))
		}
	}
}

// givingSecrets returns begin, a start of the Runner, for a task that has
// secrets: it writes them in the task's own directory, which launch made, and
// asks for the mount of them.
func (l *Linker) givingSecrets(mounts []secretMount, begin func(context.Context, service.RealmPath, runner.StartInput) error) func(context.Context, service.RealmPath, runner.StartInput) error {
	return func(ctx context.Context, scope service.RealmPath, in runner.StartInput) error {
		if err := writeSecrets(filepath.Join(l.dir, in.ID), mounts); err != nil {
			l.log.Error("the secrets of a task cannot be written", slog.String("realm", in.ID), slog.Any("error", err))
			return service.Errorf(service.Internal, "the secrets of the task cannot be written")
		}
		in.Secrets = true
		return begin(ctx, scope, in)
	}
}

// maxSecretBody bounds the body of a call of the store: a value of
// secrets.MaxValue bytes in base64, with a name.
const maxSecretBody = 128 << 10

type (
	secretCall struct {
		Name   string `json:"name"`
		Value  []byte `json:"value"`
		Key    []byte `json:"key"`
		Sealed []byte `json:"sealed"`
	}
	secretStatus struct {
		// Store says that the host has a store, Open that the Linker has
		// its key, and Unit that the unit of the Linker gives it one.
		Store    bool `json:"store"`
		Open     bool `json:"open"`
		Recovery bool `json:"recovery"`
		Unit     bool `json:"unit"`
	}
	secretList struct {
		Store    bool     `json:"store"`
		Open     bool     `json:"open"`
		Secrets  []string `json:"secrets"`
		Recovery bool     `json:"recovery"`
	}
)

// serveSecret answers a call of the store, which the host alone reaches. It is
// no service of service.Handler, whose refusals can quote the body: a body here
// holds a value or a key.
func (l *Linker) serveSecret(w http.ResponseWriter, r *http.Request, endpoint string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSecretBody+1))
	var in secretCall
	if r.Method != http.MethodPost || err != nil || len(body) > maxSecretBody || service.Decode(body, &in) != nil {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "a call of the store is a POST of one JSON object of at most %d bytes", maxSecretBody))
		return
	}
	out, err := l.secretAnswer(endpoint, in)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func (l *Linker) secretAnswer(endpoint string, in secretCall) (any, error) {
	s := l.secrets
	made, err := s.Initialized()
	if err != nil {
		return nil, l.secretError("", err)
	}
	// A key that no unit decrypts at the next start opens nothing then.
	if (endpoint == "Init" || endpoint == "Reseal") && l.secretKey == "" {
		return nil, service.Errorf(service.Unavailable, "the unit of the Linker is from an earlier sealab and gives it no key: run sealab host install, or switch the Nix module")
	}
	none := struct{}{}
	switch endpoint {
	case "Status":
		return secretStatus{made, s.Open(), s.HasRecovery(), l.secretKey != ""}, nil
	case "List":
		names, err := s.List()
		if err != nil {
			return nil, l.secretError("", err)
		}
		return secretList{made, s.Open(), names, s.HasRecovery()}, nil
	case "Init":
		err = s.Init(in.Key, in.Sealed)
	case "Reseal":
		err = s.Reseal(in.Key, in.Sealed)
	case "Set":
		if err = s.Set(in.Name, in.Value); err == nil {
			return struct {
				Recovery bool `json:"recovery"`
			}{s.HasRecovery()}, nil
		}
		if !made && errors.Is(err, secrets.ErrLocked) {
			err = secrets.ErrNoStore
		}
	case "Remove":
		err = s.Remove(in.Name)
	case "Recovery":
		var key string
		if key, err = s.NewRecovery(); err == nil {
			return struct {
				Key string `json:"key"`
			}{key}, nil
		}
		if !made && errors.Is(err, secrets.ErrLocked) {
			err = secrets.ErrNoStore
		}
	case "RecoveryBlob":
		var blob []byte
		if blob, err = s.RecoveryBlob(); err == nil {
			return struct {
				Blob []byte `json:"blob"`
			}{blob}, nil
		}
		if errors.Is(err, secrets.ErrNotFound) {
			return nil, service.Errorf(service.NotFound, "the store has no recovery key")
		}
		if errors.Is(err, secrets.ErrDamaged) {
			return nil, service.Errorf(service.Internal, "the recovery key of the store is damaged: while the store is open, sealab secret recovery makes another")
		}
	default:
		return nil, service.Errorf(service.NotFound, "the store has no call %.80q", endpoint)
	}
	if err != nil {
		return nil, l.secretError(in.Name, err)
	}
	return none, nil
}
