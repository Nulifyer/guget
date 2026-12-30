package main

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
)

// allLockWorkspace is an npm project declaring alpha and gamma ^1.0.0,
// locked at 1.0.0, against a registry where both have 2.0.0. With
// refused, gamma 2.0.0 brings in delta, which the registry does not have, so
// only writing the lockfile finds out that the tree cannot be installed.
func allLockWorkspace(t *testing.T, refused bool) (root, lock, before string) {
	t.Helper()
	isolateEcosystemHome(t)
	registry := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	registry := serveTwoVersions(t, "alpha", "beta", "gamma")
	root = filepath.Join(t.TempDir(), "ws")
	mustWriteFile(t, filepath.Join(root, "package.json"), "{\n  \"name\": \"ws\",\n  \"workspaces\": [\"packages/*\"],\n  \"dependencies\": {\"alpha\": \"^1.0.0\", \"beta\": \"^1.0.0\"}\n}\n")
	mustWriteFile(t, filepath.Join(root, "packages", "cli", "package.json"), "{\n  \"name\": \"cli\",\n  \"version\": \"1.0.0\",\n  \"dependencies\": {\"gamma\": \"^1.0.0\"}\n}\n")
	lock = filepath.Join(root, "package-lock.json")
	before = fmt.Sprintf(`{"name": "ws", "lockfileVersion": 3, "requires": true, "packages": {"": {"name": "ws", "workspaces": ["packages/*"], "dependencies": {"alpha": "^1.0.0", "beta": "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0", "resolved": "%[1]s/alpha/-/alpha-1.0.0.tgz"}, "node_modules/beta": {"version": "1.0.0", "resolved": "%[1]s/beta/-/beta-1.0.0.tgz"}, "node_modules/cli": {"resolved": "packages/cli", "link": true}, "node_modules/gamma": {"version": "1.0.0", "resolved": "%[1]s/gamma/-/gamma-1.0.0.tgz"}, "packages/cli": {"name": "cli", "version": "1.0.0", "dependencies": {"gamma": "^1.0.0"}}}}`, registry)
	mustWriteFile(t, lock, before)
	return root, lock, before
}

// serveTwoVersions points npm at a registry where each of names has 1.0.0 and
// 2.0.0, and returns its URL.
func serveTwoVersions(t *testing.T, names ...string) string {
	t.Helper()
	registry := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if !slices.Contains(names, name) {
			http.NotFound(w, r)
			return
		}
		dist := func(v string) string {
			return fmt.Sprintf(`{"name":%q,"version":%q,"dist":{"tarball":"http://%s/%s/-/%s-%s.tgz","integrity":"sha512-%s"}}`, name, v, r.Host, name, name, v, v)
		}
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, name, dist("1.0.0"), dist("2.0.0"))
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	return registry.URL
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

