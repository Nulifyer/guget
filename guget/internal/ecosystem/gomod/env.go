package gomod

import (
	"bufio"
	"errors"
	"fmt"
	goversion "go/version"
	"net/url"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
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
// fetched from: the process environment, then the go env file that `go env
// -w` writes, then $GOROOT/go.env, as cmd/go/internal/cfg.Getenv layers
// them.
type goEnv struct {
	lookup   func(string) string
	proxy    string // Options.Proxy
	realEnv  bool   // lookup is os.Getenv
	fileOnce sync.Once
	// file holds the go env file's settings, then those of $GOROOT/go.env
	// that the go env file does not set; from says which file set each.
	file   map[string]string
	from   map[string]string
	goroot string // the GOROOT whose go.env was read, or ""
}

func newGoEnv(opts Options) *goEnv {
	e := &goEnv{lookup: opts.Env, proxy: opts.Proxy}
	if e.lookup == nil {
		e.lookup, e.realEnv = os.Getenv, true
	}
	return e
}

// get reads a go setting: the environment wins over the go env file, which
// wins over $GOROOT/go.env, as with the go command. An empty environment
// variable counts as unset.
func (e *goEnv) get(key string) string {
	if v := e.lookup(key); v != "" {
		return v
	}
	e.fileOnce.Do(e.readFiles)
	return e.file[key]
}

// origin names where a go setting came from: the environment variable, the
// file that set it, or "" when it is unset.
func (e *goEnv) origin(key string) string {
	if key == "GOPROXY" && e.proxy != "" {
		return key
	}
	if e.lookup(key) != "" {
		return key
	}
	e.fileOnce.Do(e.readFiles)
	if e.file[key] != "" {
		return e.from[key]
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

// gorootEnvPath is $GOROOT/go.env, or "" when guget found no GOROOT.
func (e *goEnv) gorootEnvPath() string {
	e.fileOnce.Do(e.readFiles)
	if e.goroot == "" {
		return ""
	}
	return filepath.Join(e.goroot, "go.env")
}

func (e *goEnv) readFiles() {
	e.file, e.from = map[string]string{}, map[string]string{}
	user := e.filePath()
	readEnvFile(user, func(key, value string) {
		e.file[key], e.from[key] = value, user
	})
	e.goroot = e.findGOROOT(e.file["GOROOT"])
	if e.goroot == "" {
		return
	}
	path := filepath.Join(e.goroot, "go.env")
	readEnvFile(path, func(key, value string) {
		// The go env file wins, even where it sets a key to "".
		if _, set := e.file[key]; !set {
			e.file[key], e.from[key] = value, path
		}
	})
}

// findGOROOT follows cmd/go/internal/cfg.findGOROOT: GOROOT from the
// environment or the go env file, else the directory two (or three) levels
// above the go binary, resolving symlinks, when it holds pkg/tool. The go
// command looks above its own executable; guget looks above the `go` on PATH,
// the one the user's own commands run, and only with the real environment.
func (e *goEnv) findGOROOT(fromFile string) string {
	if v := e.lookup("GOROOT"); v != "" {
		return filepath.Clean(v)
	}
	if fromFile != "" {
		return filepath.Clean(fromFile)
	}
	if !e.realEnv {
		return ""
	}
	exe, err := exec.LookPath("go")
	if err != nil {
		return ""
	}
	if exe, err = filepath.Abs(exe); err != nil {
		return ""
	}
	candidates := []string{exe}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != exe {
		candidates = append(candidates, resolved)
	}
	for _, c := range candidates {
		for _, up := range []string{"../..", "../../.."} {
			if dir := filepath.Join(c, up); isGOROOT(dir) {
				return dir
			}
		}
	}
	return ""
}

// fixedToolchain is the version of the one go release GOTOOLCHAIN lets the
// go command run ("local", or a name without +auto or +path), or "" when it
// may switch to a newer one or the version is not known.
func (e *goEnv) fixedToolchain() string {
	switch v := e.get("GOTOOLCHAIN"); {
	case v == "", v == "auto", v == "path", strings.HasSuffix(v, "+auto"), strings.HasSuffix(v, "+path"):
		return ""
	case v != "local":
		v = strings.TrimPrefix(v, "local+")
		return goVersionOf(v)
	}
	e.fileOnce.Do(e.readFiles)
	if e.goroot == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(e.goroot, "VERSION"))
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(string(data), "\n")
	return goVersionOf(strings.TrimSpace(first))
}

// goVersionOf is the version a release name such as go1.27.5 names, or "".
func goVersionOf(name string) string {
	name, _, _ = strings.Cut(name, "-")
	name, _, _ = strings.Cut(name, " ")
	if !goversion.IsValid(name) {
		return ""
	}
	return strings.TrimPrefix(name, "go")
}

func isGOROOT(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "pkg", "tool"))
	return err == nil && info.IsDir()
}

