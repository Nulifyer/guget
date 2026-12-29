//go:build integration

package libman

// Oracle tests: guget against the real libman CLI
// (Microsoft.Web.LibraryManager.Cli, `dotnet tool install
// Microsoft.Web.LibraryManager.Cli`), fully offline.
//
// LibMan's provider URLs are compiled in (https://api.cdnjs.com,
// https://data.jsdelivr.com, https://registry.npmjs.org, https://unpkg.com,
// ...), and its only network setting is a proxy. So the fake CDN is an
// HTTPS-intercepting proxy: libman reaches it through HTTPS_PROXY, trusts
// its certificate authority through SSL_CERT_FILE (which .NET reads on
// Linux), and every CDN host is answered from fakeLibraries. guget reaches
// the same handler in-process through its HTTP client.

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/edit"
)

// fakeLibrary is one library every fake provider serves.
type fakeLibrary struct {
	versions []string // in the order the providers list them
	latest   string   // npm's latest dist-tag, jsDelivr's latest tag, cdnjs's version
	files    []string
}

var fakeLibraries = map[string]fakeLibrary{
	"jquery":             {versions: []string{"3.6.0", "3.7.1"}, latest: "3.7.1", files: []string{"jquery.js", "jquery.min.js"}},
	"bootstrap":          {versions: []string{"5.3.2", "5.3.3"}, latest: "5.3.3", files: []string{"dist/css/bootstrap.css", "dist/js/bootstrap.js"}},
	"@microsoft/signalr": {versions: []string{"8.0.0"}, latest: "8.0.0", files: []string{"dist/browser/signalr.js"}},
	"lodash.js":          {versions: []string{"4.17.21"}, latest: "4.17.21", files: []string{"lodash.js"}},
	"vue":                {versions: []string{"3.4.0", "3.5.0"}, latest: "3.5.0", files: []string{"dist/vue.global.js"}},
	// Ordering: the stable target is the latest tag, not the highest version.
	"stable": {versions: []string{"1.2.0", "1.10.0", "1.9.0", "2.0.0-rc.1", "2.0.0-beta.10", "1.10.1-alpha"}, latest: "1.10.0", files: []string{"a.js"}},
	// A file moves between versions: see versionFiles.
	"moved": {versions: []string{"1.0.0", "2.0.0"}, latest: "2.0.0", files: []string{"both.js"}},
}

// versionFiles are the files of the library versions whose files differ
// from their library's.
var versionFiles = map[string][]string{
	"moved@1.0.0": {"old.js", "both.js"},
	"moved@2.0.0": {"both.js", "dist/old.js"},
}

// orderPairs are version pairs whose order guget and LibMan must agree on.
var orderPairs = [][2]string{
	{"1.10.0", "1.9.0"},
	{"2.0.0-beta.10", "2.0.0-beta.9"},
	{"2.0.0-rc.1", "2.0.0-beta.10"},
	{"1.0.0", "1.0.0-rc.1"},
	{"1.0.0-alpha.1", "1.0.0-alpha"},
	{"1.0.0-alpha.beta", "1.0.0-alpha.1"},
	{"1.0.0-beta", "1.0.0-alpha.beta"},
	{"1.0.0-a", "1.0.0-1"},
	{"10.0.0", "9.99.99"},
}

func init() {
	for i, pair := range orderPairs {
		// Both orders, in case a provider's list order decides.
		for j, versions := range [][]string{{pair[0], pair[1]}, {pair[1], pair[0]}} {
			fakeLibraries[orderName(i, j)] = fakeLibrary{versions: versions, latest: versions[0], files: []string{"a.js"}}
		}
	}
}

func orderName(i, j int) string { return "order-" + string(rune('a'+i)) + string(rune('0'+j)) }