// The projects that share a lockfile are written whole or not at all: a
// member that cannot be written leaves the others and the lockfile as they
// were.
func TestCLIUpdateAllRollsBackTheProjectsThatShareALockfile(t *testing.T) {
	root, lock, before := stopWorkspace(t)
	manifest := filepath.Join(root, "package.json")
	declared := readFile(t, manifest)
	readOnlyFolder(t, filepath.Join(root, "packages", "cli"))
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	if code != ExitWrite {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	if readFile(t, lock) != before || readFile(t, manifest) != declared {
		t.Errorf("written:\n%s\n%s", readFile(t, manifest), readFile(t, lock))
	}
	doc := decodePlan(t, stdout)
	if doc.Status != "failed" || doc.Error == nil || len(doc.Changed)+len(doc.Changes)+len(doc.LockfilesBehind) != 0 {
		t.Errorf("status %q, error %v, changed %q, changes %+v, lockfilesBehind %+v", doc.Status, doc.Error, doc.Changed, doc.Changes, doc.LockfilesBehind)
	}
	if strings.Contains(stderr, "update: changed") {
		t.Errorf("reported changed:\n%s", stderr)
	}
}

// readOnlyFolder makes dir one the user cannot write in until the test ends.
func readOnlyFolder(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the user cannot write")
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
}

// pairWorkspace is two npm projects, one and two, each with a
// package-lock.json. Both declare alpha, and one beta and two gamma, all
// ^1.0.0 locked at 1.0.0, against a registry where each has 2.0.0.
func pairWorkspace(t *testing.T) string {
	t.Helper()
	isolateEcosystemHome(t)
	registry := serveTwoVersions(t, "alpha", "beta", "gamma")
	root := filepath.Join(t.TempDir(), "ws")
	for dir, own := range map[string]string{"one": "beta", "two": "gamma"} {
		mustWriteFile(t, filepath.Join(root, dir, "package.json"), fmt.Sprintf("{\n  \"name\": %q,\n  \"dependencies\": {\"alpha\": \"^1.0.0\", %q: \"^1.0.0\"}\n}\n", dir, own))
		mustWriteFile(t, filepath.Join(root, dir, "package-lock.json"), fmt.Sprintf(`{"name": %[1]q, "lockfileVersion": 3, "requires": true, "packages": {"": {"name": %[1]q, "dependencies": {"alpha": "^1.0.0", %[2]q: "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0", "resolved": "%[3]s/alpha/-/alpha-1.0.0.tgz"}, "node_modules/%[2]s": {"version": "1.0.0", "resolved": "%[3]s/%[2]s/-/%[2]s-1.0.0.tgz"}}}`, dir, own, registry))
	}
	return root
}

// checkOnlyWritten checks that a run on pairWorkspace wrote all of project
// done and none of project left, and that doc and stderr say so.
func checkOnlyWritten(t *testing.T, root, done, left string, doc planDocument, stderr string) {
	t.Helper()
	for _, file := range []string{"package.json", "package-lock.json"} {
		if got := readFile(t, filepath.Join(root, done, file)); strings.Contains(got, "^1.0.0") || !strings.Contains(got, `"alpha": "^2.0.0"`) {
			t.Errorf("%s/%s:\n%s", done, file, got)
		}
		if got := readFile(t, filepath.Join(root, left, file)); strings.Contains(got, "2.0.0") {
			t.Errorf("%s/%s:\n%s", left, file, got)
		}
	}
	want := []string{filepath.Join(root, done, "package.json"), filepath.Join(root, done, "package-lock.json")}
	if !slices.Equal(doc.Changed, want) || doc.Status != "failed" || len(doc.LockfilesBehind) != 0 {
		t.Errorf("status %q, changed %q, lockfilesBehind %+v", doc.Status, doc.Changed, doc.LockfilesBehind)
	}
	// Two packages, each with its row in the manifest and in the lockfile.
	if len(doc.Changes) != 4 || slices.ContainsFunc(doc.Changes, func(row nuget.PlanRow) bool { return !slices.Contains(want, row.Path) }) {
		t.Errorf("changes %+v", doc.Changes)
	}
	own := map[string]string{"one": "beta", "two": "gamma"}[left]
	for _, name := range []string{"alpha", own} {
		if text := name + " (npm) not written in " + left + "/package.json, " + left + "/package-lock.json: "; !slices.ContainsFunc(doc.Warnings, func(w string) bool { return strings.HasPrefix(w, text) }) || !strings.Contains(stderr, text) {
			t.Errorf("no %q in %q:\n%s", text, doc.Warnings, stderr)
		}
	}
}

// A failed write leaves the projects that share no file with it to be
// written, before it or after it, and the run fails.
func TestCLIUpdateAllWritesTheOtherProjectsAfterAFailedWrite(t *testing.T) {
	for _, tc := range [][2]string{{"two", "one"}, {"one", "two"}} {
		done, left := tc[0], tc[1]
		t.Run(left+" fails", func(t *testing.T) {
			root := pairWorkspace(t)
			readOnlyFolder(t, filepath.Join(root, left))
			code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
			if code != ExitWrite {
				t.Fatalf("exit %d:\n%s", code, stderr)
			}
			if left == "two" {
				checkOnlyWritten(t, root, done, left, decodePlan(t, stdout), stderr)
				return
			}
			// alpha failed in one, so it is left out of two, which is
			// written without it.
			if got := readFile(t, filepath.Join(root, "two", "package.json")); !strings.Contains(got, `"alpha": "^1.0.0", "gamma": "^2.0.0"`) {
				t.Errorf("two/package.json:\n%s", got)
			}
			if got := readFile(t, filepath.Join(root, "two", "package-lock.json")); !strings.Contains(got, "gamma-2.0.0.tgz") || !strings.Contains(got, "alpha-1.0.0.tgz") {
				t.Errorf("two/package-lock.json:\n%s", got)
			}
			if doc := decodePlan(t, stdout); planSummary(doc) != "package.json update version gamma 2.0.0 | package-lock.json update lockfile gamma 2.0.0" || len(doc.Changed) != 2 {
				t.Errorf("plan %s, changed %q", planSummary(doc), doc.Changed)
			}
		})
	}
}

// An interrupt stops the run after the project it is writing, which is whole:
// the next one is as it was, and reported as not written.
func TestCLIUpdateAllInterruptedKeepsWholeProjects(t *testing.T) {
	root := pairWorkspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	code, doc, stderr := runStopped(t, ctx, cancel, "update", "--all", "--project", root, "--format", "json")
	if code != ExitInterrupted {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	checkOnlyWritten(t, root, "one", "two", doc, stderr)
}

// --timeout stops the run as an interrupt does.
func TestCLIUpdateAllTimedOutKeepsWholeProjects(t *testing.T) {
	root := pairWorkspace(t)
	const timeout = 2 * time.Second
	deadline := time.Now().Add(timeout)
	code, doc, stderr := runStopped(t, context.Background(), func() { time.Sleep(time.Until(deadline) + 50*time.Millisecond) },
		"update", "--all", "--project", root, "--timeout", timeout.String(), "--format", "json")
	if code != ExitTimeout {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	checkOnlyWritten(t, root, "one", "two", doc, stderr)
}

// Here go get of a raises b, which has its own update on the same line. The
// dry run plans b's on top of a's, as the real run does.
func TestCLIUpdateAllDryRunPlansOverlappingEdits(t *testing.T) {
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
	_, stdout, dryErr := runHermetic(t, "update", "--all", "--project", root, "--latest", "--dry-run", "--format", "json")
	dry := decodePlan(t, stdout)
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--latest", "--format", "json")
	if code != ExitSuccess || strings.Contains(dryErr+stderr, "planned without") {
		t.Errorf("exit %d:\n%s%s", code, dryErr, stderr)
	}
	if doc := decodePlan(t, stdout); !slices.Equal(dry.Changes, doc.Changes) || !slices.Equal(dry.Warnings, doc.Warnings) {
		t.Errorf("dry run %+v %q\nreal run %+v %q", dry.Changes, dry.Warnings, doc.Changes, doc.Warnings)
	}
	if got := readFile(t, goMod); !strings.Contains(got, "example.com/a v1.1.0") || !strings.Contains(got, "example.com/b v1.3.0") {
		t.Errorf("go.mod:\n%s", got)
	}
}

// Updates that raise a module with an update of its own, before or after
// theirs: the module is listed once, at the version go.mod ends with.
func TestCLIUpdateAllListsARaisedModuleAsWritten(t *testing.T) {
	const head = "\n\ngo 1.22\n"
	for _, tc := range []struct {
		name                string
		first, second       string // in go.mod's order, which update follows
		needs, latest, want string
	}{
		{"raised past its target first", "a", "s", "v1.2.0-rc.1", "v1.1.0", "v1.2.0-rc.1"},
		{"raised past its target after", "s", "a", "v1.2.0-rc.1", "v1.1.0", "v1.2.0-rc.1"},
		{"raised to its target first", "a", "s", "v1.1.0", "v1.1.0", "v1.1.0"},
		{"raised to its target after", "s", "a", "v1.1.0", "v1.1.0", "v1.1.0"},
		{"raised less far first", "a", "s", "v1.1.0", "v1.3.0", "v1.3.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateEcosystemHome(t)
			mods := map[string]string{
				"a@v1.0.0": "module example.com/a" + head,
				"a@v1.1.0": "module example.com/a" + head + "\nrequire example.com/s " + tc.needs + "\n",
			}
			for _, v := range []string{"v1.0.0", tc.needs, tc.latest} {
				mods["s@"+v] = "module example.com/s" + head
			}
			serveGoModules(t, mods, map[string]string{"a": "v1.1.0", "s": tc.latest})
			root := t.TempDir()
			goMod := filepath.Join(root, "go.mod")
			mustWriteFile(t, goMod, "module example.com/app"+head+"\nrequire (\n\texample.com/"+tc.first+" v1.0.0\n\texample.com/"+tc.second+" v1.0.0\n)\n")
			mustWriteFile(t, filepath.Join(root, "go.sum"), "")
			mustWriteFile(t, filepath.Join(root, "main.go"), "package main\n\nimport (\n\t_ \"example.com/s\"\n\t_ \"example.com/a\"\n)\n\nfunc main() {}\n")
			for _, flags := range [][]string{{"--dry-run"}, nil} {
				code, stdout, stderr := runHermetic(t, append([]string{"update", "--all", "--project", root, "--format", "json"}, flags...)...)
				doc := decodePlan(t, stdout)
				listed := map[string][]string{}
				for _, row := range doc.Changes {
					if row.Package == "example.com/s" {
						file := filepath.Base(row.Path)
						listed[file] = append(listed[file], row.Version)
					}
				}
				files := []string{"go.mod", "go.sum"}
				if len(doc.LockfilesBehind) > 0 {
					files = files[:1] // go mod tidy would sort go.mod too
				}
				for _, file := range files {
					if code != ExitSuccess || !slices.Equal(listed[file], []string{tc.want}) {
						t.Errorf("%v: exit %d, s listed in %s at %q, want %s: %s\n%s", flags, code, file, listed[file], tc.want, planSummary(doc), stderr)
					}
				}
			}
			if got := readFile(t, goMod); !strings.Contains(got, "example.com/s "+tc.want+"\n") {
				t.Errorf("go.mod does not end with s %s:\n%s", tc.want, got)
			}
		})
	}
}

// A failed write takes its package out of the projects after it too. What
// that package would have raised there is then listed as its own update's.
func TestCLIUpdateAllListsAModuleItsRaiserFailedToRaise(t *testing.T) {
	isolateEcosystemHome(t)
	const head = "\n\ngo 1.22\n"
	serveGoModules(t, map[string]string{
		"a@v1.0.0": "module example.com/a" + head,
		"a@v1.1.0": "module example.com/a" + head + "\nrequire example.com/s v1.1.0\n",
		"s@v1.0.0": "module example.com/s" + head,
		"s@v1.1.0": "module example.com/s" + head,
	}, map[string]string{"a": "v1.1.0", "s": "v1.1.0"})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "one", "go.mod"), "module example.com/one"+head+"\nrequire example.com/a v1.0.0\n")
	mustWriteFile(t, filepath.Join(root, "one", "main.go"), "package main\n\nimport _ \"example.com/a\"\n\nfunc main() {}\n")
	two := filepath.Join(root, "two", "go.mod")
	mustWriteFile(t, two, "module example.com/two"+head+"\nrequire (\n\texample.com/a v1.0.0\n\texample.com/s v1.0.0\n)\n")
	mustWriteFile(t, filepath.Join(root, "two", "main.go"), "package main\n\nimport (\n\t_ \"example.com/a\"\n\t_ \"example.com/s\"\n)\n\nfunc main() {}\n")
	readOnlyFolder(t, filepath.Join(root, "one"))
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	if got := planSummary(decodePlan(t, stdout)); code != ExitWrite || got != "go.mod update version example.com/s v1.1.0" {
		t.Errorf("exit %d, changes %s\n%s", code, got, stderr)
	}
	if got := readFile(t, two); !strings.Contains(got, "example.com/a v1.0.0") || !strings.Contains(got, "example.com/s v1.1.0") {
		t.Errorf("two/go.mod:\n%s", got)
	}
}

