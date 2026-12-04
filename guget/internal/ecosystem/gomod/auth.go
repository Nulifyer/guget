package gomod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// authTimeout bounds one GOAUTH command or `git credential fill`.
const authTimeout = 30 * time.Second

// authExec runs a GOAUTH command: argv in dir (or guget's own directory when
// dir is ""), with stdin as its input and env added to guget's environment.
// It returns standard output.
type authExec func(ctx context.Context, dir string, argv []string, stdin string, env []string) ([]byte, error)

func runAuthExec(ctx context.Context, dir string, argv []string, stdin string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("%v: %s", err, msg)
		}
		return nil, err
	}
	return out, nil
}

// goAuth gives HTTPS requests to module proxies the credentials GOAUTH
// names, as cmd/go/internal/auth does (`go help goauth`, Go 1.24+):
//
//   - GOAUTH is a ";"-separated list, "netrc" by default; "off" disables
//     authentication and cannot be combined with anything else.
//   - netrc: the .netrc entries that have a machine, login, and password.
//   - git dir: `git credential fill` in dir, run only after a request fails
//     with a 4xx status.
//   - any other command: run once with no arguments before the first
//     request, and again with the URL as its argument and the response's
//     status line on stdin after a 4xx. It prints URL prefixes and the
//     headers to send to them.
//
// Credentials are stored by URL prefix without "https://", and a request
// uses those of its longest stored prefix; earlier GOAUTH entries win.
// Plain http:// proxies never get them, as with the go command.
//
// Differences from the go command, to keep a TUI responsive and free of
// side effects:
//
//   - The go command reruns the commands after every 4xx. guget does after
//     a 401 or 403, but after any other 4xx (a 404 or 410) only when the
//     request carried no credentials and no URL-specific run has yet found
//     nothing for the host: guget probes for successor major versions that
//     are routinely not found.
//   - A command's stdin holds the response's status line only, not its
//     headers.
//   - guget never runs `git credential approve` or `reject`, and runs `git
//     credential fill` with GIT_TERMINAL_PROMPT=0 so that git does not
//     prompt.
//   - When a command sends several Authorization headers, the first is sent.
type goAuth struct {
	env  *goEnv
	exec authExec

	once    sync.Once
	entries [][]string // GOAUTH entries, split into words
	err     error      // GOAUTH is invalid

	mu    sync.Mutex // serializes URL-specific runs and guards creds and asked
	creds map[string]http.Header
	asked map[string]bool // hosts a URL-specific run found nothing for
}

func newGoAuth(env *goEnv, run authExec) *goAuth {
	if run == nil {
		run = runAuthExec
	}
	return &goAuth{env: env, exec: run, creds: map[string]http.Header{}, asked: map[string]bool{}}
}

// init reads GOAUTH and runs the first pass: netrc and the commands with
// no arguments. The pass outlives the request that started it.
func (g *goAuth) init(ctx context.Context) {
	g.once.Do(func() {
		ctx := context.WithoutCancel(ctx)
		setting := g.env.get("GOAUTH")
		if setting == "" {
			setting = "netrc"
		}
		g.entries, g.err = parseGoAuth(setting)
		if g.err == nil {
			g.mu.Lock()
			g.run(ctx, "", "")
			g.mu.Unlock()
		}
	})
}

// parseGoAuth splits GOAUTH into its entries and checks them as
// cmd/go/internal/auth.runGoAuth does before running any.
func parseGoAuth(setting string) ([][]string, error) {
	var out [][]string
	parts := strings.Split(setting, ";")
	for _, part := range parts {
		words := strings.Fields(part)
		if len(words) == 0 {
			return nil, fmt.Errorf("GOAUTH has an empty entry (GOAUTH=%s)", setting)
		}
		switch words[0] {
		case "off":
			if len(parts) != 1 {
				return nil, fmt.Errorf("GOAUTH=off cannot be combined with other entries (GOAUTH=%s)", setting)
			}
			return nil, nil
		case "git":
			if len(words) != 2 || !filepath.IsAbs(words[1]) {
				return nil, errors.New("GOAUTH=git needs the absolute path of a git working directory")
			}
			if info, err := os.Stat(words[1]); err != nil || !info.IsDir() {
				return nil, fmt.Errorf("GOAUTH=git: %s is not a directory", words[1])
			}
		case "netrc":
		default:
			argv, err := splitQuoted(strings.TrimSpace(part))
			if err != nil {
				return nil, fmt.Errorf("GOAUTH command %s: %v", strings.TrimSpace(part), err)
			}
			words = argv
		}
		out = append(out, words)
	}
	return out, nil
}