func libraryFiles(name, version string) ([]string, bool) {
	if files, ok := versionFiles[name+"@"+version]; ok {
		return files, true
	}
	// Any other version has the files: libman update asks for the files of
	// the version a project has, which the tests make up.
	lib, ok := fakeLibraries[name]
	return lib.files, ok
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// splitAtVersion splits "name@version" at the last @.
func splitAtVersion(s string) (string, string) {
	if i := strings.LastIndex(s, "@"); i > 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// serveCDN answers for every host LibMan and guget ask, in each API's own
// format.
func serveCDN(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	switch host {
	case "api.cdnjs.com":
		rest := strings.Trim(strings.TrimPrefix(path, "/libraries"), "/")
		if rest == "" { // the catalog LibMan reads for latest versions
			var results []map[string]string
			for name, lib := range fakeLibraries {
				results = append(results, map[string]string{"name": name, "description": name, "version": lib.latest})
			}
			writeJSON(w, map[string]any{"results": results, "total": len(results)})
			return
		}
		name, version, _ := strings.Cut(rest, "/")
		lib, ok := fakeLibraries[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if version == "" {
			writeJSON(w, map[string]any{"name": name, "filename": lib.files[0], "version": lib.latest, "versions": lib.versions})
			return
		}
		files, _ := libraryFiles(name, version)
		writeJSON(w, map[string]any{"name": name, "version": version, "files": files})
	case "data.jsdelivr.com":
		rest := strings.TrimPrefix(path, "/v1/package/npm/")
		if spec, ok := strings.CutSuffix(rest, "/flat"); ok {
			files, ok := libraryFiles(splitAtVersion(spec))
			if !ok {
				http.NotFound(w, r)
				return
			}
			var list []map[string]any
			for _, f := range files {
				list = append(list, map[string]any{"name": "/" + f, "hash": "", "time": "2024-01-01T00:00:00.000Z", "size": 10})
			}
			writeJSON(w, map[string]any{"default": "/" + files[0], "files": list})
			return
		}
		lib, ok := fakeLibraries[rest]
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]any{"tags": map[string]string{"latest": lib.latest}, "versions": lib.versions})
	case "unpkg.com":
		rest := strings.TrimPrefix(path, "/")
		if r.URL.RawQuery == "meta" {
			files, ok := libraryFiles(splitAtVersion(strings.TrimSuffix(rest, "/")))
			if !ok {
				http.NotFound(w, r)
				return
			}
			var list []map[string]any
			for _, f := range files {
				list = append(list, map[string]any{"path": "/" + f, "type": "file"})
			}
			writeJSON(w, map[string]any{"path": "/", "type": "directory", "files": list})
			return
		}
		if name, ok := strings.CutSuffix(rest, "/package.json"); ok && !strings.Contains(strings.TrimPrefix(name, "@"), "@") {
			lib, ok := fakeLibraries[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, map[string]any{"name": name, "version": lib.latest})
			return
		}
		io.WriteString(w, "/* unpkg "+rest+" */\n")
	case "cdnjs.cloudflare.com", "cdn.jsdelivr.net":
		io.WriteString(w, "/* "+host+path+" */\n")
	case "registry.npmjs.org":
		name := strings.TrimPrefix(path, "/")
		if name == "-/npm/v1/security/advisories/bulk" {
			writeJSON(w, map[string]any{})
			return
		}
		if n, ok := strings.CutSuffix(name, "/latest"); ok {
			if lib, ok := fakeLibraries[n]; ok {
				writeJSON(w, map[string]any{"name": n, "version": lib.latest})
				return
			}
		}
		lib, ok := fakeLibraries[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		versions := map[string]any{}
		for _, v := range lib.versions {
			versions[v] = map[string]any{"name": name, "version": v}
		}
		writeJSON(w, map[string]any{"name": name, "dist-tags": map[string]string{"latest": lib.latest}, "versions": versions})
	default:
		http.Error(w, "the fake CDN does not serve "+host, http.StatusBadGateway)
	}
}

// fakeCDN is an HTTPS-intercepting proxy in front of serveCDN.
type fakeCDN struct {
	proxy  string // http://127.0.0.1:port
	caFile string

	mu   sync.Mutex
	seen []string // hosts libman asked for
}

type connListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *connListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *connListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func newFakeCDN(t *testing.T) *fakeCDN {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "guget fake CDN"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	f := &fakeCDN{caFile: filepath.Join(t.TempDir(), "ca.pem")}
	if err := os.WriteFile(f.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644); err != nil {
		t.Fatal(err)
	}
	var certMu sync.Mutex
	certs := map[string]*tls.Certificate{}
	getCert := func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		certMu.Lock()
		defer certMu.Unlock()
		if c := certs[hello.ServerName]; c != nil {
			return c, nil
		}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(int64(len(certs) + 2)), Subject: pkix.Name{CommonName: hello.ServerName},
			DNSNames: []string{hello.ServerName}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
		if err != nil {
			return nil, err
		}
		c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
		certs[hello.ServerName] = c
		return c, nil
	}
	tunnels := &connListener{conns: make(chan net.Conn), done: make(chan struct{})}
	server := &http.Server{Handler: http.HandlerFunc(serveCDN), TLSConfig: &tls.Config{GetCertificate: getCert}}
	go server.ServeTLS(tunnels, "", "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close(); server.Close(); tunnels.Close() })
	f.proxy = "http://" + ln.Addr().String()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil || req.Method != http.MethodConnect {
					// Plain-HTTP requests would leave the machine; refuse.
					io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
					conn.Close()
					return
				}
				f.mu.Lock()
				f.seen = append(f.seen, req.Host)
				f.mu.Unlock()
				io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
				select {
				case tunnels.conns <- conn:
				case <-tunnels.done:
					conn.Close()
				}
			}()
		}
	}()
	return f
}