// Packages of one Gradle version catalog, two of them on one version: the dry
// run lists what the real run writes, which leaves every version in the file.
func TestCLIUpdateAllDryRunListsWhatTheRunWrites(t *testing.T) {
	isolateEcosystemHome(t)
	t.Setenv("GRADLE_USER_HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.Maven {
			return a
		}
		return &listedAdapter{Adapter: a, versions: map[string][]string{"com.example:a": {"1.1.0", "1.0.0"}, "com.example:b": {"1.1.0", "1.0.0"}, "com.example:c": {"3.0.0", "2.0.0"}}}
	})
	const catalog = "[versions]\nshared = \"%s\"\nown = \"%s\"\n\n[libraries]\n" +
		"a = { module = \"com.example:a\", version.ref = \"shared\" }\nb = { module = \"com.example:b\", version.ref = \"shared\" }\nc = { module = \"com.example:c\", version.ref = \"own\" }\n"
	root := t.TempDir()
	file := filepath.Join(root, "gradle", "libs.versions.toml")
	mustWriteFile(t, filepath.Join(root, "settings.gradle"), "rootProject.name = 'app'\n")
	mustWriteFile(t, filepath.Join(root, "build.gradle"), "plugins { id 'java' }\ndependencies {\n    implementation libs.a\n    implementation libs.b\n    implementation libs.c\n}\n")
	mustWriteFile(t, file, fmt.Sprintf(catalog, "1.0.0", "2.0.0"))
	_, stdout, _ := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
	dry := decodePlan(t, stdout)
	if readFile(t, file) != fmt.Sprintf(catalog, "1.0.0", "2.0.0") {
		t.Fatal("the dry run wrote")
	}
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Changes) != 3 || !slices.Equal(dry.Changes, doc.Changes) || dry.Skipped != doc.Skipped {
		t.Errorf("exit %d\ndry run  %s\nreal run %s\n%s", code, planSummary(dry), planSummary(doc), stderr)
	}
	if got := readFile(t, file); got != fmt.Sprintf(catalog, "1.1.0", "3.0.0") {
		t.Errorf("libs.versions.toml:\n%s", got)
	}
}

