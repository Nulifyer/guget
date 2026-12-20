package gomod

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/note"
)

// sumGolangOrgKey is sum.golang.org's Ed25519 verifier key, which signs
// every tree the database publishes.
const sumGolangOrgKey = "sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8"

// checksSumDB reports whether the go command checks path's hashes against
// the checksum database before it writes them to go.sum: GOSUMDB is not
// off and GONOSUMDB (which defaults to GOPRIVATE) does not name it.
func (e *goEnv) checksSumDB(path string) bool {
	if strings.TrimSpace(e.get("GOSUMDB")) == "off" {
		return false
	}
	pattern := e.get("GONOSUMDB")
	if pattern == "" {
		pattern = e.get("GOPRIVATE")
	}
	return !module.MatchPrefixPatterns(pattern, path)
}

// gopathFirst is the first GOPATH entry, $HOME/go by default.
func (e *goEnv) gopathFirst() string {
	gopath := e.get("GOPATH")
	if gopath == "" {
		home := e.lookup("HOME")
		if runtime.GOOS == "windows" {
			home = e.lookup("USERPROFILE")
		}
		if home == "" {
			return ""
		}
		return filepath.Join(home, "go")
	}
	first, _, _ := strings.Cut(gopath, string(os.PathListSeparator))
	return first
}

// sumDB looks hashes up in the checksum database GOSUMDB names, as the go
// command does (cmd/go/internal/modfetch/sumdb.go): through the first
// GOPROXY entry that proxies it, else directly. It verifies the database's
// signed tree and the record's inclusion in it (golang.org/x/mod/sumdb),
// starting from the tree the go command last saw ($GOPATH/pkg/sumdb) and
// reading the tiles it cached, and writes neither.
type sumDB struct {
	a      *Adapter
	ctx    context.Context
	name   string
	key    string
	direct string // https://name
	base   string // GOSUMDB's own URL, if it gives one

	baseOnce sync.Once
	baseErr  error

	client *sumdb.Client

	mu       sync.Mutex
	config   map[string][]byte
	cache    map[string][]byte
	security string
}

func (a *Adapter) dialSumDB(ctx context.Context) (*sumDB, error) {
	value := strings.TrimSpace(a.env.get("GOSUMDB"))
	switch value {
	case "":
		value = "sum.golang.org"
	case "sum.golang.google.cn":
		value = "sum.golang.org https://sum.golang.google.cn"
	case "off":
		return nil, errors.New("checksum database disabled by GOSUMDB=off")
	}
	fields := strings.Fields(value)
	if len(fields) > 2 {
		return nil, errors.New("invalid GOSUMDB: too many fields")
	}
	key := fields[0]
	if key == "sum.golang.org" {
		key = sumGolangOrgKey
	}
	verifier, err := note.NewVerifier(key)
	if err != nil {
		return nil, fmt.Errorf("invalid GOSUMDB: %v", err)
	}
	db := &sumDB{a: a, ctx: ctx, name: verifier.Name(), key: key, config: map[string][]byte{}, cache: map[string][]byte{}}
	direct, err := url.Parse("https://" + db.name)
	if err != nil || direct.Host == "" || strings.HasSuffix(db.name, "/") {
		return nil, fmt.Errorf("invalid sumdb name (must be host[/path]): %s", db.name)
	}
	db.direct = direct.String()
	if len(fields) == 2 {
		db.base = strings.TrimRight(fields[1], "/")
	}
	db.client = sumdb.NewClient(db)
	return db, nil
}

// lookup is the database's go.sum lines for m: its zip's and its go.mod's.
func (db *sumDB) lookup(m module.Version) ([]string, error) {
	lines, err := db.client.Lookup(m.Path, m.Version)
	db.mu.Lock()
	security := db.security
	db.mu.Unlock()
	if security != "" {
		return nil, fmt.Errorf("verifying %s@%s: %s", m.Path, m.Version, security)
	}
	if err != nil {
		return nil, fmt.Errorf("verifying %s@%s: %s: %w", m.Path, m.Version, db.name, err)
	}
	return lines, nil
}

// initBase finds how to reach the database: GOSUMDB's own URL, else the
// first GOPROXY entry that answers <proxy>/sumdb/<name>/supported, else the
// database itself once a proxy says not found, or "direct" or "off" comes.
func (db *sumDB) initBase() {
	if db.base != "" {
		return
	}
	specs, err := parseProxyList(db.a.env.proxyList())
	if err != nil {
		db.baseErr = err
		return
	}
	for _, spec := range specs {
		if !spec.isProxy() {
			break
		}
		_, err := db.a.client.get(db.ctx, spec.url+"/sumdb/"+db.name+"/supported")
		if err == nil {
			db.base = spec.url + "/sumdb/" + db.name
			return
		}
		if errors.Is(err, errNotFound) || spec.fallBackOnError {
			continue
		}
		db.baseErr = err
		return
	}
	db.base = db.direct
}

func (db *sumDB) ReadRemote(path string) ([]byte, error) {
	db.baseOnce.Do(db.initBase)
	if db.baseErr != nil {
		return nil, db.baseErr
	}
	return db.a.client.get(db.ctx, db.base+path)
}

func (db *sumDB) ReadConfig(file string) ([]byte, error) {
	if file == "key" {
		return []byte(db.key), nil
	}
	db.mu.Lock()
	data, ok := db.config[file]
	db.mu.Unlock()
	if ok {
		return data, nil
	}
	if gopath := db.a.env.gopathFirst(); gopath != "" {
		data, err := os.ReadFile(filepath.Join(gopath, "pkg", "sumdb", filepath.FromSlash(file)))
		if err == nil {
			return data, nil
		}
	}
	return []byte{}, nil
}

func (db *sumDB) WriteConfig(file string, old, new []byte) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if cur, ok := db.config[file]; ok && string(cur) != string(old) {
		return sumdb.ErrWriteConflict
	}
	db.config[file] = new
	return nil
}

func (db *sumDB) ReadCache(file string) ([]byte, error) {
	db.mu.Lock()
	data, ok := db.cache[file]
	db.mu.Unlock()
	if ok {
		return data, nil
	}
	if modcache := db.a.env.moduleCacheDir(); modcache != "" {
		data, err := os.ReadFile(filepath.Join(modcache, "cache", "download", "sumdb", filepath.FromSlash(file)))
		if err == nil && len(data) > 0 {
			return data, nil
		}
	}
	return nil, fs.ErrNotExist
}

func (db *sumDB) WriteCache(file string, data []byte) {
	db.mu.Lock()
	db.cache[file] = data
	db.mu.Unlock()
}

func (db *sumDB) Log(string) {}

func (db *sumDB) SecurityError(msg string) {
	db.mu.Lock()
	if db.security == "" {
		db.security = strings.TrimSpace(msg)
	}
	db.mu.Unlock()
}