// run runs every GOAUTH entry, last first so that earlier entries' prefixes
// win, and stores what they give. target is "" for the first pass; then
// status is the failed response's status line. g.mu is held.
func (g *goAuth) run(ctx context.Context, target, status string) {
	for _, words := range slices.Backward(g.entries) {
		switch words[0] {
		case "netrc":
			for _, l := range slices.Backward(parseNetrc(readFileString(g.env.netrcPath()))) {
				h := http.Header{}
				h.Set("Authorization", basicAuth(l.login, l.password))
				g.store(l.machine, h)
			}
		case "git":
			if target == "" {
				continue // git credential cannot list credentials
			}
			if prefix, h, err := g.gitCredential(ctx, words[1], target); err == nil {
				g.store(prefix, h)
			}
		default:
			argv := words
			if target != "" {
				argv = append(slices.Clip(words), target)
			}
			stdin := ""
			if status != "" {
				stdin = status + "\n\n"
			}
			cctx, cancel := context.WithTimeout(ctx, authTimeout)
			out, err := g.exec(cctx, "", argv, stdin, nil)
			cancel()
			if err != nil {
				continue
			}
			creds, err := parseUserAuth(string(out))
			if err != nil {
				continue
			}
			for prefix, h := range creds {
				g.store(prefix, h)
			}
		}
	}
}

func (g *goAuth) store(prefix string, h http.Header) {
	prefix = strings.TrimSuffix(strings.TrimPrefix(prefix, "https://"), "/")
	if len(h) == 0 {
		delete(g.creds, prefix)
		return
	}
	g.creds[prefix] = h
}

// load is the stored headers for target, from its longest stored prefix.
// g.mu is held.
func (g *goAuth) load(target string) http.Header {
	prefix := strings.TrimSuffix(strings.TrimPrefix(target, "https://"), "/")
	for {
		if h, ok := g.creds[prefix]; ok {
			return h.Clone()
		}
		i := strings.LastIndexByte(prefix, '/')
		if i < 0 {
			return nil
		}
		prefix = prefix[:i]
	}
}

// applies reports whether GOAUTH credentials can go to target: an https
// URL without credentials of its own.
func applies(target string) bool {
	u, err := url.Parse(target)
	return err == nil && u.Scheme == "https" && u.User == nil
}

// headers are the credentials to send with a request to target, or an
// error when GOAUTH is invalid.
func (g *goAuth) headers(ctx context.Context, target string) (http.Header, error) {
	if !applies(target) {
		return nil, nil
	}
	g.init(ctx)
	if g.err != nil {
		return nil, g.err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.load(target), nil
}

// retry runs the URL-specific GOAUTH pass after target failed with a 4xx
// status, and returns the headers to send again with, when they differ
// from sent.
func (g *goAuth) retry(ctx context.Context, target string, code int, status string, sent http.Header) (http.Header, bool) {
	if !applies(target) || g.err != nil || !slices.ContainsFunc(g.entries, func(w []string) bool { return w[0] != "netrc" }) {
		return nil, false
	}
	host := ""
	if u, err := url.Parse(target); err == nil {
		host = u.Host
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if h := g.load(target); h != nil && !reflect.DeepEqual(h, sent) {
		return h, true // another request's run already found new ones
	}
	if code != http.StatusUnauthorized && code != http.StatusForbidden && (len(sent) > 0 || g.asked[host]) {
		return nil, false
	}
	g.run(ctx, target, "HTTP/1.1 "+status)
	h := g.load(target)
	if h == nil {
		g.asked[host] = true
		return nil, false
	}
	return h, !reflect.DeepEqual(h, sent)
}

// usable reports whether requests to proxy carry GOAUTH credentials.
func (g *goAuth) usable(ctx context.Context, proxy string) bool {
	h, err := g.headers(ctx, proxy+"/")
	return err == nil && len(h) > 0
}

// gitCredential asks `git credential fill`, in dir, for target's
// credentials, as cmd/go/internal/auth.runGitAuth does: the prefix git names
// must be a prefix of target.
func (g *goAuth) gitCredential(ctx context.Context, dir, target string) (string, http.Header, error) {
	cctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	out, err := g.exec(cctx, dir, []string{"git", "credential", "fill"}, "url="+target+"\n",
		[]string{"GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never"})
	if err != nil {
		return "", nil, err
	}
	prefix, user, password := parseGitAuth(out)
	if prefix == "" || !strings.HasPrefix(target, prefix) {
		return "", nil, fmt.Errorf("git credential fill gave no credential for %s", redact(target))
	}
	h := http.Header{}
	h.Set("Authorization", basicAuth(user, password))
	return prefix, h, nil
}

// parseGitAuth reads `git credential fill` output, as
// cmd/go/internal/auth.parseGitAuth does.
func parseGitAuth(data []byte) (prefix, user, password string) {
	u := new(url.URL)
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "protocol":
			u.Scheme = value
		case "host":
			u.Host = value
		case "path":
			u.Path = value
		case "username":
			user = value
		case "password":
			password = value
		case "url":
			if parsed, err := url.ParseRequestURI(value); err == nil {
				u = parsed
			}
		}
	}
	return u.String(), user, password
}

