package main

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// allLockWorkspace is an npm project declaring alpha and gamma ^1.0.0,
// locked at 1.0.0, against a registry where both have 2.0.0. With
// refused, gamma 2.0.0 brings in delta, which the registry does not have, so
// only writing the lockfile finds out that the tree cannot be installed.
func allLockWorkspace(t *testing.T, refused bool) (root, lock, before string) {
	t.Helper()
	isolateEcosystemHome(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
			return
		}
		dist := func(name, v, extra string) string {
			return fmt.Sprintf(`{"name":%q,"version":%q%s,"dist":{"tarball":"http://%s/%s/-/%s-%s.tgz","integrity":"sha512-%s"}}`, name, v, extra, r.Host, name, name, v, v)
		}
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "alpha":
			fmt.Fprintf(w, `{"name":"alpha","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, dist("alpha", "1.0.0", ""), dist("alpha", "2.0.0", ""))
		case "gamma":
			needs := ""
			if refused {
				needs = `,"dependencies":{"delta":"^1.0.0"}`
			}
			fmt.Fprintf(w, `{"name":"gamma","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, dist("gamma", "1.0.0", ""), dist("gamma", "2.0.0", needs))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root = filepath.Join(t.TempDir(), "ws")
	mustWriteFile(t, filepath.Join(root, "package.json"), "{\n  \"name\": \"pair\",\n  \"dependencies\": {\"alpha\": \"^1.0.0\", \"gamma\": \"^1.0.0\"}\n}\n")
	lock = filepath.Join(root, "package-lock.json")
	before = fmt.Sprintf(`{"name": "pair", "lockfileVersion": 3, "requires": true, "packages": {"": {"name": "pair", "dependencies": {"alpha": "^1.0.0", "gamma": "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0", "resolved": "%[1]s/alpha/-/alpha-1.0.0.tgz"}, "node_modules/gamma": {"version": "1.0.0", "resolved": "%[1]s/gamma/-/gamma-1.0.0.tgz"}}}`, registry.URL)
	mustWriteFile(t, lock, before)
	return root, lock, before
}

// update without PACKAGE writes the lockfile once, with both moves, and
// leaves nothing behind.
func TestCLIUpdateAllWritesEachLockfileOnce(t *testing.T) {
	root, lock, before := allLockWorkspace(t, false)
	_, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
	if doc := decodePlan(t, stdout); len(doc.LockfilesBehind) != 0 || readFile(t, lock) != before {
		t.Fatalf("dry run: lockfilesBehind %+v: %s", doc.LockfilesBehind, stderr)
	}
	_, stdout, stderr = runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if doc.Status != "changed" || len(doc.LockfilesBehind) != 0 {
		t.Fatalf("status %q, lockfilesBehind %+v: %s", doc.Status, doc.LockfilesBehind, stderr)
	}
	got := readFile(t, lock)
	for _, want := range []string{"alpha-2.0.0.tgz", "gamma-2.0.0.tgz", `"alpha": "^2.0.0"`, `"gamma": "^2.0.0"`} {
		if !strings.Contains(got, want) {
			t.Errorf("package-lock.json lacks %s:\n%s", want, got)
		}
	}
	if n := strings.Count(stderr, "changed "+lock); n != 1 {
		t.Errorf("package-lock.json written %d times:\n%s", n, stderr)
	}
}

// When the lockfile cannot take every update, it is left as it was, not
// half updated, behind with the reason.
func TestCLIUpdateAllLeavesALockfileItCannotWholeAsItWas(t *testing.T) {
	root, lock, before := allLockWorkspace(t, true)
	_, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
	if doc := decodePlan(t, stdout); len(doc.LockfilesBehind) != 1 || !strings.Contains(stderr, "package-lock.json is left to restore") {
		t.Errorf("dry run: lockfilesBehind %+v:\n%s", doc.LockfilesBehind, stderr)
	}
	_, stdout, stderr = runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if got := readFile(t, lock); got != before {
		t.Errorf("package-lock.json changed:\n%s", got)
	}
	if len(doc.LockfilesBehind) != 1 || doc.LockfilesBehind[0].Lockfile != lock {
		t.Errorf("lockfilesBehind %+v", doc.LockfilesBehind)
	}
	if !strings.Contains(stderr, "package-lock.json is left to restore") {
		t.Errorf("no reason:\n%s", stderr)
	}
	manifest := readFile(t, filepath.Join(root, "package.json"))
	if !strings.Contains(manifest, `"alpha": "^2.0.0"`) || !strings.Contains(manifest, `"gamma": "^2.0.0"`) {
		t.Errorf("package.json:\n%s", manifest)
	}
}

// stopWorkspace is an npm workspace: the root declares alpha and beta, its
// member packages/cli gamma, all ^1.0.0 locked at 1.0.0 in the one
// package-lock.json, against a registry where each has 2.0.0. update --all
// takes alpha, beta, then gamma.
func stopWorkspace(t *testing.T) (root, lock, before string) {
	t.Helper()
	isolateEcosystemHome(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		dist := func(v string) string {
			return fmt.Sprintf(`{"name":%q,"version":%q,"dist":{"tarball":"http://%s/%s/-/%s-%s.tgz","integrity":"sha512-%s"}}`, name, v, r.Host, name, name, v, v)
		}
		switch name {
		case "alpha", "beta", "gamma":
			fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, name, dist("1.0.0"), dist("2.0.0"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root = filepath.Join(t.TempDir(), "ws")
	mustWriteFile(t, filepath.Join(root, "package.json"), "{\n  \"name\": \"ws\",\n  \"workspaces\": [\"packages/*\"],\n  \"dependencies\": {\"alpha\": \"^1.0.0\", \"beta\": \"^1.0.0\"}\n}\n")
	mustWriteFile(t, filepath.Join(root, "packages", "cli", "package.json"), "{\n  \"name\": \"cli\",\n  \"version\": \"1.0.0\",\n  \"dependencies\": {\"gamma\": \"^1.0.0\"}\n}\n")
	lock = filepath.Join(root, "package-lock.json")
	before = fmt.Sprintf(`{"name": "ws", "lockfileVersion": 3, "requires": true, "packages": {"": {"name": "ws", "workspaces": ["packages/*"], "dependencies": {"alpha": "^1.0.0", "beta": "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0", "resolved": "%[1]s/alpha/-/alpha-1.0.0.tgz"}, "node_modules/beta": {"version": "1.0.0", "resolved": "%[1]s/beta/-/beta-1.0.0.tgz"}, "node_modules/cli": {"resolved": "packages/cli", "link": true}, "node_modules/gamma": {"version": "1.0.0", "resolved": "%[1]s/gamma/-/gamma-1.0.0.tgz"}, "packages/cli": {"name": "cli", "version": "1.0.0", "dependencies": {"gamma": "^1.0.0"}}}}`, registry.URL)
	mustWriteFile(t, lock, before)
	return root, lock, before
}

// stopAfterFirst is stderr that runs stop once, on the first file an
// update writes.
type stopAfterFirst struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	stop func()
}

func (w *stopAfterFirst) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stop != nil && bytes.HasPrefix(p, []byte("update: changed ")) {
		w.stop()
		w.stop = nil
	}
	return w.buf.Write(p)
}

func (w *stopAfterFirst) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func runStopped(t *testing.T, ctx context.Context, stop func(), args ...string) (ExitCode, planDocument, string) {
	t.Helper()
	noDotnet(t)
	var stdout bytes.Buffer
	stderr := &stopAfterFirst{stop: stop}
	code := (&cliRuntime{refresh: hermeticRefresh(), stdout: &stdout, stderr: stderr}).dispatch(ctx, args)
	return code, decodePlan(t, stdout.String()), stderr.String()
}

// A failed write stops the run; the packages updated before it keep their
// lockfile moves.
func TestCLIUpdateAllStoppedByAWriteStillWritesFinishedLockfiles(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the user cannot write")
	}
	root, lock, _ := stopWorkspace(t)
	member := filepath.Join(root, "packages", "cli")
	if err := os.Chmod(member, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(member, 0o755) })
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	if code != ExitWrite {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	got := readFile(t, lock)
	for _, want := range []string{"alpha-2.0.0.tgz", "beta-2.0.0.tgz", "gamma-1.0.0.tgz", `"alpha": "^2.0.0"`, `"gamma": "^1.0.0"`} {
		if !strings.Contains(got, want) {
			t.Errorf("package-lock.json lacks %s:\n%s", want, got)
		}
	}
	if !strings.Contains(stderr, "update: changed "+lock) {
		t.Errorf("lockfile not reported changed:\n%s", stderr)
	}
	if doc := decodePlan(t, stdout); len(doc.LockfilesBehind) != 0 {
		t.Errorf("lockfilesBehind %+v", doc.LockfilesBehind)
	}
}

// After an interrupt guget writes nothing more: the lockfile stays as it
// was and is reported behind.
func TestCLIUpdateAllInterruptedReportsDeferredLockfiles(t *testing.T) {
	root, lock, before := stopWorkspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	code, doc, stderr := runStopped(t, ctx, cancel, "update", "--all", "--project", root, "--format", "json")
	if code != ExitInterrupted {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	if got := readFile(t, lock); got != before {
		t.Errorf("package-lock.json changed:\n%s", got)
	}
	if len(doc.LockfilesBehind) == 0 || doc.LockfilesBehind[0].Lockfile != lock {
		t.Errorf("lockfilesBehind %+v", doc.LockfilesBehind)
	}
	if !strings.Contains(stderr, "1 lockfile is behind") {
		t.Errorf("no lockfile warning:\n%s", stderr)
	}
}

// --timeout stops the run as an interrupt does.
func TestCLIUpdateAllTimedOutReportsDeferredLockfiles(t *testing.T) {
	root, lock, before := stopWorkspace(t)
	const timeout = 2 * time.Second
	deadline := time.Now().Add(timeout)
	code, doc, stderr := runStopped(t, context.Background(), func() { time.Sleep(time.Until(deadline) + 50*time.Millisecond) },
		"update", "--all", "--project", root, "--timeout", timeout.String(), "--format", "json")
	if code != ExitTimeout {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	if got := readFile(t, lock); got != before {
		t.Errorf("package-lock.json changed:\n%s", got)
	}
	if len(doc.LockfilesBehind) == 0 || doc.LockfilesBehind[0].Lockfile != lock {
		t.Errorf("lockfilesBehind %+v", doc.LockfilesBehind)
	}
	if !strings.Contains(stderr, "1 lockfile is behind") {
		t.Errorf("no lockfile warning:\n%s", stderr)
	}
}

// A dry run cannot merge two updates that edit one place of a file: here
// go get of a raises b, which has its own update. The real run plans b's
// from go.mod as a's left it; the dry run says its lockfile plan leaves
// b's edit out.
func TestCLIUpdateAllDryRunSaysWhichEditItsLockfilePlanLeavesOut(t *testing.T) {
	isolateEcosystemHome(t)
	mods := map[string]string{
		"a@v1.0.0": "module example.com/a\n\ngo 1.22\n",
		"a@v1.1.0": "module example.com/a\n\ngo 1.22\n\nrequire example.com/b v1.2.0\n",
		"b@v1.0.0": "module example.com/b\n\ngo 1.22\n",
		"b@v1.2.0": "module example.com/b\n\ngo 1.22\n",
		"b@v1.3.0": "module example.com/b\n\ngo 1.22\n",
	}
	serveGoModules(t, mods, map[string]string{"a": "v1.1.0", "b": "v1.3.0"})
	root := t.TempDir()
	goMod := filepath.Join(root, "go.mod")
	mustWriteFile(t, goMod, "module example.com/app\n\ngo 1.22\n\nrequire (\n\texample.com/a v1.0.0\n\texample.com/b v1.0.0\n)\n")
	mustWriteFile(t, filepath.Join(root, "go.sum"), "")
	mustWriteFile(t, filepath.Join(root, "main.go"), "package main\n\nimport (\n\t_ \"example.com/a\"\n\t_ \"example.com/b\"\n)\n\nfunc main() {}\n")
	const want = "dry run: lockfiles planned without example.com/b: its edit of go.mod meets an earlier update's"
	_, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--latest", "--dry-run", "--format", "json")
	if doc := decodePlan(t, stdout); !slices.Contains(doc.Warnings, want) {
		t.Errorf("dry run warnings %q:\n%s", doc.Warnings, stderr)
	}
	code, _, stderr := runHermetic(t, "update", "--all", "--project", root, "--latest")
	if code != ExitSuccess || strings.Contains(stderr, "dry run:") {
		t.Errorf("exit %d:\n%s", code, stderr)
	}
	if got := readFile(t, goMod); !strings.Contains(got, "example.com/a v1.1.0") || !strings.Contains(got, "example.com/b v1.3.0") {
		t.Errorf("go.mod:\n%s", got)
	}
}

// serveGoModules points GOPROXY at a proxy serving mods, the go.mod of each
// "name@version" of example.com/name, with latest by name. Each module is
// one package that imports the modules its go.mod requires.
func serveGoModules(t *testing.T, mods, latest map[string]string) {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mod, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/example.com/"), "/@")
		file := strings.TrimPrefix(rest, "v/")
		version, ext := strings.TrimSuffix(file, filepath.Ext(file)), strings.TrimPrefix(filepath.Ext(file), ".")
		goMod, known := mods[mod+"@"+version]
		switch {
		case rest == "v/list":
			for v := range mods {
				if name, version, _ := strings.Cut(v, "@"); name == mod {
					fmt.Fprintln(w, version)
				}
			}
		case rest == "latest":
			fmt.Fprintf(w, `{"Version":%q}`, latest[mod])
		case !known:
			http.NotFound(w, r)
		case ext == "info":
			fmt.Fprintf(w, `{"Version":%q}`, version)
		case ext == "mod":
			io.WriteString(w, goMod)
		case ext == "zip":
			z := zip.NewWriter(w)
			prefix := "example.com/" + mod + "@" + version + "/"
			f, _ := z.Create(prefix + "go.mod")
			io.WriteString(f, goMod)
			f, _ = z.Create(prefix + mod + ".go")
			io.WriteString(f, "package "+mod+"\n")
			for _, field := range strings.Fields(goMod) {
				if strings.HasPrefix(field, "example.com/") && field != "example.com/"+mod {
					fmt.Fprintf(f, "\nimport _ %q\n", field)
				}
			}
			z.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("GOPROXY", proxy.URL)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOENV", "off")
}