// client is guget's HTTP client: every request is answered by serveCDN
// in-process, so guget sees the same data as libman.
func (f *fakeCDN) client() *http.Client {
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		r.Host = r.URL.Host
		serveCDN(rec, r)
		return rec.Result(), nil
	})}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// adapter is a guget LibMan adapter talking to the fake CDN.
func (f *fakeCDN) adapter(t *testing.T) *Adapter {
	client := f.client()
	reg := npm.New(npm.Options{HTTP: client, Home: t.TempDir(), Env: func(string) string { return "" }}).Registry()
	return New(Options{NPM: reg, HTTP: client})
}

var libmanBinary string

func requireLibman(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the fake CDN relies on SSL_CERT_FILE, which .NET reads on Linux")
	}
	path, err := exec.LookPath("libman")
	if err != nil {
		t.Skip("libman is not installed (dotnet tool install Microsoft.Web.LibraryManager.Cli)")
	}
	libmanBinary = path
}

// libman runs the real libman in dir, offline through the fake CDN, with a
// private HOME so its cache and settings stay in the test. libman exits 0
// even when an operation fails, so its output is checked for errors.
func (f *fakeCDN) libman(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return f.run(t, dir, false, args...)
}

func (f *fakeCDN) run(t *testing.T, dir string, fail bool, args ...string) string {
	t.Helper()
	home := filepath.Join(dir, "..", filepath.Base(dir)+".home")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, libmanBinary, args...)
	cmd.Dir = dir
	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "HOME", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "DOTNET_CLI_HOME",
			"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR":
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "HOME="+home, "XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"DOTNET_CLI_HOME="+home, "DOTNET_NOLOGO=1", "DOTNET_CLI_TELEMETRY_OPTOUT=1",
		"HTTPS_PROXY="+f.proxy, "HTTP_PROXY="+f.proxy, "https_proxy="+f.proxy, "http_proxy="+f.proxy,
		"SSL_CERT_FILE="+f.caFile)
	out, err := cmd.CombinedOutput()
	if err != nil || regexp.MustCompile(`\[LIB\d+\]|Failed|with errors`).Match(out) {
		if fail {
			return string(out)
		}
		t.Fatalf("libman %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	if fail {
		t.Fatalf("libman %s in %s succeeded:\n%s", strings.Join(args, " "), dir, out)
	}
	return string(out)
}

// libmanFails runs libman as f.libman does, expecting it to fail, and
// returns its output.
func (f *fakeCDN) libmanFails(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return f.run(t, dir, true, args...)
}

// workdir makes an empty project folder with a wwwroot, as an ASP.NET Core
// project has.
func workdir(t *testing.T, manifest string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "Web")
	if err := os.MkdirAll(filepath.Join(dir, "wwwroot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if manifest != "" {
		if err := os.WriteFile(filepath.Join(dir, "libman.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func loadProject(t *testing.T, a *Adapter, dir string) ecosystem.Project {
	t.Helper()
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "libman.json")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("Load = %+v, %q", projects, warnings)
	}
	return projects[0]
}

func apply(t *testing.T, changes ...edit.Change) {
	t.Helper()
	plan, err := edit.NewPlan(changes...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.ApplyContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// sameJSON reports whether a and b, read as LibMan reads them (comments and
// trailing commas allowed), hold the same values.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var va, vb any
	if err := json.Unmarshal(stripJSONC([]byte(a)), &va); err != nil {
		t.Fatalf("%v in\n%s", err, a)
	}
	if err := json.Unmarshal(stripJSONC([]byte(b)), &vb); err != nil {
		t.Fatalf("%v in\n%s", err, b)
	}
	return reflect.DeepEqual(va, vb)
}

// restore runs the project's refreshCommands (libman restore) on guget's
// file and checks every library's files arrived, which is libman accepting
// the file.
func (f *fakeCDN) restore(t *testing.T, dir string) {
	t.Helper()
	a := New(Options{})
	project := loadProject(t, a, dir)
	commands, ok := a.refreshCommands(project, nil)
	if !ok || len(commands) != 1 {
		t.Fatalf("refreshCommands = %+v, %v", commands, ok)
	}
	command := commands[0]
	if command.Argv[0] != "libman" || len(command.Env) != 0 || command.Dir != dir {
		t.Fatalf("refreshCommands = %+v; want libman, run in %s", command, dir)
	}
	// f.libman runs the libman on PATH, the program Argv names, offline.
	out := f.libman(t, command.Dir, command.Argv[1:]...)
	_, defaultDestination := defaults(project)
	data, _ := os.ReadFile(project.Manifest)
	var m manifestFile
	_ = json.Unmarshal(stripJSONC(data), &m)
	for _, lib := range m.Libraries {
		name, version := splitLibrary(lib.Library)
		files, ok := libraryFiles(name, version)
		if !ok {
			continue // filesystem
		}
		if len(lib.Files) > 0 {
			files = lib.Files
		}
		dest := lib.Destination
		if dest == "" {
			dest = defaultDestination
		}
		for _, file := range files {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(dest), filepath.FromSlash(file))); err != nil {
				t.Errorf("libman restore did not write %s of %s: %v\n%s", file, lib.Library, err, out)
			}
		}
	}
}

