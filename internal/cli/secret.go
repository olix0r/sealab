package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/term"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/secrets"
)

// The verbs of secret call the store of the Linker, which the host's socket
// alone has. The Linker runs in a container, so the command seals the key of
// the store here, with systemd-creds of the host.

const secretService = "/" + linker.SecretPath

// credentialName is the name that systemd-creds seals the key of the store
// under, and that the unit of the Linker decrypts it by.
const credentialName = "sealab-store"

// systemdCreds runs systemd-creds with args, with in on its standard input, and
// returns its standard output. A test puts a stand-in here.
var systemdCreds = func(ctx context.Context, in []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "systemd-creds", args...)
	var out, errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(in), &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("systemd-creds %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// maxTyped is the most bytes of a line at a terminal that are sure to be whole:
// the terminal drops each byte of a line after the 4095th, and shows no error.
const maxTyped = 4094

// atTerminal reports whether the command's standard output is a terminal, where
// alone a recovery key is shown.
var atTerminal = isTTY

// sealKey returns key as the TPM and the key of the host encrypt it together,
// and checks that the host decrypts it.
func sealKey(ctx context.Context, key []byte) ([]byte, error) {
	sealed, err := systemdCreds(ctx, key, "encrypt", "--user", "--with-key=host+tpm2", "--name="+credentialName, "-", "-")
	if err == nil {
		var back []byte
		back, err = systemdCreds(ctx, sealed, "decrypt", "--user", "--name="+credentialName, "-", "-")
		if err == nil && !bytes.Equal(back, key) {
			err = errors.New("systemd-creds gives back another key")
		}
	}
	if err != nil {
		return nil, failf("unavailable", "the host cannot seal the key of the store, and it needs a TPM: %v", err)
	}
	return sealed, nil
}

func secretVerbs() []*verb {
	return []*verb{
		{command{noun: "secret", verb: "set"}, secretSetHelp, secretSet},
		{command{noun: "secret", verb: "list"}, secretListHelp, secretList},
		{command{noun: "secret", verb: "remove"}, secretRemoveHelp, secretRemove},
		{command{noun: "secret", verb: "recovery"}, secretRecoveryHelp, secretRecovery},
		{command{noun: "secret", verb: "recover"}, secretRecoverHelp, secretRecover},
	}
}

// onSecretHost refuses --realm, and a caller that is not the host, before a
// verb of secret reads a value or makes a key.
func (c *client) onSecretHost(a *args) error {
	if a.realm != "" {
		return usagef("\"sealab %s\" takes no --realm: the store is the host's", c.cmd.name())
	}
	host, err := c.onHost()
	if err != nil {
		return err
	}
	if !host {
		return failf("permission_denied", "\"sealab %s\" is a command on the host alone", c.cmd.name())
	}
	return nil
}

// secretName reads the one NAME of a verb that takes one. A caller can give a
// value as an argument by mistake, so no refusal shows an argument.
func secretName(c *client, a *args) (string, error) {
	if len(a.pos) > 1 {
		return "", usagef("\"sealab %s\" takes one NAME, and there is an extra argument", c.cmd.name())
	}
	if err := c.cmd.oneArg(a, "NAME"); err != nil {
		return "", err
	}
	name := a.pos[0]
	if !secrets.ValidName(name) {
		return "", usagef("the argument of \"sealab %s\" is no name of a secret: %s", c.cmd.name(), secrets.NameRule)
	}
	return name, c.onSecretHost(a)
}

type storeStatus struct {
	Store bool `json:"store"`
	Unit  bool `json:"unit"`
}

func (c *client) storeStatus() (storeStatus, error) {
	var out storeStatus
	_, err := c.call(secretService, "Status", struct{}{}, &out)
	if err == nil && !out.Unit {
		err = failf("unavailable", "the unit of the Linker is from an earlier sealab and gives it no key: run \"sealab host install\", or switch the Nix module")
	}
	return out, err
}

// noRecovery says on standard error that the store has no recovery key, and
// what the operator can do. open says that the store is open: a closed store
// takes no new recovery key.
func (c *client) noRecovery(open bool) {
	if !open {
		fmt.Fprintln(c.stderr, "sealab: the store of secrets is not open, and it has no recovery key: docs/reference/volumes.md, \"A secret that the host stores\", says how to start a new store")
		return
	}
	fmt.Fprintln(c.stderr, "sealab: the store has no recovery key: \"sealab secret recovery\" makes one")
}

// readSecret reads what from standard input: at a terminal one line, after
// what as a prompt, which is not shown, and else each byte as it is.
func readSecret(c *client, what string) ([]byte, error) {
	var value []byte
	var err error
	typed := false
	if f, ok := c.stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		typed = true
		fmt.Fprint(c.stderr, what+": ")
		value, err = readHidden(c.ctx, int(f.Fd()))
		fmt.Fprintln(c.stderr)
		if c.ctx.Err() != nil {
			return nil, &cliError{code: "canceled", exit: 130, msg: fmt.Sprintf("the read of the %s was interrupted", what)}
		}
	} else {
		value, err = io.ReadAll(io.LimitReader(c.stdin, secrets.MaxValue+1))
	}
	switch {
	case err != nil:
		return nil, failf("internal", "standard input cannot be read: %v", err)
	case len(value) == 0:
		return nil, usagef("the %s on standard input is empty", what)
	case typed && len(value) > maxTyped:
		return nil, usagef("the %s at a terminal has at most %d bytes: give a longer one on standard input from a file", what, maxTyped)
	case len(value) > secrets.MaxValue:
		return nil, usagef("the %s on standard input has more than %d bytes", what, secrets.MaxValue)
	}
	return value, nil
}

