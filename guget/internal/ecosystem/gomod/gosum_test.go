package gomod

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/note"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// fetchFrom reads one document the handler serves.
func fetchFrom(t *testing.T, h http.Handler, path string) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d", path, rec.Code)
	}
	return rec.Body.Bytes()
}

// sumLines is the go.sum lines of path@version as proxy serves it.
func sumLines(t *testing.T, proxy http.Handler, path, version string) string {
	escaped, _ := module.EscapePath(path)
	zipData := fetchFrom(t, proxy, "/"+escaped+"/@v/"+version+".zip")
	z, err := openModuleZip(module.Version{Path: path, Version: version}, zipData)
	if err != nil {
		t.Fatal(err)
	}
	zh, err := z.hash()
	if err != nil {
		t.Fatal(err)
	}
	mh, err := goModHash(fetchFrom(t, proxy, "/"+escaped+"/@v/"+version+".mod"))
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s %s %s\n%s %s/go.mod %s\n", path, version, zh, path, version, mh)
}

// sumDBServer is a checksum database for proxy's modules; lie replaces
// the hashes of one module version.
type sumDBServer struct {
	handler http.Handler
	vkey    string
	mu      sync.Mutex
	asked   []string
}

func newSumDBServer(t *testing.T, proxy http.Handler, lie string) *sumDBServer {
	skey, vkey, err := note.GenerateKey(rand.Reader, "sum.test")
	if err != nil {
		t.Fatal(err)
	}
	s := &sumDBServer{vkey: vkey}
	ts := sumdb.NewTestServer(skey, func(path, vers string) ([]byte, error) {
		s.mu.Lock()
		s.asked = append(s.asked, path+"@"+vers)
		s.mu.Unlock()
		if path+"@"+vers == lie {
			return []byte(fmt.Sprintf("%s %s h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n%s %s/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n", path, vers, path, vers)), nil
		}
		return []byte(sumLines(t, proxy, path, vers)), nil
	})
	s.handler = sumdb.NewServer(ts)
	return s
}

// replayScenario sets up a recorded scenario in a new directory and returns
// it with guget's update.
func replayScenario(t *testing.T, name string, a *Adapter) (string, ecosystem.Update) {
	t.Helper()
	var sc sumScenario
	for _, s := range sumScenarios {
		if s.name == name {
			sc = s
		}
	}
	rec := filepath.Join("testdata", "gosum", name)
	beforeMod, _ := readTestdata(t, rec, "before.mod")
	beforeSum, _ := readTestdata(t, rec, "before.sum")
	dir := t.TempDir()
	writeFiles(t, dir, sc.files())
	writeFiles(t, dir, map[string]string{"go.mod": beforeMod, "go.sum": beforeSum})
	return dir, gugetEdit(t, a, sc, dir)
}

func sumDBAdapter(t *testing.T, proxyURL, gosumdb string) *Adapter {
	home := t.TempDir()
	return New(Options{Env: envOf(map[string]string{
		"GOPROXY": proxyURL, "GOSUMDB": gosumdb, "HOME": home, "GOPATH": filepath.Join(home, "gopath"),
		"GOMODCACHE": filepath.Join(home, "modcache"),
	})})
}

// New hashes are checked against the checksum database GOSUMDB names, at
// its own URL or through a proxy that proxies it.
func TestWriteLockChecksNewHashesWithTheSumDB(t *testing.T) {
	proxy := sumProxy{modules: sumUniverse()}
	want, _ := readTestdata(t, filepath.Join("testdata", "gosum", "update-direct"), "tidy.sum")
	for _, via := range []string{"url", "proxy"} {
		t.Run(via, func(t *testing.T) {
			db := newSumDBServer(t, proxy, "")
			mux := http.NewServeMux()
			mux.HandleFunc("/sumdb/sum.test/supported", func(http.ResponseWriter, *http.Request) {})
			mux.Handle("/sumdb/sum.test/", http.StripPrefix("/sumdb/sum.test", db.handler))
			mux.Handle("/", proxy)
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			directHits := 0
			dbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				directHits++
				db.handler.ServeHTTP(w, r)
			}))
			t.Cleanup(dbSrv.Close)
			gosumdb := db.vkey + " " + dbSrv.URL
			if via == "proxy" {
				gosumdb = db.vkey
			}
			a := sumDBAdapter(t, srv.URL, gosumdb)
			dir, up := replayScenario(t, "update-direct", a)
			change, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "go.sum"), up.Changes, up.Lock)
			if err != nil || !ok {
				t.Fatalf("WriteLock: ok %v, why %q, err %v", ok, why, err)
			}
			if string(change.After) != want {
				t.Fatalf("go.sum:\n%s\nwant:\n%s", change.After, want)
			}
			if strings.Join(db.asked, ",") != "example.com/a@v1.1.0" {
				t.Fatalf("the checksum database was asked for %q, want only the new version", db.asked)
			}
			if (via == "proxy") != (directHits == 0) {
				t.Fatalf("%d requests went to GOSUMDB's own URL", directHits)
			}
		})
	}
}