// libmanCanonical makes a libman.json the way libman itself writes it:
// libman init, then libman install for each library.
func (f *fakeCDN) libmanCanonical(t *testing.T, provider string, installs ...[]string) string {
	t.Helper()
	dir := workdir(t, "")
	f.libman(t, dir, "init", "--default-provider", provider)
	for _, args := range installs {
		f.libman(t, dir, append([]string{"install"}, args...)...)
	}
	return read(t, filepath.Join(dir, "libman.json"))
}

func TestOracleAddMatchesLibmanInstall(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	canonical := f.libmanCanonical(t, "cdnjs", []string{"jquery@3.7.1", "--destination", "wwwroot/lib/jquery"})
	trailingSlash := f.libmanCanonical(t, "cdnjs", []string{"jquery@3.7.1", "--destination", "wwwroot/lib/jquery/"})
	cases := []struct {
		name, manifest, lib, version, source string
		exact                                bool
	}{
		// source is the provider; "" is the default, as AddDependency.
		{"non-default provider unpkg", canonical, "bootstrap", "5.3.3", "unpkg", true},
		{"non-default provider jsdelivr, scoped", canonical, "@microsoft/signalr", "8.0.0", "jsdelivr", true},
		{"default provider named", canonical, "lodash.js", "4.17.21", "cdnjs", true},
		{"default provider by empty source", trailingSlash, "vue", "3.5.0", "", true},
		{"empty libraries", "{\n  \"version\": \"3.0\",\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": []\n}", "jquery", "3.7.1", "cdnjs", true},
		{"no default provider", "{\n  \"version\": \"1.0\",\n  \"libraries\": []\n}", "vue", "3.4.0", "unpkg", true},
		{"default destination", "{\n  \"version\": \"1.0\",\n  \"defaultProvider\": \"unpkg\",\n  \"defaultDestination\": \"wwwroot/lib/vendor\",\n  \"libraries\": []\n}", "bootstrap", "5.3.2", "unpkg", true},
		// libman rewrites these files in its own layout; guget keeps theirs,
		// so the values are compared.
		{"tabs CRLF comments", "{\r\n\t// libraries\r\n\t\"version\": \"1.0\",\r\n\t\"defaultProvider\": \"cdnjs\",\r\n\t\"libraries\": [\r\n\t\t{\r\n\t\t\t\"library\": \"jquery@3.6.0\",\r\n\t\t\t\"destination\": \"wwwroot/lib/jquery/\",\r\n\t\t},\r\n\t]\r\n}\r\n", "bootstrap", "5.3.3", "jsdelivr", false},
		{"one line objects", "{\"version\":\"1.0\",\"defaultProvider\":\"cdnjs\",\"libraries\":[\n  {\"library\":\"jquery@3.6.0\",\"destination\":\"wwwroot/lib/jquery\"}\n]}", "vue", "3.5.0", "unpkg", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := f.adapter(t)
			guget := workdir(t, c.manifest)
			var changes []edit.Change
			var err error
			if c.source == "" {
				changes, err = a.AddDependency(context.Background(), nil, loadProject(t, a, guget), c.lib, c.version, "library")
			} else {
				changes, err = a.AddDependencySource(context.Background(), nil, loadProject(t, a, guget), c.lib, c.version, "library", c.source)
			}
			if err != nil {
				t.Fatal(err)
			}
			apply(t, changes...)
			got := read(t, filepath.Join(guget, "libman.json"))

			tool := workdir(t, c.manifest)
			args := []string{"install", c.lib + "@" + c.version}
			if c.source != "" {
				args = append(args, "--provider", c.source)
			}
			// libman needs a destination guget chose itself; pass the same.
			var written manifestFile
			_ = json.Unmarshal(stripJSONC([]byte(got)), &written)
			if dest := written.Libraries[len(written.Libraries)-1].Destination; dest != "" {
				args = append(args, "--destination", dest)
			}
			f.libman(t, tool, args...)
			want := read(t, filepath.Join(tool, "libman.json"))

			if c.exact && got != want {
				t.Errorf("guget wrote\n%s\nlibman wrote\n%s", got, want)
			}
			if !sameJSON(t, got, want) {
				t.Errorf("guget's values differ from libman's:\n%s\nlibman wrote\n%s", got, want)
			}
			f.restore(t, guget)
			// The restored files are the library's own, not a vendored copy.
			if p := loadProject(t, a, guget); slices.ContainsFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Kind == "vendored" }) {
				t.Errorf("after restore, Load reports vendored copies: %+v", p.Dependencies)
			}
		})
	}
}