// parseUserAuth reads a GOAUTH command's output, as
// cmd/go/internal/auth.parseUserAuth does: sets of URL lines, a blank line,
// header lines, and a blank line.
func parseUserAuth(data string) (map[string]http.Header, error) {
	out := map[string]http.Header{}
	for data != "" {
		var line string
		var ok bool
		var prefixes []string
		for {
			if line, data, ok = strings.Cut(data, "\n"); !ok {
				return nil, errors.New("missing empty line after URLs")
			}
			if line == "" {
				break
			}
			u, err := url.ParseRequestURI(line)
			if err != nil {
				return nil, fmt.Errorf("could not parse URL %s", line)
			}
			prefixes = append(prefixes, u.String())
		}
		h := http.Header{}
		for {
			if line, data, ok = strings.Cut(data, "\n"); !ok {
				return nil, errors.New("missing empty line after headers")
			}
			if line == "" {
				break
			}
			name, value, ok := strings.Cut(line, ": ")
			value = strings.TrimSpace(value)
			if !ok || !validHeaderName(name) || !validHeaderValue(value) {
				return nil, errors.New("invalid header line")
			}
			h.Add(name, value)
		}
		for _, p := range prefixes {
			out[strings.TrimPrefix(p, "https://")] = h.Clone()
		}
	}
	return out, nil
}

// validHeaderName reports whether name is an HTTP token (RFC 7230).
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range []byte(name) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0) {
			return false
		}
	}
	return true
}

// validHeaderValue reports whether value holds no control character other
// than a tab.
func validHeaderValue(value string) bool {
	for _, c := range []byte(value) {
		if c < ' ' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}

// splitQuoted splits a GOAUTH command into words, allowing ” or "" around
// a word, as cmd/internal/quoted.Split does.
func splitQuoted(s string) ([]string, error) {
	var out []string
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	for len(s) > 0 {
		for len(s) > 0 && space(s[0]) {
			s = s[1:]
		}
		if len(s) == 0 {
			break
		}
		if q := s[0]; q == '"' || q == '\'' {
			end := strings.IndexByte(s[1:], q)
			if end < 0 {
				return nil, fmt.Errorf("unterminated %c string", q)
			}
			out = append(out, s[1:1+end])
			s = s[end+2:]
			continue
		}
		i := 0
		for i < len(s) && !space(s[i]) {
			i++
		}
		out = append(out, s[:i])
		s = s[i:]
	}
	return out, nil
}

func basicAuth(user, password string) string {
	r := http.Request{Header: http.Header{}}
	r.SetBasicAuth(user, password)
	return r.Header.Get("Authorization")
}

func readFileString(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

// netrcPath follows the go command: NETRC, else the home directory that
// os.UserHomeDir names (USERPROFILE on Windows, HOME elsewhere). Windows
// prefers _netrc when it exists and falls back to .netrc.
func (e *goEnv) netrcPath() string {
	return netrcPathFor(e.lookup, runtime.GOOS)
}

func netrcPathFor(lookup func(string) string, goos string) string {
	if p := lookup("NETRC"); p != "" {
		return p
	}
	home := lookup("HOME")
	if goos == "windows" {
		home = lookup("USERPROFILE")
	}
	if home == "" {
		return ""
	}
	if goos == "windows" {
		if legacy := filepath.Join(home, "_netrc"); fileExistsAt(legacy) {
			return legacy
		}
	}
	return filepath.Join(home, ".netrc")
}

func fileExistsAt(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// netrcLine is one usable .netrc entry.
type netrcLine struct{ machine, login, password string }

// parseNetrc reads .netrc as cmd/go/internal/auth.parseNetrc does: tokens
// come in name-value pairs within a line, an entry counts only once it has
// a machine, a login, and a password, "default" ends the file, and a macdef
// runs to the next empty line. A machine is matched against a request's
// host and port, so "machine proxy.example" does not cover
// proxy.example:8443.
func parseNetrc(data string) []netrcLine {
	var out []netrcLine
	var l netrcLine
	inMacro := false
	for line := range strings.SplitSeq(data, "\n") {
		if inMacro {
			if line == "" {
				inMacro = false
			}
			continue
		}
		f := strings.Fields(line)
		i := 0
		for ; i < len(f)-1; i += 2 {
			switch f[i] {
			case "machine":
				l = netrcLine{machine: f[i+1]}
			case "login":
				l.login = f[i+1]
			case "password":
				l.password = f[i+1]
			case "macdef":
				inMacro = true
			}
			if l.machine != "" && l.login != "" && l.password != "" {
				out = append(out, l)
				l = netrcLine{}
			}
		}
		if i < len(f) && f[i] == "default" {
			break
		}
	}
	return out
}