func secretSet(c *client, a *args) error {
	name, err := secretName(c, a)
	if err != nil {
		return err
	}
	status, err := c.storeStatus()
	if err != nil {
		return err
	}
	value, err := readSecret(c, "value")
	if err != nil {
		return err
	}
	if !status.Store {
		key := make([]byte, secrets.KeySize)
		if _, err := rand.Read(key); err != nil {
			return failf("internal", "no key can be made: %v", err)
		}
		sealed, err := sealKey(c.ctx, key)
		if err != nil {
			return err
		}
		if _, err := c.call(secretService, "Init", map[string][]byte{"key": key, "sealed": sealed}, nil); err != nil && !isCode(err, "already_exists") {
			return err
		}
	}
	var out struct {
		Recovery bool `json:"recovery"`
	}
	answer, err := c.call(secretService, "Set", struct {
		Name  string `json:"name"`
		Value []byte `json:"value"`
	}{name, value}, &out)
	if err != nil {
		return err
	}
	// A store that took the value is open.
	if !out.Recovery {
		c.noRecovery(true)
	}
	return c.print(answer, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "secret %s set\n", name)
		return err
	})
}

func secretList(c *client, a *args) error {
	if err := c.cmd.noArgs(a, ""); err != nil {
		return err
	}
	if err := c.onSecretHost(a); err != nil {
		return err
	}
	var out struct {
		Store    bool     `json:"store"`
		Secrets  []string `json:"secrets"`
		Recovery bool     `json:"recovery"`
		Open     bool     `json:"open"`
	}
	answer, err := c.call(secretService, "List", struct{}{}, &out)
	if err != nil {
		return err
	}
	if out.Store && !out.Recovery {
		c.noRecovery(out.Open)
	}
	return c.print(answer, func(w io.Writer) error {
		var b strings.Builder
		for _, name := range out.Secrets {
			b.WriteString(name + "\n")
		}
		_, err := io.WriteString(w, b.String())
		return err
	})
}

func secretRemove(c *client, a *args) error {
	name, err := secretName(c, a)
	if err != nil {
		return err
	}
	answer, err := c.call(secretService, "Remove", map[string]string{"name": name}, nil)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "secret %s removed\n", name)
		return err
	})
}

func secretRecovery(c *client, a *args) error {
	if err := c.cmd.noArgs(a, ""); err != nil {
		return err
	}
	if err := c.onSecretHost(a); err != nil {
		return err
	}
	// The check comes before the call, which replaces the key before.
	if !atTerminal(c.stdout) {
		return failf("invalid_argument", "a recovery key is shown at a terminal alone: run \"sealab %s\" with its standard output on a terminal", c.cmd.name())
	}
	var out struct {
		Key string `json:"key"`
	}
	answer, err := c.call(secretService, "Recovery", struct{}{}, &out)
	if err != nil {
		return err
	}
	fmt.Fprintln(c.stderr, "sealab: this recovery key is shown once, and replaces the one before: keep it away from this host")
	return c.print(answer, func(w io.Writer) error {
		_, err := fmt.Fprintln(w, out.Key)
		return err
	})
}

func secretRecover(c *client, a *args) error {
	if err := c.cmd.noArgs(a, ": the recovery key comes on standard input"); err != nil {
		return err
	}
	if err := c.onSecretHost(a); err != nil {
		return err
	}
	status, err := c.storeStatus()
	if err != nil {
		return err
	}
	if !status.Store {
		return failf("unavailable", "the host has no store of secrets")
	}
	var blob struct {
		Blob []byte `json:"blob"`
	}
	if _, err := c.call(secretService, "RecoveryBlob", struct{}{}, &blob); err != nil {
		return err
	}
	recovery, err := readSecret(c, "recovery key")
	if err != nil {
		return err
	}
	key, err := secrets.Unwrap(blob.Blob, string(recovery))
	if err != nil {
		return failf("invalid_argument", "%v", err)
	}
	sealed, err := sealKey(c.ctx, key)
	if err != nil {
		return err
	}
	answer, err := c.call(secretService, "Reseal", map[string][]byte{"key": key, "sealed": sealed}, nil)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error {
		_, err := fmt.Fprintln(w, "the store of secrets is open, and this host unlocks it")
		return err
	})
}