func TestOracleRemoveMatchesLibmanUninstall(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	canonical := f.libmanCanonical(t, "cdnjs",
		[]string{"jquery@3.7.1", "--destination", "wwwroot/lib/jquery"},
		[]string{"bootstrap@5.3.3", "--provider", "unpkg", "--destination", "wwwroot/lib/bootstrap", "--files", "dist/css/bootstrap.css"},
		[]string{"@microsoft/signalr@8.0.0", "--provider", "jsdelivr", "--destination", "wwwroot/lib/microsoft/signalr"})
	tabs := strings.ReplaceAll(strings.ReplaceAll(canonical, "  ", "\t"), "\n", "\r\n")
	only := f.libmanCanonical(t, "unpkg", []string{"vue@3.5.0", "--destination", "wwwroot/lib/vue"})
	cases := []struct {
		name, manifest, lib string
		exact               bool
	}{
		{"first", canonical, "jquery@3.7.1", true},
		{"middle with files", canonical, "bootstrap@5.3.3", true},
		{"last", canonical, "@microsoft/signalr@8.0.0", true},
		{"only", only, "vue@3.5.0", true},
		{"tabs CRLF", tabs, "bootstrap@5.3.3", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := f.adapter(t)
			guget := workdir(t, c.manifest)
			project := loadProject(t, a, guget)
			name, _ := splitLibrary(c.lib)
			index := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name })
			changes, err := a.RemoveDependency(context.Background(), nil, project, index)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, changes...)
			got := read(t, filepath.Join(guget, "libman.json"))

			tool := workdir(t, c.manifest)
			f.libman(t, tool, "restore")
			f.libman(t, tool, "uninstall", c.lib)
			want := read(t, filepath.Join(tool, "libman.json"))
			if c.exact && got != want {
				t.Errorf("guget wrote\n%s\nlibman wrote\n%s", got, want)
			}
			if !sameJSON(t, got, want) {
				t.Errorf("guget's values differ from libman's:\n%s\nlibman wrote\n%s", got, want)
			}
			f.restore(t, guget)
		})
	}
}

func TestOracleUpdateMatchesLibmanUpdateTo(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	canonical := f.libmanCanonical(t, "cdnjs",
		[]string{"jquery@3.7.1", "--destination", "wwwroot/lib/jquery"},
		[]string{"bootstrap@5.3.3", "--provider", "unpkg", "--destination", "wwwroot/lib/bootstrap"},
		[]string{"vue@3.5.0", "--provider", "jsdelivr", "--destination", "wwwroot/lib/vue"})
	for _, c := range []struct{ name, version string }{{"jquery", "3.6.0"}, {"bootstrap", "5.3.2"}, {"vue", "3.4.0"}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := f.adapter(t)
			guget := workdir(t, canonical)
			project := loadProject(t, a, guget)
			index := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == c.name })
			spec, _ := a.Versioning().Rewrite(project.Dependencies[index].Spec, c.version)
			change, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, index, spec))
			if err != nil {
				t.Fatal(err)
			}
			apply(t, change)
			got := read(t, filepath.Join(guget, "libman.json"))

			tool := workdir(t, canonical)
			f.libman(t, tool, "restore")
			f.libman(t, tool, "update", c.name, "--to", c.version)
			if want := read(t, filepath.Join(tool, "libman.json")); got != want {
				t.Errorf("guget wrote\n%s\nlibman wrote\n%s", got, want)
			}
			f.restore(t, guget)
		})
	}
}