// readEnvFile calls set for each KEY=value line of a go env file. As in the
// go command, a line whose first byte is not A-Z, such as a comment, is
// skipped.
func readEnvFile(path string, set func(key, value string)) {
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
		line := strings.TrimSpace(scanner.Text())
		key, value, ok := strings.Cut(line, "=")
		if ok && key != "" && key[0] >= 'A' && key[0] <= 'Z' {
			set(strings.TrimSpace(key), strings.TrimSpace(value))
		}
	}
}

// proxySpec is one GOPROXY entry: a proxy base URL, "direct", or "off".
type proxySpec struct {
	// url is an http(s) or file URL with any credentials GOPROXY gave it,
	// or "direct" or "off". It never leaves the adapter.
	url string
	// fallBackOnError is true when "|" follows the entry: the go command
	// then tries the next entry after any error, not only after a 404 or
	// 410.
	fallBackOnError bool
}

func (s proxySpec) isProxy() bool { return s.url != "direct" && s.url != "off" }

// parseProxyList reads a GOPROXY list as cmd/go/internal/modfetch.proxyList
// does: entries separated by "," or "|", empty ones skipped, nothing read
// after "direct" or "off", and an entry with a dot, colon, or slash but no
// scheme taken as https.
func parseProxyList(value string) ([]proxySpec, error) {
	var out []proxySpec
	for value != "" {
		var entry string
		fallBack := false
		if i := strings.IndexAny(value, ",|"); i >= 0 {
			entry, fallBack, value = value[:i], value[i] == '|', value[i+1:]
		} else {
			entry, value = value, ""
		}
		entry = strings.TrimSpace(entry)
		switch entry {
		case "":
			continue
		case "off", "direct":
			return append(out, proxySpec{url: entry}), nil
		}
		if strings.ContainsAny(entry, ".:/") && !strings.Contains(entry, ":/") && !filepath.IsAbs(entry) && !pathpkg.IsAbs(entry) {
			entry = "https://" + entry
		}
		u, err := url.Parse(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid GOPROXY entry %s", redact(entry))
		}
		switch u.Scheme {
		case "http", "https", "file":
		case "":
			return nil, fmt.Errorf("invalid GOPROXY entry %s: missing scheme", redact(entry))
		default:
			return nil, fmt.Errorf("invalid GOPROXY entry %s: scheme must be https, http, or file", redact(entry))
		}
		out = append(out, proxySpec{url: strings.TrimRight(entry, "/"), fallBackOnError: fallBack})
	}
	if len(out) == 0 {
		return nil, errors.New("GOPROXY list is not the empty string, but contains no entries")
	}
	return out, nil
}

// route is where guget asks about a module.
type route struct {
	// proxies are the GOPROXY entries guget walks for the module, in order,
	// ending with "direct" or "off" when GOPROXY does. Empty when there is
	// no proxy to ask.
	proxies []proxySpec
	// reason is Assessment.Err when there is no proxy to ask.
	reason string
	// source is Dependency.Source: the first proxy without credentials, or
	// "direct" or "off".
	source string
	// direct is true when the go command would fetch the module from its
	// repository once the proxies have not found it, and guget may then
	// look it up there (GUGET_GO_LIST).
	direct bool
}

// first is the first proxy URL r asks, or "".
func (r route) first() string {
	if len(r.proxies) > 0 && r.proxies[0].isProxy() {
		return r.proxies[0].url
	}
	return ""
}

// The reasons route gives for a module guget does not look up on purpose.
const (
	privateReason     = "private module ("
	notFetchedReason  = "); guget does not fetch it"
	notSentReason     = "); guget does not send it to the public proxy"
	noProxyReason     = "GOPROXY names no module proxy; guget asks module proxies only"
	proxyOffReason    = "GOPROXY=off; guget asks module proxies only"
	directOptInSuffix = "=1 looks it up"
)

// SkipNote words a lookup error that is one of route's deliberate skips
// for a status line: the setting that keeps guget from the module, and
// the opt-in that lifts it, as "GOPRIVATE · GUGET_GO_LIST=1 looks it up".
// ok is false for any other error, which is a failure.
func SkipNote(problem string) (note string, ok bool) {
	optIn := DirectEnv + directOptInSuffix
	if i := strings.Index(problem, privateReason); i >= 0 {
		rest := problem[i+len(privateReason):]
		for _, end := range []string{notFetchedReason, notSentReason} {
			if setting, tail, found := strings.Cut(rest, end); found && tail == "" && !strings.ContainsAny(setting, " ;") {
				return setting + " · " + optIn, true
			}
		}
	}
	switch {
	case strings.HasSuffix(problem, noProxyReason):
		return "GOPROXY names no proxy · " + optIn, true
	case strings.HasSuffix(problem, proxyOffReason):
		return "GOPROXY=off", true
	}
	return "", false
}