// A module one project requires itself and another only as an indirect
// requirement moves in both, as update MODULE moves it.
func TestCLIUpdateAllMovesIndirectRequirementsOfAMovedModule(t *testing.T) {
	isolateEcosystemHome(t)
	serveGoModules(t, map[string]string{
		"a@v1.0.0": "module example.com/a\n\ngo 1.22\n\nrequire example.com/s v1.0.0\n",
		"s@v1.0.0": "module example.com/s\n\ngo 1.22\n",
		"s@v1.1.0": "module example.com/s\n\ngo 1.22\n",
	}, map[string]string{"a": "v1.0.0", "s": "v1.1.0"})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "one", "go.mod"), "module example.com/one\n\ngo 1.22\n\nrequire example.com/s v1.0.0\n")
	mustWriteFile(t, filepath.Join(root, "one", "main.go"), "package main\n\nimport _ \"example.com/s\"\n\nfunc main() {}\n")
	mustWriteFile(t, filepath.Join(root, "two", "go.mod"), "module example.com/two\n\ngo 1.22\n\nrequire example.com/a v1.0.0\n\nrequire example.com/s v1.0.0 // indirect\n")
	mustWriteFile(t, filepath.Join(root, "two", "main.go"), "package main\n\nimport _ \"example.com/a\"\n\nfunc main() {}\n")
	code, _, stderr := runHermetic(t, "update", "--all", "--project", root)
	if code != ExitSuccess {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	for _, dir := range []string{"one", "two"} {
		if got := readFile(t, filepath.Join(root, dir, "go.mod")); !strings.Contains(got, "example.com/s v1.1.0") {
			t.Errorf("%s/go.mod:\n%s", dir, got)
		}
	}
}