var updateTarget = regexp.MustCompile(`updated to latest version "([^"]+)"`)

// libmanLatest is the version `libman update` would move name@current to,
// or current when libman finds nothing newer.
func (f *fakeCDN) libmanLatest(t *testing.T, provider, name, current string, pre bool) string {
	t.Helper()
	dir := workdir(t, `{"version":"3.0","defaultProvider":"`+provider+`","libraries":[{"library":"`+name+`@`+current+`","destination":"lib"}]}`)
	args := []string{"update", name, "--whatif"}
	if pre {
		args = append(args, "--pre")
	}
	out := f.libman(t, dir, args...)
	if strings.Contains(out, "is already up to date") {
		return current
	}
	m := updateTarget.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no update target in\n%s", out)
	}
	return m[1]
}

// libmanOrders are the pairs LibMan orders differently from guget, and the
// version LibMan takes as newer. LibMan 3.0 compares prerelease tags as
// strings, so it ranks 2.0.0-beta.9 above 2.0.0-beta.10 and even offers
// beta.9 as an update from beta.10. SemVer and npm compare the numeric part
// as a number; guget keeps that order, which is the one the packages'
// publishers use.
var libmanOrders = map[[2]string]string{
	{"2.0.0-beta.10", "2.0.0-beta.9"}: "2.0.0-beta.9",
}

// TestOracleVersionOrder checks guget orders versions as LibMan does: the
// newest version Package lists first is what `libman update --pre` picks,
// and Versioning().Compare agrees, except for the pairs in libmanOrders.
func TestOracleVersionOrder(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	for i, pair := range orderPairs {
		for j := range 2 {
			name := orderName(i, j)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				a := f.adapter(t)
				// cdnjs refuses a version it does not list, so the project
				// has the older of the pair.
				picked := f.libmanLatest(t, "cdnjs", name, pair[1], true)
				if quirk, ok := libmanOrders[pair]; ok {
					if picked != quirk {
						t.Errorf("%v: libman update --pre now picks %s; LibMan fixed its order, so drop it from libmanOrders", pair, picked)
					}
					picked = pair[0]
				}
				project := loadProject(t, a, workdir(t, `{"version":"3.0","defaultProvider":"cdnjs","libraries":[]}`))
				info, err := a.Package(context.Background(), project, name)
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Versions[0].Version; got != picked {
					t.Errorf("%v: guget lists %s first, libman update --pre picks %s", pair, got, picked)
				}
				if c, ok := a.Versioning().Compare(pair[0], pair[1]); !ok || c <= 0 || picked != pair[0] {
					t.Errorf("Compare(%s, %s) = %d, %v; libman picks %s", pair[0], pair[1], c, ok, picked)
				}
			})
		}
	}
}

// TestOracleAssessLatestMatchesLibmanUpdate checks the update target guget
// reports for each provider is the version `libman update` installs.
func TestOracleAssessLatestMatchesLibmanUpdate(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	for _, provider := range cdnProviders {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			a := f.adapter(t)
			want := f.libmanLatest(t, provider, "stable", "1.2.0", false)
			project := loadProject(t, a, workdir(t, `{"defaultProvider":"`+provider+`","libraries":[{"library":"stable@1.2.0","destination":"lib"}]}`))
			got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]
			if got.Err != "" || latestFor(got) != want {
				t.Errorf("guget's latest = %q (%s), libman update picks %s", latestFor(got), got.Err, want)
			}
			if pre := f.libmanLatest(t, provider, "stable", "1.2.0", true); pre != "2.0.0-rc.1" {
				t.Errorf("libman update --pre picks %s", pre)
			}
		})
	}
}

var restoring = regexp.MustCompile(`Restoring library (\S+?)\.\.\.`)

