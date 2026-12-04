package gomod

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"golang.org/x/mod/module"
)

// DefaultProxy is the GOPROXY the go command uses when none is set.
const DefaultProxy = "https://proxy.golang.org,direct"

// Sources for modules guget does not fetch through a proxy.
const (
	SourceDirect = "direct" // private, or GOPROXY names no proxy
	SourceOff    = "off"    // GOPROXY=off
)

// goEnv is the go command's configuration that decides where a module is
// fetched from: the process environment, then the go env file.
type goEnv struct {
	lookup   func(string) string
	proxy    string // Options.Proxy
	realEnv  bool   // lookup is os.Getenv
	fileOnce sync.Once
	file     map[string]string
}

func newGoEnv(opts Options) *goEnv {
	e := &goEnv{lookup: opts.Env, proxy: opts.Proxy}
	if e.lookup == nil {
		e.lookup, e.realEnv = os.Getenv, true
	}
	return e
}

// get reads a go setting: the environment wins over the go env file, as with
// the go command.
func (e *goEnv) get(key string) string {
	if v := e.lookup(key); v != "" {
		return v
	}
	e.fileOnce.Do(e.readFile)
	return e.file[key]
}

// origin names where a go setting came from: the environment variable, the
// go env file, or "" when it is unset.
func (e *goEnv) origin(key string) string {
	if key == "GOPROXY" && e.proxy != "" {
		return key
	}
	if e.lookup(key) != "" {
		return key
	}
	e.fileOnce.Do(e.readFile)
	if e.file[key] != "" {
		return e.filePath()
	}
	return ""
}

// proxyList is the GOPROXY setting in effect.
func (e *goEnv) proxyList() string {
	value := e.proxy
	if value == "" {
		value = e.get("GOPROXY")
	}
	if value == "" {
		value = DefaultProxy
	}
	return value
}

// filePath is the go env file this adapter reads, or "" when it reads none.
func (e *goEnv) filePath() string {
	path := e.lookup("GOENV")
	if path == "off" {
		return ""
	}
	if path == "" {
		if !e.realEnv {
			return ""
		}
		dir, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		path = filepath.Join(dir, "go", "env")
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return path
}

func (e *goEnv) readFile() {
	e.file = map[string]string{}
	path := e.filePath()
	if path == "" {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		key, value, ok := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		if ok && key != "" && !strings.HasPrefix(key, "#") {
			e.file[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
}

// route is where guget asks about a module: the proxy URL, or the reason it
// does not ask.
type route struct {
	// proxy is the base URL requests go to, with any credentials GOPROXY
	// gave it. It never leaves the adapter.
	proxy string
	// reason is Assessment.Err when there is no proxy to ask.
	reason string
	// why is the short form of reason, for saying advisories went unchecked.
	why string
	// source is Dependency.Source: the proxy without credentials, or
	// "direct" or "off".
	source string
}

func (e *goEnv) route(path string) route {
	if pattern, setting := e.privatePatterns(); pattern != "" && module.MatchPrefixPatterns(pattern, path) {
		why := "private module (" + setting + ")"
		return route{source: SourceDirect, reason: why + "; guget does not fetch it", why: why}
	}
	first := ""
	for _, entry := range proxyEntries(e.proxyList()) {
		if first == "" {
			first = entry
		}
		if u := proxyURL(entry); u != "" {
			return route{proxy: u, source: redact(u)}
		}
	}
	if first == "off" {
		return route{source: SourceOff, reason: "GOPROXY=off; guget asks module proxies only", why: "GOPROXY=off"}
	}
	return route{source: SourceDirect, reason: "GOPROXY names no module proxy; guget asks module proxies only", why: "GOPROXY names no module proxy"}
}

// proxyEntries splits a GOPROXY list at its "," and "|" separators.
func proxyEntries(value string) []string {
	var out []string
	for _, entry := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '|' }) {
		if entry = strings.TrimSpace(entry); entry != "" {
			out = append(out, entry)
		}
	}
	return out
}

// redact drops the user name, password, and any secret query parameter from
// a proxy URL.
func redact(proxy string) string { return fetch.Redact(proxy) }

// proxyHost is the host of a proxy URL, for messages.
func proxyHost(proxy string) string { return fetch.Host(proxy) }

// source is Dependency.Source for a module.
func (e *goEnv) source(path string) string { return e.route(path).source }

// privatePatterns is the GONOPROXY list, which defaults to GOPRIVATE.
func (e *goEnv) privatePatterns() (pattern, setting string) {
	if v := e.get("GONOPROXY"); v != "" {
		return v, "GONOPROXY"
	}
	return e.get("GOPRIVATE"), "GOPRIVATE"
}

// proxyURL is a GOPROXY entry as an http(s) base URL, or "" for direct,
// off, file:// and anything else guget cannot ask. As in the go command,
// an entry without a scheme means https.
func proxyURL(entry string) string {
	switch {
	case entry == "" || entry == "direct" || entry == "off" || entry == "noproxy":
		return ""
	case strings.HasPrefix(entry, "https://") || strings.HasPrefix(entry, "http://"):
	case strings.Contains(entry, ":/") || filepath.IsAbs(entry):
		return ""
	default:
		entry = "https://" + entry
	}
	return strings.TrimRight(entry, "/")
}

// netrc holds credentials per machine, as the go command reads them from
// .netrc for proxies that require them (GOAUTH=netrc, the default).
type netrc map[string][2]string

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

func readNetrc(path string) netrc {
	out := netrc{}
	if path == "" {
		return out
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var machine, login, password string
	flush := func() {
		if machine != "" && login != "" {
			if _, ok := out[machine]; !ok {
				out[machine] = [2]string{login, password}
			}
		}
		machine, login, password = "", "", ""
	}
	fields := strings.Fields(string(data))
	for i := 0; i < len(fields); i++ {
		next := func() string {
			if i+1 < len(fields) {
				i++
				return fields[i]
			}
			return ""
		}
		switch fields[i] {
		case "machine":
			flush()
			machine = next()
		case "default":
			flush()
			machine = "default"
		case "login":
			login = next()
		case "password":
			password = next()
		case "macdef":
			// A macro runs to the end of the file for our purposes.
			flush()
			return out
		}
	}
	flush()
	return out
}
