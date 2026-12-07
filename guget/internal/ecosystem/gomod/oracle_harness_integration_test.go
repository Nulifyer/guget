//go:build integration

package gomod

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// oracleVersion is one version of a module the oracle proxy serves: its
// files, go.mod included, and when it was published.
type oracleVersion struct {
	time  time.Time
	files map[string]string
	// unlisted keeps the version out of @v/list, as for a pseudo-version.
	unlisted bool
}

// oracleProxy is a GOPROXY served from httptest that the real go command
// and guget both read: @v/list, .info, .mod, .zip, and @latest.
type oracleProxy struct {
	t       *testing.T
	modules map[string]map[string]oracleVersion // path -> version -> files
}

func newOracleProxy(t *testing.T, modules map[string]map[string]oracleVersion) *httptest.Server {
	srv := httptest.NewServer(&oracleProxy{t: t, modules: modules})
	t.Cleanup(srv.Close)
	return srv
}

func (p *oracleProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	escaped, rest, ok := strings.Cut(path, "/@")
	if !ok {
		http.NotFound(w, r)
		return
	}
	modPath, err := module.UnescapePath(escaped)
	versions, known := p.modules[modPath]
	if err != nil || !known {
		http.NotFound(w, r)
		return
	}
	if rest == "latest" {
		latest := ""
		for v := range versions {
			if latest == "" || semver.Compare(v, latest) > 0 {
				latest = v
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"Version": latest, "Time": versions[latest].time})
		return
	}
	file := strings.TrimPrefix(rest, "v/")
	if file == "list" {
		var list []string
		for v, ov := range versions {
			if !ov.unlisted {
				list = append(list, v)
			}
		}
		sort.Strings(list)
		w.Write([]byte(strings.Join(list, "\n") + "\n"))
		return
	}
	ext := filepath.Ext(file)
	version, err := module.UnescapeVersion(strings.TrimSuffix(file, ext))
	ov, found := versions[version]
	if err != nil || !found {
		http.NotFound(w, r)
		return
	}
	switch ext {
	case ".info":
		json.NewEncoder(w).Encode(map[string]any{"Version": version, "Time": ov.time})
	case ".mod":
		// A version without a go.mod (+incompatible) gets the one the go
		// command would synthesize.
		mod, ok := ov.files["go.mod"]
		if !ok {
			mod = "module " + modPath + "\n"
		}
		w.Write([]byte(mod))
	case ".zip":
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		names := make([]string, 0, len(ov.files))
		for name := range ov.files {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			f, err := zw.Create(modPath + "@" + version + "/" + name)
			if err != nil {
				p.t.Error(err)
				return
			}
			f.Write([]byte(ov.files[name]))
		}
		if err := zw.Close(); err != nil {
			p.t.Error(err)
			return
		}
		w.Write(buf.Bytes())
	default:
		http.NotFound(w, r)
	}
}

// goTool runs the real go command against proxy, offline and hermetic: its
// caches, HOME, and GOPATH live in temporary directories, checksums are not
// looked up, and it never downloads a toolchain.
type goTool struct {
	t     *testing.T
	env   []string
	proxy string
}

func newGoTool(t *testing.T, proxy string) *goTool {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	home := t.TempDir()
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GO") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "CGO_") {
			env = append(env, kv)
		}
	}
	env = append(env,
		"HOME="+home,
		"GOPATH="+filepath.Join(home, "gopath"),
		"GOMODCACHE="+filepath.Join(home, "modcache"),
		"GOCACHE="+filepath.Join(home, "gocache"),
		"GOENV=off",
		"GOPROXY="+proxy,
		"GONOSUMDB=*",
		"GONOSUMCHECK=1",
		"GOSUMDB=off",
		"GOPRIVATE=",
		"GONOPROXY=",
		"GOTOOLCHAIN=local",
		"GOFLAGS=-mod=mod -modcacherw",
		"CGO_ENABLED=0",
	)
	return &goTool{t: t, env: env, proxy: proxy}
}

// run runs go with args in dir; extra overrides the environment.
func (g *goTool) run(dir string, extra []string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, g.env...), extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (g *goTool) must(dir string, args ...string) string {
	g.t.Helper()
	out, err := g.run(dir, nil, args...)
	if err != nil {
		g.t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// copyDir copies the regular files of src into a new temporary directory.
func copyDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

var oracleEpoch = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

func ov(day int, files map[string]string) oracleVersion {
	return oracleVersion{time: oracleEpoch.AddDate(0, 0, day), files: files}
}

// modGraphLines are `go mod graph`'s lines, sorted, without the go and
// toolchain lines, which name no module.
func modGraphLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		from, to, _ := strings.Cut(line, " ")
		skip := false
		for _, s := range []string{from, to} {
			path, _, _ := strings.Cut(s, "@")
			skip = skip || path == "go" || path == "toolchain"
		}
		if line != "" && !skip {
			lines = append(lines, line)
		}
	}
	sort.Strings(lines)
	return slices.Compact(lines)
}