// TestOracleGraphMatchesLibmanRestore compares Graph with the libraries
// libman restore installs. LibMan has no list command; restore names each
// library it installs.
func TestOracleGraphMatchesLibmanRestore(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	manifest := f.libmanCanonical(t, "cdnjs",
		[]string{"jquery@3.7.1", "--destination", "wwwroot/lib/jquery"},
		[]string{"bootstrap@5.3.3", "--provider", "unpkg", "--destination", "wwwroot/lib/bootstrap"},
		[]string{"@microsoft/signalr@8.0.0", "--provider", "jsdelivr", "--destination", "wwwroot/lib/microsoft/signalr"})
	dir := workdir(t, manifest)
	var want []string
	for _, m := range restoring.FindAllStringSubmatch(f.libman(t, dir, "restore"), -1) {
		want = append(want, m[1])
	}
	a := f.adapter(t)
	g, err := a.Graph(context.Background(), loadProject(t, a, dir))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range g.Nodes {
		got = append(got, n.Name+"@"+n.Version)
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(want) != 3 || !slices.Equal(got, want) || g.From != "libman.json" {
		t.Errorf("graph = %v from %s, libman restored %v", got, g.From, want)
	}
	// libman reached every provider through the fake CDN.
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, host := range []string{"api.cdnjs.com:443", "cdnjs.cloudflare.com:443", "unpkg.com:443", "data.jsdelivr.com:443", "cdn.jsdelivr.net:443"} {
		if !slices.Contains(f.seen, host) {
			t.Errorf("libman did not ask the fake CDN for %s; it asked for %v", host, f.seen)
		}
	}
}

// TestOracleFilesystemProvider removes a filesystem library as libman
// uninstall does, and refuses to list its versions.
func TestOracleFilesystemProvider(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	setup := func() string {
		dir := workdir(t, "")
		os.MkdirAll(filepath.Join(dir, "src", "widget"), 0o755)
		os.WriteFile(filepath.Join(dir, "src", "widget", "widget.js"), []byte("widget()"), 0o644)
		f.libman(t, dir, "init", "--default-provider", "cdnjs")
		f.libman(t, dir, "install", "jquery@3.7.1", "--destination", "wwwroot/lib/jquery")
		f.libman(t, dir, "install", "src/widget/", "--provider", "filesystem", "--destination", "wwwroot/lib/widget")
		return dir
	}
	guget, tool := setup(), setup()
	a := f.adapter(t)
	project := loadProject(t, a, guget)
	index := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Source == ProviderFileSystem })
	if index < 0 {
		t.Fatalf("no filesystem library in %+v", project.Dependencies)
	}
	dep := project.Dependencies[index]
	if _, err := a.Package(context.Background(), project, dep.Name); err == nil {
		t.Error("Package listed versions for a filesystem library")
	}
	changes, err := a.RemoveDependency(context.Background(), nil, project, index)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, changes...)
	f.libman(t, tool, "uninstall", dep.Name)
	if got, want := read(t, filepath.Join(guget, "libman.json")), read(t, filepath.Join(tool, "libman.json")); got != want {
		t.Errorf("guget wrote\n%s\nlibman wrote\n%s", got, want)
	}
	f.restore(t, guget)
}

// TestOracleLoadReadsWhatLibmanAccepts: libman restores a libman.json with
// comments and trailing commas, so guget must read it too.
func TestOracleLoadReadsWhatLibmanAccepts(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	dir := workdir(t, "{\n  // vendored scripts\n  \"version\": \"1.0\",\n  \"defaultProvider\": \"cdnjs\",\n  \"libraries\": [\n    {\n      \"library\": \"jquery@3.7.1\", /* pinned */\n      \"destination\": \"wwwroot/lib/jquery\",\n    },\n  ],\n}")
	f.restore(t, dir)
	project := loadProject(t, New(Options{}), dir)
	if len(project.Dependencies) != 1 || project.Dependencies[0].Resolved != "3.7.1" {
		t.Errorf("dependencies = %+v", project.Dependencies)
	}
}

// tree lists every file and folder below dir but libman.json, as slash
// paths.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if rel != "." && rel != "libman.json" {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// templated uses LibMan 3.0's destination templates and fileMappings, and
// libraries that take every file, globs, and literal files.
const templated = `{
  "version": "3.0",
  "defaultProvider": "cdnjs",
  "defaultDestination": "wwwroot/lib/[Name]",
  "libraries": [
    {"library": "jquery@3.7.1"},
    {"provider": "unpkg", "library": "@microsoft/signalr@8.0.0"},
    {"provider": "jsdelivr", "library": "bootstrap@5.3.3", "fileMappings": [
      {"root": "dist/js", "destination": "wwwroot/lib/bootstrap-js"},
      {"root": "dist", "files": ["css/*.css"]}
    ]},
    {"library": "vue@3.5.0", "files": ["dist/*.js", "*.map"]},
    {"provider": "jsdelivr", "library": "lodash.js@4.17.21", "files": ["lodash.min.js"]}
  ]
}`

