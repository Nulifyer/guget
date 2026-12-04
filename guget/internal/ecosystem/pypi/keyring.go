package pypi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// keyringTimeout bounds one run of the keyring command. A backend that
// waits for an unlock prompt it cannot show gives up rather than hang.
var keyringTimeout = 15 * time.Second

// KeyringRunner runs the keyring command with args and returns what it
// printed on standard output. A non-zero exit is an error.
type KeyringRunner func(ctx context.Context, args []string) ([]byte, error)

// keyringPlan is how one index's tool asks the system keyring for its
// credentials, through the keyring command each tool runs or imports.
type keyringPlan struct {
	tool string // uv, pip, poetry, or pdm
	// name is the index's name, which Poetry and PDM build services from.
	name string
	// url is the index URL as configured, without credentials.
	url string
	// always is uv's authenticate = "always": ask without a username.
	always bool
	// on401 is pip's default provider: the keyring is asked only once the
	// index has refused a request.
	on401 bool
}

// keyringAnswer is one run's result; ok is false when keyring exited with
// an error or printed nothing usable.
type keyringAnswer struct {
	out []byte
	ok  bool
}

// keyringRun runs keyring once per argument list (refreshed after
// pageTTL), however many callers ask. Its output is a secret: it is never
// logged or put in an error.
func (a *Adapter) keyringRun(ctx context.Context, args ...string) ([]byte, bool) {
	ans, err := a.keyrings.Get(ctx, strings.Join(args, "\x00"), func(ctx context.Context, _ *keyringAnswer) (keyringAnswer, error) {
		ctx, cancel := context.WithTimeout(ctx, keyringTimeout)
		defer cancel()
		out, err := a.runKeyring(ctx, args)
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return keyringAnswer{}, ctx.Err()
			}
			return keyringAnswer{}, nil
		}
		return keyringAnswer{out: out, ok: true}, nil
	})
	return ans.out, err == nil && ans.ok
}

// runKeyring runs the keyring command found on the adapter's PATH, the way
// uv's subprocess provider does: no input, output captured. Its standard
// error is discarded so that it cannot disturb the terminal.
func (a *Adapter) runKeyring(ctx context.Context, args []string) ([]byte, error) {
	if a.keyringCmd != nil {
		return a.keyringCmd(ctx, args)
	}
	bin := lookPath("keyring", a.env("PATH"), a.env("PATHEXT"), a.goos)
	if bin == "" {
		return nil, exec.ErrNotFound
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), "PYTHONIOENCODING=utf-8")
	cmd.Stdin, cmd.Stderr = nil, io.Discard
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

// lookPath finds name in the directories of path, as the shell would,
// trying PATHEXT's extensions on Windows.
func lookPath(name, path, pathext, goos string) string {
	exts := []string{""}
	if goos == "windows" {
		exts = nil
		for _, e := range strings.Split(firstNonEmpty(pathext, ".COM;.EXE;.BAT;.CMD"), ";") {
			if e != "" {
				exts = append(exts, strings.ToLower(e))
			}
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			info, err := os.Stat(p)
			if err != nil || info.IsDir() {
				continue
			}
			if goos == "windows" || info.Mode()&0o111 != 0 {
				return p
			}
		}
	}
	return ""
}

// keyringCredentials asks the keyring for an index's credentials the way
// plan's tool does. user is the username known for the index, if any.
func (a *Adapter) keyringCredentials(ctx context.Context, plan keyringPlan, user string) (string, string, bool) {
	u, err := url.Parse(plan.url)
	if err != nil || u.Host == "" {
		return "", "", false
	}
	netloc := u.Host
	switch plan.tool {
	case "uv":
		// uv asks for the index URL, then host[:port], then, for a scheme
		// other than https, scheme://host[:port]; only with a username
		// unless authenticate = "always" (uv-auth keyring.rs, middleware.rs).
		if user == "" && !plan.always {
			return "", "", false
		}
		services := []string{plan.url, netloc}
		if u.Scheme != "https" {
			services = append(services, u.Scheme+"://"+netloc)
		}
		for _, svc := range services {
			if user != "" {
				if out, ok := a.keyringRun(ctx, "get", svc, user); ok {
					if pass := strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r"); pass != "" {
						return user, pass, true
					}
				}
			} else if out, ok := a.keyringRun(ctx, "get", svc, "--mode", "creds"); ok {
				if u, p, ok := twoLines(out); ok {
					return u, p, true
				}
			}
		}
	case "pip":
		// pip asks for the index URL with a trailing slash, then the
		// netloc (pip network/auth.py KeyRingCliProvider).
		for _, svc := range []string{strings.TrimRight(plan.url, "/") + "/", netloc} {
			args := []string{"--mode=creds", "--output=json", "get", svc}
			if user != "" {
				args = append(args, user)
			}
			out, ok := a.keyringRun(ctx, args...)
			if !ok {
				continue
			}
			var cred struct{ Username, Password string }
			if json.Unmarshal(out, &cred) == nil && cred.Password != "" {
				return cred.Username, cred.Password, true
			}
		}
	case "poetry":
		// Poetry asks for poetry-repository-<name> under the configured
		// username, then for the source URL and its netloc (poetry
		// utils/password_manager.py, utils/authenticator.py).
		if plan.name != "" {
			if out, ok := a.keyringRun(ctx, "get", "poetry-repository-"+plan.name, firstNonEmpty(user, "__poetry_source_empty_username__")); ok {
				if pass := strings.TrimRight(string(out), "\r\n"); pass != "" {
					return user, pass, true
				}
			}
		}
		for _, svc := range []string{plan.url, netloc} {
			args := []string{"--mode", "creds", "get", svc}
			if user != "" {
				args = append(args, user)
			}
			if out, ok := a.keyringRun(ctx, args...); ok {
				if u, p, ok := twoLines(out); ok {
					return u, p, true
				}
			}
		}
	case "pdm":
		// PDM asks for pdm-pypi-<name> (pdm _types.py populate_keyring_auth,
		// through unearth's keyring CLI provider).
		if plan.name == "" {
			return "", "", false
		}
		svc := "pdm-pypi-" + plan.name
		if out, ok := a.keyringRun(ctx, "--mode=creds", "get", svc, user); ok {
			if u, p, ok := twoLines(out); ok {
				return u, p, true
			}
		}
		name := firstNonEmpty(user, "__token__")
		if out, ok := a.keyringRun(ctx, "--mode=password", "get", svc, name); ok {
			if pass := strings.TrimRight(string(out), "\r\n"); pass != "" {
				return name, pass, true
			}
		}
	}
	return "", "", false
}

// twoLines reads keyring's --mode creds output: the username, then the
// password.
func twoLines(out []byte) (string, string, bool) {
	lines := strings.Split(strings.TrimRight(string(bytes.ReplaceAll(out, []byte("\r\n"), []byte("\n"))), "\n"), "\n")
	if len(lines) < 2 || lines[1] == "" {
		return "", "", false
	}
	return lines[0], lines[1], true
}

// keyringAuth is the Authorization header the keyring gives for plan.
func (a *Adapter) keyringAuth(ctx context.Context, plan keyringPlan, user string) string {
	u, p, ok := a.keyringCredentials(ctx, plan, user)
	if !ok {
		return ""
	}
	return fetch.BasicAuth(u, p)
}
