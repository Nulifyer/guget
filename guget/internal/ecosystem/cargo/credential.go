package cargo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// This file gets registry credentials the way Cargo does
// (https://doc.rust-lang.org/cargo/reference/registry-authentication.html,
// credential-provider-protocol.html, and the cargo 0.101.0 crate's
// src/util/auth/mod.rs). Cargo sends a credential to a registry only when
// the registry's config.json sets auth-required, or config.json itself
// answers 401. It then asks the registry's credential provider, or the
// global providers, for one.

// credentialTimeout bounds one run of a credential provider; tests shorten it.
var credentialTimeout = 30 * time.Second

// credentialPlan is how to get a credential for one registry.
type credentialPlan struct {
	// indexURL is the index as Cargo names it to providers:
	// "sparse+https://...".
	indexURL string
	// name is the registry's name in the configuration, or empty.
	name string
	// dir is where providers run: the project's folder.
	dir string
	// providers are tried in order until one has a credential.
	providers []provider
	// configured is false when the configuration names no provider at all.
	// Cargo then falls back to cargo:token for a registry that does not
	// require authentication, and refuses one that does.
	configured bool
	// token is what cargo:token gives: CARGO_REGISTRIES_<NAME>_TOKEN,
	// credentials.toml, or the configuration.
	token string
}

// builtInProviders are the providers built into Cargo, which
// [credential-alias] cannot shadow.
var builtInProviders = map[string]bool{
	"cargo:token": true, "cargo:token-from-stdout": true,
	"cargo:wincred": true, "cargo:macos-keychain": true, "cargo:libsecret": true,
}

// keyringProvider is the built-in provider that reads this platform's
// keyring. guget cannot read it: Cargo builds it in, with no program to run.
func keyringProvider() string {
	switch runtime.GOOS {
	case "linux":
		return "cargo:libsecret"
	case "darwin":
		return "cargo:macos-keychain"
	case "windows":
		return "cargo:wincred"
	}
	return ""
}

// credentialPlan works out, from configuration alone, which providers Cargo
// would ask for index's credential: the registry's credential-provider, or
// else registry.global-credential-providers from last to first, or else
// cargo:token.
func (a *Adapter) credentialPlan(cfg cargoConfig, dir, index, name string) *credentialPlan {
	plan := &credentialPlan{indexURL: index, name: name, dir: dir, token: a.registryToken(cfg, name)}
	specific, ok := provider{}, false
	if name != "" {
		if v := a.env("CARGO_REGISTRIES_" + envName(name) + "_CREDENTIAL_PROVIDER"); v != "" {
			specific, ok = parseProvider(v, dir)
		} else {
			specific, ok = cfg.providers[name]
		}
	}
	switch {
	case ok:
		plan.providers = []provider{a.resolveAlias(cfg, dir, specific)}
		plan.configured = true
	case len(cfg.global) > 0:
		for i := len(cfg.global) - 1; i >= 0; i-- {
			plan.providers = append(plan.providers, a.resolveAlias(cfg, dir, cfg.global[i]))
		}
		plan.configured = true
	default:
		plan.providers = []provider{{raw: "cargo:token", argv: []string{"cargo:token"}}}
	}
	return plan
}

// resolveAlias replaces a provider written as one word with the
// [credential-alias] entry of that name, unless it names a built-in one.
func (a *Adapter) resolveAlias(cfg cargoConfig, dir string, p provider) provider {
	if len(p.argv) != 1 || builtInProviders[p.raw] {
		return p
	}
	if v := a.env("CARGO_CREDENTIAL_ALIAS_" + envName(p.raw)); v != "" {
		if alias, ok := parseProvider(v, dir); ok {
			return alias
		}
	}
	if alias, ok := cfg.aliases[p.raw]; ok {
		return alias
	}
	return p
}

// unreadable is the provider in the plan guget cannot read, when it would
// be asked before cargo:token finds anything: the platform's keyring.
func (p *credentialPlan) unreadable() string {
	keyring := keyringProvider()
	for _, pr := range p.providers {
		switch pr.argv[0] {
		case keyring:
			return keyring
		case "cargo:token":
			if p.token != "" {
				return ""
			}
		}
	}
	return ""
}

// credentialError is a failure to get a credential for a registry that
// requires one.
type credentialError struct{ msg string }

func (e *credentialError) Error() string { return e.msg }

// authFor is the Authorization value to send to info's registry: none
// unless the registry requires authentication.
func (a *Adapter) authFor(ctx context.Context, info registryInfo) (string, error) {
	if info.cratesIO || info.cred == nil {
		return "", nil
	}
	cfg, err := a.indexConfigOf(ctx, info)
	if err != nil {
		var ce *credentialError
		if fetch.IsContext(err) || errors.As(err, &ce) {
			return "", err
		}
		return "", nil // without config.json, ask the index as it is
	}
	if !cfg.AuthRequired {
		return "", nil
	}
	return a.credential(ctx, info)
}