// TestOracleRemoveDeletesWhatLibmanUninstallDeletes restores the same
// libraries with libman in two folders, removes one with guget in the
// first and with libman uninstall in the second, and compares what is left
// on disk. Before that, guget must list no restored folder as vendored.
func TestOracleRemoveDeletesWhatLibmanUninstallDeletes(t *testing.T) {
	requireLibman(t)
	isolateLocks(t)
	f := newFakeCDN(t)
	for _, lib := range []string{"jquery@3.7.1", "@microsoft/signalr@8.0.0", "bootstrap@5.3.3", "vue@3.5.0", "lodash.js@4.17.21"} {
		t.Run(lib, func(t *testing.T) {
			guget, tool := workdir(t, templated), workdir(t, templated)
			for _, dir := range []string{guget, tool} {
				f.libman(t, dir, "restore")
				// A file libman did not install stays.
				os.WriteFile(filepath.Join(dir, "wwwroot", "lib", "jquery", "mine.js"), []byte("mine"), 0o644)
			}
			os.WriteFile(filepath.Join(guget, "Web.csproj"), []byte("<Project/>"), 0o644)
			a := f.adapter(t)
			projects, warnings := a.Load(guget, []string{filepath.Join(guget, "libman.json"), filepath.Join(guget, "Web.csproj")})
			if len(projects) != 1 || len(warnings) > 0 {
				t.Fatalf("Load = %+v, %v", projects, warnings)
			}
			project := projects[0]
			for _, d := range project.Dependencies {
				if d.Kind == "vendored" {
					t.Errorf("%s restored by libman is listed as vendored", d.Name)
				}
			}
			name, _ := splitLibrary(lib)
			index := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name })
			changes, err := a.RemoveDependency(context.Background(), nil, project, index)
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) < 2 {
				t.Errorf("guget deletes no file of %s", lib)
			}
			apply(t, changes...)
			os.Remove(filepath.Join(guget, "Web.csproj"))
			f.libman(t, tool, "uninstall", lib)
			if got, want := tree(t, guget), tree(t, tool); !slices.Equal(got, want) {
				t.Errorf("guget left\n%s\nlibman left\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if got, want := read(t, filepath.Join(guget, "libman.json")), read(t, filepath.Join(tool, "libman.json")); !sameJSON(t, got, want) {
				t.Errorf("guget wrote\n%s\nlibman wrote\n%s", got, want)
			}
		})
	}
}

// TestOracleUpdateRefusesFilesLibmanRefuses moves a library to a version
// that lacks a file its entry names, which libman update refuses with
// LIB018, and to one that has them all.
func TestOracleUpdateRefusesFilesLibmanRefuses(t *testing.T) {
	requireLibman(t)
	f := newFakeCDN(t)
	for _, provider := range cdnProviders {
		for _, c := range []struct {
			files   string
			missing string // empty when the update succeeds
		}{
			{`["old.js"]`, "old.js"},
			// A glob matching nothing is skipped.
			{`["both.js", "*.map"]`, ""},
		} {
			t.Run(provider+" "+c.files, func(t *testing.T) {
				t.Parallel()
				manifest := `{"version":"3.0","defaultProvider":"` + provider + `","libraries":[{"library":"moved@1.0.0","destination":"wwwroot/lib/moved","files":` + c.files + `}]}`
				tool := workdir(t, manifest)
				f.libman(t, tool, "restore")
				a := f.adapter(t)
				guget := workdir(t, manifest)
				project := loadProject(t, a, guget)
				change, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, 0, "2.0.0"))
				if c.missing != "" {
					out := f.libmanFails(t, tool, "update", "moved", "--to", "2.0.0")
					if !strings.Contains(out, "LIB018") || !strings.Contains(out, c.missing) {
						t.Errorf("libman update did not refuse with LIB018:\n%s", out)
					}
					if err == nil || !strings.Contains(err.Error(), "does not have "+c.missing) {
						t.Errorf("guget's UpdateVersion = %v; libman refused:\n%s", err, out)
					}
					return
				}
				f.libman(t, tool, "update", "moved", "--to", "2.0.0")
				if err != nil {
					t.Fatalf("guget refused what libman update accepts: %v", err)
				}
				if !strings.Contains(string(change.After), `"moved@2.0.0"`) || !strings.Contains(read(t, filepath.Join(tool, "libman.json")), "moved@2.0.0") {
					t.Errorf("guget wrote\n%s\nlibman wrote\n%s", change.After, read(t, filepath.Join(tool, "libman.json")))
				}
			})
		}
	}
}
