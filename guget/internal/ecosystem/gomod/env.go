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
	value := e.proxy
	if value == "" {
		value = e.get("GOPROXY")
	}
	if value == "" {
		value = DefaultProxy
	}
	first := ""
	for _, entry := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '|' }) {
		entry = strings.TrimSpace(entry)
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

func (e *goEnv) netrcPath() string {
	if p := e.lookup("NETRC"); p != "" {
		return p
	}
	home := e.lookup("HOME")
	name := ".netrc"
	if runtime.GOOS == "windows" {
		if home == "" {
			home = e.lookup("USERPROFILE")
		}
		name = "_netrc"
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, name)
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