func TestWriteLockFailsOnAChecksumMismatch(t *testing.T) {
	proxy := sumProxy{modules: sumUniverse()}
	t.Run("sumdb", func(t *testing.T) {
		db := newSumDBServer(t, proxy, "example.com/a@v1.1.0")
		srv := httptest.NewServer(proxy)
		t.Cleanup(srv.Close)
		dbSrv := httptest.NewServer(db.handler)
		t.Cleanup(dbSrv.Close)
		a := sumDBAdapter(t, srv.URL, db.vkey+" "+dbSrv.URL)
		dir, up := replayScenario(t, "update-direct", a)
		_, _, ok, _, err := a.WriteLock(context.Background(), filepath.Join(dir, "go.sum"), up.Changes, up.Lock)
		if ok || err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("WriteLock = ok %v, err %v; want a checksum mismatch", ok, err)
		}
	})
	t.Run("go.sum", func(t *testing.T) {
		srv := httptest.NewServer(proxy)
		t.Cleanup(srv.Close)
		a := sumTestAdapter(t, srv.URL)
		dir, up := replayScenario(t, "update-direct", a)
		data, err := os.ReadFile(filepath.Join(dir, "go.sum"))
		if err != nil {
			t.Fatal(err)
		}
		sum := string(data)
		lines := strings.Split(sum, "\n")
		for i, l := range lines {
			if strings.HasPrefix(l, "example.com/b v1.0.0 ") {
				lines[i] = "example.com/b v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
			}
		}
		writeFiles(t, dir, map[string]string{"go.sum": strings.Join(lines, "\n")})
		_, _, ok, _, err := a.WriteLock(context.Background(), filepath.Join(dir, "go.sum"), up.Changes, up.Lock)
		if ok || err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("WriteLock = ok %v, err %v; want a checksum mismatch", ok, err)
		}
	})
}

// A module the module cache has extracted is read from there, with the
// hash the go command recorded, and not fetched.
func TestWriteLockReadsTheModuleCache(t *testing.T) {
	proxy := sumProxy{modules: sumUniverse()}
	var mu sync.Mutex
	var zips []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".zip") {
			mu.Lock()
			zips = append(zips, r.URL.Path)
			mu.Unlock()
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	a := sumTestAdapter(t, srv.URL)
	cache := a.env.moduleCacheDir()
	for _, m := range []module.Version{{Path: "example.com/a", Version: "v1.1.0"}, {Path: "example.com/b", Version: "v1.0.0"}, {Path: "example.com/t", Version: "v1.0.0"}} {
		files := proxy.modules[m.Path][m.Version]
		writeFiles(t, filepath.Join(cache, m.Path+"@"+m.Version), files)
		z, err := openModuleZip(m, fetchFrom(t, proxy, "/"+m.Path+"/@v/"+m.Version+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		h, err := z.hash()
		if err != nil {
			t.Fatal(err)
		}
		download := filepath.Join(cache, "cache", "download", m.Path, "@v")
		writeFiles(t, download, map[string]string{m.Version + ".ziphash": h, m.Version + ".mod": files["go.mod"]})
	}
	want, _ := readTestdata(t, filepath.Join("testdata", "gosum", "update-direct"), "tidy.sum")
	dir, up := replayScenario(t, "update-direct", a)
	change, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "go.sum"), up.Changes, up.Lock)
	if err != nil || !ok || string(change.After) != want {
		t.Fatalf("WriteLock: ok %v, why %q, err %v\n%s", ok, why, err, change.After)
	}
	if len(zips) > 0 {
		t.Fatalf("fetched %q, want the module cache", zips)
	}
}

func TestUpdateVersionPinsTheModuleForGoSum(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0")})
	a := sumTestAdapter(t, "off")
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	up, err := a.UpdateVersion(context.Background(), nil, projects[0], 0, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Lock) != 1 || up.Lock[0] != (ecosystem.LockMove{Name: "example.com/a", Version: "v1.1.0"}) {
		t.Fatalf("Lock = %+v", up.Lock)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.sum")); err == nil {
		t.Fatal("go.sum created")
	}
}