// indexConfigOf fetches a registry's config.json as Cargo does: without a
// credential, and again with one when the registry answers 401, which also
// marks the registry as requiring authentication.
func (a *Adapter) indexConfigOf(ctx context.Context, info registryInfo) (indexConfig, error) {
	req := fetch.Request{URL: info.index + "config.json", MaxBody: 1 << 20}
	cfg, err := a.configs.Get(ctx, fetch.Key(req), func(ctx context.Context, _ *indexConfig) (indexConfig, error) {
		// Checked and marked inside the shared load: the cache drops a
		// failed one, so a caller arriving just after the 401 loads again.
		a.mu.Lock()
		needsAuth := a.authRequired[info.index]
		a.mu.Unlock()
		if needsAuth {
			return indexConfig{}, errAuthRequired
		}
		cfg, err := a.fetchIndexConfig(ctx, info, req)
		if fetch.StatusCode(err) != http.StatusUnauthorized || info.cratesIO || info.cred == nil {
			return cfg, err
		}
		a.mu.Lock()
		a.authRequired[info.index] = true
		a.mu.Unlock()
		return indexConfig{}, errAuthRequired
	})
	if !errors.Is(err, errAuthRequired) {
		return cfg, err
	}
	auth, err := a.credential(ctx, info)
	if err != nil {
		return indexConfig{}, err
	}
	req.Auth = auth
	cfg, err = a.configs.Get(ctx, fetch.Key(req), func(ctx context.Context, _ *indexConfig) (indexConfig, error) {
		return a.fetchIndexConfig(ctx, info, req)
	})
	cfg.AuthRequired = true
	return cfg, err
}

// errAuthRequired is a config.json that is only served with a credential.
var errAuthRequired = errors.New("the registry requires authentication")

func (a *Adapter) fetchIndexConfig(ctx context.Context, info registryInfo, req fetch.Request) (indexConfig, error) {
	var cfg indexConfig
	resp, err := a.clientOf(info).Do(ctx, req)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(resp.Body, &cfg); err != nil {
		return cfg, fmt.Errorf("couldn't read the index's config.json: %v", err)
	}
	return cfg, nil
}

// credential is the credential for info's registry, which requires one.
func (a *Adapter) credential(ctx context.Context, info registryInfo) (string, error) {
	plan := info.cred
	if !plan.configured {
		return "", &credentialError{fmt.Sprintf("%s requires authentication, and Cargo sends a token to it only through a configured credential provider: set registry.global-credential-providers (for example [\"cargo:token\"]) or registries.%s.credential-provider; see https://doc.rust-lang.org/cargo/reference/registry-authentication.html", info.label, nameOr(plan.name, "NAME"))}
	}
	var unread []string
	notFound := false
	for _, p := range plan.providers {
		token, err := a.runProvider(ctx, plan, p)
		switch {
		case err == nil:
			return token, nil
		case errors.Is(err, errProviderNotFound):
			notFound = true
		case errors.Is(err, errProviderUnreadable):
			notFound = true
			unread = append(unread, p.argv[0])
		case errors.Is(err, errURLNotSupported):
		case fetch.IsContext(err):
			return "", err
		default:
			return "", &credentialError{fmt.Sprintf("%s requires authentication, and credential provider %s failed: %v", info.label, p.raw, err)}
		}
	}
	msg := fmt.Sprintf("%s requires authentication, and no credential provider had a token for it", info.label)
	if !notFound {
		msg = fmt.Sprintf("%s requires authentication, and no credential provider could handle it", info.label)
	}
	if len(unread) > 0 {
		msg += fmt.Sprintf(" (guget does not read %s; set CARGO_REGISTRIES_%s_TOKEN with cargo:token listed, or use cargo:token-from-stdout)", strings.Join(unread, ", "), envName(nameOr(plan.name, "NAME")))
	}
	return "", &credentialError{msg}
}

func nameOr(name, fallback string) string {
	if name == "" {
		return fallback
	}
	return name
}

var (
	errProviderNotFound   = errors.New("not found")
	errProviderUnreadable = errors.New("not read by guget")
	errURLNotSupported    = errors.New("url not supported")
)