// serveGoModules points GOPROXY at a proxy serving mods, the go.mod of each
// "name@version" of example.com/name, with latest by name. Each module is
// one package that imports the modules its go.mod requires.
func serveGoModules(t *testing.T, mods, latest map[string]string) {
	t.Helper()
	proxy := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

// A package whose peers' declared ranges do not reach its new version is held
// before the lockfile is asked for: update of it alone writes nothing.
func TestCLIUpdateAloneHeldByPeersKeepsTheLockfile(t *testing.T) {
	npmRegistryWith(t, peerDocs{
		"lint":   {{"8.0.0", ""}, {"10.0.0", ""}},
		"plugin": {{"6.0.0", `"lint":"^8.0.0"`}, {"8.0.0", `"lint":"^8.5.0 || ^10.0.0"`}},
	})
	root := t.TempDir()
	manifest, lock := filepath.Join(root, "package.json"), filepath.Join(root, "package-lock.json")
	before := `{"name":"web","devDependencies":{"lint":"^8.0.0","plugin":"^6.0.0"}}`
	locked := `{"name":"web","lockfileVersion":3,"requires":true,"packages":{"":{"name":"web","devDependencies":{"lint":"^8.0.0","plugin":"^6.0.0"}},"node_modules/lint":{"version":"8.0.0","dev":true},"node_modules/plugin":{"version":"6.0.0","dev":true,"peerDependencies":{"lint":"^8.0.0"}}}}`
	mustWriteFile(t, manifest, before)
	mustWriteFile(t, lock, locked)
	code, _, stderr := runHermetic(t, "update", "lint", "--project", root)
	if code != 4 || !strings.Contains(stderr, "plugin 6.0.0 -> 8.0.0") {
		t.Errorf("code %d, want 4 naming plugin: %s", code, stderr)
	}
	if readFile(t, manifest) != before || readFile(t, lock) != locked {
		t.Errorf("files changed:\n%s\n%s", readFile(t, manifest), readFile(t, lock))
	}
}
