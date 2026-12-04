package npm

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// tokenHelperTimeout bounds one run of a pnpm token helper, as pnpm's own
// 60-second limit does (crates/network/src/token_helper.rs).
const tokenHelperTimeout = 60 * time.Second

// runTokenHelper runs program with no arguments and returns what it prints
// on standard output. Its output is a credential: it is never logged, and
// an error does not quote it.
func runTokenHelper(ctx context.Context, program string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, tokenHelperTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", errors.New("token helper timed out")
		}
		return "", errors.New("token helper failed")
	}
	return stdout.String(), nil
}

// tokenHelper is a pnpm tokenHelper: a program whose output is the
// credential for a registry. It runs the first time a request needs the
// credential, not when the configuration is read, and at most once.
type tokenHelper struct {
	path string
	run  func(ctx context.Context, program string) (string, error)

	once   sync.Once
	mu     sync.Mutex
	done   bool
	result string // the Authorization header, or empty when the run failed
}

// header runs the helper if it has not run yet and returns the
// Authorization header it produced: the output as is when it already
// starts with a scheme ("Bearer abc", "Basic abc"), otherwise "Bearer "
// and the output. It is empty when the helper failed or printed nothing.
func (h *tokenHelper) header() string {
	h.once.Do(func() {
		out, err := h.run(context.Background(), h.path)
		token := strings.TrimRight(out, " \t\r\n")
		header := ""
		if err == nil && token != "" {
			header = token
			if !startsWithAuthScheme(token) {
				header = "Bearer " + token
			}
		}
		h.mu.Lock()
		h.done, h.result = true, header
		h.mu.Unlock()
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.result
}

// hasFailed reports whether the helper ran and produced no credential.
func (h *tokenHelper) hasFailed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.done && h.result == ""
}

// startsWithAuthScheme reports whether a helper's output is already a
// header value: a word of letters followed by a space and more.
func startsWithAuthScheme(s string) bool {
	scheme, rest, ok := strings.Cut(s, " ")
	if !ok || scheme == "" || strings.TrimSpace(rest) == "" {
		return false
	}
	for _, r := range scheme {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}