func (e *goEnv) route(path string) route {
	if pattern, setting := e.noProxyPatterns(); pattern != "" && module.MatchPrefixPatterns(pattern, path) {
		return route{source: SourceDirect, reason: privateReason + setting + notFetchedReason, direct: true}
	}
	specs, err := parseProxyList(e.proxyList())
	if err != nil {
		return route{source: SourceDirect, reason: err.Error()}
	}
	if setting := e.privateSetting(path); setting != "" {
		// A module GOPRIVATE or GONOSUMDB names never goes to the public
		// proxy, though the go command would fall back to it when GONOPROXY
		// lets the module through.
		kept := specs[:0:0]
		for _, s := range specs {
			if !isPublicProxy(s.url) {
				kept = append(kept, s)
			}
		}
		if len(kept) < len(specs) && (len(kept) == 0 || !kept[0].isProxy()) {
			return route{source: SourceDirect, reason: privateReason + setting + notSentReason,
				direct: len(kept) > 0 && kept[0].url == "direct"}
		}
		specs = kept
	}
	switch specs[0].url {
	case "off":
		return route{source: SourceOff, reason: proxyOffReason}
	case "direct":
		return route{source: SourceDirect, reason: noProxyReason, direct: true}
	}
	return route{proxies: specs, source: redact(specs[0].url), direct: true}
}

// redact drops the user name, password, and any secret query parameter from
// a proxy URL.
func redact(proxy string) string { return fetch.Redact(proxy) }

// proxyHost is the host of a proxy URL, for messages.
func proxyHost(proxy string) string {
	if strings.HasPrefix(proxy, "file:") {
		return redact(proxy)
	}
	return fetch.Host(proxy)
}

// source is Dependency.Source for a module.
func (e *goEnv) source(path string) string { return e.route(path).source }

// noProxyPatterns is the GONOPROXY list, which defaults to GOPRIVATE.
func (e *goEnv) noProxyPatterns() (pattern, setting string) {
	if v := e.get("GONOPROXY"); v != "" {
		return v, "GONOPROXY"
	}
	return e.get("GOPRIVATE"), "GOPRIVATE"
}

// privateSetting names the setting that makes path a private module, or ""
// when none does: GOPRIVATE, GONOSUMDB (which defaults to GOPRIVATE), or
// GONOPROXY. A private module's path never reaches OSV, pkg.go.dev, or the
// public proxy.
func (e *goEnv) privateSetting(path string) string {
	for _, key := range []string{"GOPRIVATE", "GONOSUMDB", "GONOPROXY"} {
		if pattern := e.get(key); pattern != "" && module.MatchPrefixPatterns(pattern, path) {
			return key
		}
	}
	return ""
}

// sumDB is the checksum database GOSUMDB names, by its key name
// ("sum.golang.org"), "off", or "" when GOSUMDB is unset, as it is when
// guget finds no $GOROOT/go.env to supply the default. The go command reads
// GOSUMDB as "name[+key] [url]", and sum.golang.google.cn is an alias for
// sum.golang.org (cmd/go/internal/modfetch/sumdb.go, dbDial).
func (e *goEnv) sumDB() string {
	value := strings.TrimSpace(e.get("GOSUMDB"))
	if value == "off" || value == "" {
		return value
	}
	name, _, _ := strings.Cut(strings.Fields(value)[0], "+")
	if name == "sum.golang.google.cn" {
		name = "sum.golang.org"
	}
	return name
}

// public reports whether path is a public module, whose name may go to OSV
// and pkg.go.dev: one the go command checks against the public checksum
// database, sum.golang.org, which already hears its name. servedBy is the
// proxy that answered for it, or "": a module the public proxy serves is
// public too. A module GOPRIVATE, GONOSUMDB, or GONOPROXY names never is.
func (e *goEnv) public(path, servedBy string) bool {
	if e.privateSetting(path) != "" {
		return false
	}
	return e.sumDB() == "sum.golang.org" || isPublicProxy(servedBy)
}

// notPublicReason says why public(path, servedBy) is false, for an
// AdvisoryErr after NotChecked.
func (e *goEnv) notPublicReason(path, servedBy string) string {
	if setting := e.privateSetting(path); setting != "" {
		return "private module (" + setting + ")"
	}
	switch db := e.sumDB(); {
	case servedBy == "" && db == "off":
		return "GOSUMDB=off"
	case servedBy == "" && db == "":
		return "GOSUMDB is not set"
	case servedBy == "":
		return "GOSUMDB names " + db + ", not sum.golang.org"
	case db == "off":
		return "GOSUMDB=off and " + proxyHost(servedBy) + " is not the public Go proxy"
	case db != "":
		return "GOSUMDB names " + db + " and " + proxyHost(servedBy) + " is not the public Go proxy"
	}
	return proxyHost(servedBy) + " is not the public Go proxy"
}