// runProvider asks one provider for the plan's credential. A provider
// program's answer is kept as its cache control allows, at most as long as
// index files are; a failure is kept for a minute, so that one Assess does
// not run a failing provider once per crate.
func (a *Adapter) runProvider(ctx context.Context, plan *credentialPlan, p provider) (string, error) {
	switch p.argv[0] {
	case "cargo:token":
		if plan.token == "" {
			return "", errProviderNotFound
		}
		return plan.token, nil
	case keyringProvider():
		return "", errProviderUnreadable
	}
	if builtInProviders[p.argv[0]] && p.argv[0] != "cargo:token-from-stdout" {
		return "", errURLNotSupported // another platform's keyring
	}
	if p.projectFile != "" {
		return "", fmt.Errorf("it is set in %s, a project file, and guget runs credential provider programs only from $CARGO_HOME/config.toml or CARGO_* environment variables; set it there to use it", p.projectFile)
	}
	key := plan.indexURL + "\x00" + plan.name + "\x00" + strings.Join(p.argv, "\x00")
	return a.creds.get(ctx, key, func(ctx context.Context) (string, time.Duration, error) {
		ctx, cancel := context.WithTimeout(ctx, credentialTimeout)
		defer cancel()
		if p.argv[0] == "cargo:token-from-stdout" {
			token, err := tokenFromStdout(ctx, plan, p.argv[1:])
			return token, cacheTTL, err
		}
		return credentialProcess(ctx, plan, p.argv[0], p.argv[1:])
	})
}

// providerEnv is the environment a provider runs with.
func providerEnv(plan *credentialPlan) []string {
	env := append(os.Environ(), "CARGO_REGISTRY_INDEX_URL="+plan.indexURL)
	if plan.name != "" {
		env = append(env, "CARGO_REGISTRY_NAME_OPT="+plan.name)
	}
	if cargo, err := exec.LookPath("cargo"); err == nil {
		env = append(env, "CARGO="+cargo)
	}
	return env
}

// tokenFromStdout runs cargo:token-from-stdout's command and reads the
// token from its first line of output. Neither its output nor its errors
// are ever shown.
func tokenFromStdout(ctx context.Context, plan *credentialPlan, args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("cargo:token-from-stdout needs a command that prints a token")
	}
	exe := args[0]
	rest := make([]string, 0, len(args)-1)
	for _, arg := range args[1:] {
		rest = append(rest, strings.ReplaceAll(arg, "{index_url}", plan.indexURL))
	}
	cmd := exec.CommandContext(ctx, exe, rest...)
	cmd.Dir = plan.dir
	cmd.Env = providerEnv(plan)
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &out, n: 64 << 10}
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("%s did not finish within %s", exe, credentialTimeout)
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("process %s failed with %s", exe, exit.ProcessState)
		}
		return "", fmt.Errorf("couldn't run %s", exe)
	}
	token := out.String()
	if end := strings.IndexByte(token, '\n'); end >= 0 {
		if len(token) > end+1 {
			return "", fmt.Errorf("process %s returned more than one line of output; expected a single token", exe)
		}
		token = strings.TrimSuffix(token[:end], "\r")
	}
	return token, nil
}

// limitedWriter keeps at most n bytes, so a runaway provider cannot fill
// memory.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if len(p) > l.n {
		return 0, errors.New("too much output")
	}
	l.n -= len(p)
	return l.w.Write(p)
}

// credentialProcess runs a provider program over Cargo's JSON protocol:
// it says hello, guget asks for a read credential, it answers, and guget
// closes its input. It returns the token and how long it may be kept.
func credentialProcess(ctx context.Context, plan *credentialPlan, program string, args []string) (string, time.Duration, error) {
	cmd := exec.CommandContext(ctx, program, "--cargo-plugin")
	cmd.Dir = plan.dir
	cmd.Env = providerEnv(plan)
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", 0, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", 0, err
	}
	if err := cmd.Start(); err != nil {
		return "", 0, fmt.Errorf("couldn't run %s", program)
	}
	token, keep, err := converse(bufio.NewReader(io.LimitReader(stdout, 1<<20)), stdin, plan, args)
	stdin.Close()
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		if ctx.Err() == context.DeadlineExceeded {
			return "", 0, fmt.Errorf("%s did not answer within %s", program, credentialTimeout)
		}
		return "", 0, err
	}
	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", 0, fmt.Errorf("process %s failed with %s", program, exit.ProcessState)
		}
		return "", 0, fmt.Errorf("process %s failed", program)
	}
	return token, keep, nil
}

// converse speaks the protocol's get exchange.
func converse(out *bufio.Reader, in io.Writer, plan *credentialPlan, args []string) (string, time.Duration, error) {
	line, err := out.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return "", 0, errors.New("the provider sent no hello")
	}
	var hello struct {
		V []int `json:"v"`
	}
	if json.Unmarshal(line, &hello) != nil {
		return "", 0, errors.New("the provider's hello is not JSON")
	}
	supported := false
	for _, v := range hello.V {
		supported = supported || v == 1
	}
	if !supported {
		return "", 0, fmt.Errorf("the provider supports protocol versions %v, and guget supports 1", hello.V)
	}
	type registry struct {
		IndexURL string `json:"index-url"`
		Name     string `json:"name,omitempty"`
	}
	request := struct {
		V         int      `json:"v"`
		Registry  registry `json:"registry"`
		Kind      string   `json:"kind"`
		Operation string   `json:"operation"`
		Args      []string `json:"args,omitempty"`
	}{1, registry{plan.indexURL, plan.name}, "get", "read", args}
	data, _ := json.Marshal(request)
	if _, err := in.Write(append(data, '\n')); err != nil {
		return "", 0, errors.New("couldn't write to the provider")
	}
	line, err = out.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return "", 0, errors.New("the provider sent no response")
	}
	var response struct {
		Ok *struct {
			Kind       string `json:"kind"`
			Token      string `json:"token"`
			Cache      string `json:"cache"`
			Expiration int64  `json:"expiration"`
		} `json:"Ok"`
		Err *struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
		} `json:"Err"`
	}
	if json.Unmarshal(line, &response) != nil {
		return "", 0, errors.New("the provider's response is not JSON")
	}
	switch {
	case response.Err != nil:
		switch response.Err.Kind {
		case "not-found":
			return "", 0, errProviderNotFound
		case "url-not-supported":
			return "", 0, errURLNotSupported
		case "other":
			if response.Err.Message != "" {
				return "", 0, fmt.Errorf("the provider reported: %s", response.Err.Message)
			}
		}
		return "", 0, fmt.Errorf("the provider reported %s", response.Err.Kind)
	case response.Ok == nil || response.Ok.Kind != "get":
		return "", 0, errors.New("the provider gave an unexpected response")
	}
	keep := cacheTTL
	switch response.Ok.Cache {
	case "never":
		keep = 0
	case "expires":
		// Cargo stops using a token a minute before it expires.
		keep = min(keep, time.Until(time.Unix(response.Ok.Expiration, 0))-time.Minute)
		if keep < 0 {
			keep = 0
		}
	}
	return response.Ok.Token, keep, nil
}

// credentials holds what provider programs answered. Callers asking at
// once share one run.
type credentials struct {
	mu      sync.Mutex
	entries map[string]*credEntry
	now     func() time.Time
}

type credEntry struct {
	done    chan struct{}
	token   string
	err     error
	expires time.Time
}

func newCredentials() *credentials {
	return &credentials{entries: map[string]*credEntry{}, now: time.Now}
}

func (c *credentials) get(ctx context.Context, key string, load func(context.Context) (string, time.Duration, error)) (string, error) {
	c.mu.Lock()
	if e, ok := c.entries[key]; ok {
		select {
		case <-e.done:
			if c.now().Before(e.expires) {
				c.mu.Unlock()
				return e.token, e.err
			}
		default:
			c.mu.Unlock()
			select {
			case <-e.done:
				return e.token, e.err
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}
	e := &credEntry{done: make(chan struct{})}
	c.entries[key] = e
	c.mu.Unlock()

	token, keep, err := load(ctx)
	c.mu.Lock()
	e.token, e.err = token, err
	switch {
	case fetch.IsContext(err) || ctx.Err() != nil:
		delete(c.entries, key)
	case err != nil:
		e.expires = c.now().Add(time.Minute)
	default:
		e.expires = c.now().Add(keep)
	}
	close(e.done)
	c.mu.Unlock()
	return token, err
}

// has reports whether key holds a credential that is still good.
func (c *credentials) has(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return false
	}
	select {
	case <-e.done:
		return e.err == nil && e.token != "" && c.now().Before(e.expires)
	default:
		return false
	}
}

// authenticated reports whether guget has a credential for the plan without
// running anything: one cargo:token finds, or one a provider program gave
// earlier and that is still good. Without a configured provider it is
// false, since Cargo then sends no token to a registry that requires one.
func (a *Adapter) authenticated(plan *credentialPlan) bool {
	if plan == nil || !plan.configured {
		return false // Cargo sends no token without a configured provider
	}
	for _, p := range plan.providers {
		switch {
		case p.argv[0] == "cargo:token":
			if plan.token != "" {
				return true
			}
		case builtInProviders[p.argv[0]] && p.argv[0] != "cargo:token-from-stdout":
			// a keyring guget does not read, or another platform's
		default:
			return a.creds.has(plan.indexURL + "\x00" + plan.name + "\x00" + strings.Join(p.argv, "\x00"))
		}
	}
	return false
}
