//go:build integration

package pypi

import (
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// randomTool is one tool of TestRandomLockWrites: how it locks before and
// after an edit, with BASE for the index's address.
type randomTool struct {
	lock, input  string
	first, again string
}

var randomTools = map[string]randomTool{
	"pip-tools": {lock: "requirements.txt", input: "requirements.in",
		first: "pip-compile -q requirements.in"},
	"pdm": {lock: "pdm.lock", input: "pyproject.toml",
		first: "PDM_PYPI_URL=BASE/simple PDM_CACHE_DIR=/tmp/c/NAME pdm lock -q",
		again: "PDM_PYPI_URL=BASE/simple PDM_CACHE_DIR=/tmp/c/NAME pdm lock -q --update-reuse"},
	"poetry": {lock: "poetry.lock", input: "pyproject.toml",
		first: "POETRY_CACHE_DIR=/tmp/c/NAME python3 /w/at_index.py BASE/ lock -n -q"},
	"uv": {lock: "uv.lock", input: "pyproject.toml",
		first: "UV_INDEX_URL=BASE/simple/ UV_NO_CACHE=1 uv lock -q"},
}

const randomPoetry = `import sys
from poetry.repositories.pypi_repository import PyPiRepository as P
P.__init__.__defaults__ = (sys.argv.pop(1),) + P.__init__.__defaults__[1:]
from poetry.console.application import main
sys.argv[0] = "poetry"
sys.exit(main())
`

// randomRun runs the command of every case directory once, some at a time.
const randomRun = `import concurrent.futures, os, subprocess, sys
def run(d):
    r = subprocess.run(["sh", "cmd"], cwd=d, capture_output=True, text=True)
    if r.returncode:
        open(d + "/failed", "w").write(r.stdout + r.stderr)
with concurrent.futures.ThreadPoolExecutor(int(sys.argv[1])) as pool:
    list(pool.map(run, [e.path for e in os.scandir("/w") if e.is_dir() and os.path.exists(e.path + "/cmd")]))
`

// TestRandomLockWrites compares guget's lockfile with the tools' for random
// edits against random package sets. GUGET_ORACLE_RANDOM is the number of
// edits, GUGET_ORACLE_SEED the first one, GUGET_ORACLE_TOOL one tool, and
// GUGET_ORACLE_SHAPE the letters of what the sets have besides plain
// requirements, GUGET_ORACLE_KEEP a folder that keeps what the tools wrote:
// e(xtras), m(arkers), p(re-releases), r(equires-python).
func TestRandomLockWrites(t *testing.T) {
	oracleTool(t)
	count, _ := strconv.Atoi(os.Getenv("GUGET_ORACLE_RANDOM"))
	if count == 0 {
		t.Skip("set GUGET_ORACLE_RANDOM to a number of edits")
	}
	seed, _ := strconv.Atoi(os.Getenv("GUGET_ORACLE_SEED"))
	shape := os.Getenv("GUGET_ORACLE_SHAPE")
	workers := os.Getenv("GUGET_ORACLE_WORKERS")
	if workers == "" {
		workers = "12"
	}
	for _, name := range sortedKeys(randomTools) {
		if only := os.Getenv("GUGET_ORACLE_TOOL"); only != "" && only != name {
			continue
		}
		t.Run(name, func(t *testing.T) {
			tool := randomTools[name]
			if tool.again == "" {
				tool.again = tool.first
			}
			dir := t.TempDir()
			if keep := os.Getenv("GUGET_ORACLE_KEEP"); keep != "" {
				dir = filepath.Join(keep, name+"-"+shape)
			}
			putFile(t, filepath.Join(dir, "at_index.py"), randomPoetry)
			putFile(t, filepath.Join(dir, "run.py"), randomRun)
			cases := map[string]lockScenario{}
			indexes := map[string]*lockIndex{}
			srv := &randomIndexes{indexes: indexes}
			base := srv.serve(t)
			at := func(id, file string) string { return filepath.Join(dir, id, file) }
			has := func(path string) bool { _, err := os.Stat(path); return err == nil }
			run := func(cmd, manifest func(string) string) {
				todo := false
				for id := range cases {
					os.Remove(at(id, "cmd"))
					if has(at(id, "done")) {
						continue
					}
					todo = true
					url := base + id + "/"
					putFile(t, at(id, tool.input), strings.ReplaceAll(manifest(id), fixedIndexURL, url))
					putFile(t, at(id, "cmd"), strings.NewReplacer("BASE/", url, "NAME", id).Replace(cmd(id))+"\n")
				}
				env := []string{"PDM_CHECK_UPDATE=false", "PDM_IGNORE_SAVED_PYTHON=1", "POETRY_VIRTUALENVS_CREATE=false", "POETRY_KEYRING_ENABLED=false",
					"UV_PYTHON_DOWNLOADS=never", "PIP_DISABLE_PIP_VERSION_CHECK=1", "PIP_NO_CACHE_DIR=1"}
				if !todo {
					return
				}
				if out, err := inOracle(dir, env, "python3", "/w/run.py", workers); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				for id := range cases { // a kept folder runs each case once
					os.Remove(at(id, "cmd"))
				}
			}
			for i := range count {
				id := fmt.Sprintf("u%d", seed+i)
				sc := randomScenario(int64(seed+i), name, shape)
				cases[id] = sc
				indexes[id] = &lockIndex{stages: sc.stages, base: base + id + "/"}
			}
			run(func(string) string { return tool.first }, func(id string) string { return cases[id].manifest })
			for id := range cases {
				if has(at(id, "done")) {
					continue
				}
				if has(at(id, "failed")) {
					putFile(t, at(id, "done"), "")
					continue
				}
				data, _ := os.ReadFile(at(id, tool.lock))
				putFile(t, at(id, "lock0"), strings.ReplaceAll(string(data), base+id+"/", fixedIndexURL))
				indexes[id].setStage(1)
			}
			run(func(string) string { return tool.again }, func(id string) string { return cases[id].after })
			lock0, lock1 := map[string][]byte{}, map[string][]byte{}
			for id := range cases {
				if !has(at(id, "done")) {
					data, _ := os.ReadFile(at(id, tool.lock))
					putFile(t, at(id, "lock1"), strings.ReplaceAll(string(data), base+id+"/", fixedIndexURL))
					putFile(t, at(id, "done"), "")
				}
				if !has(at(id, "lock0")) {
					delete(cases, id)
					continue
				}
				lock0[id], _ = os.ReadFile(at(id, "lock0"))
				lock1[id], _ = os.ReadFile(at(id, "lock1"))
			}
			if len(cases) == 0 {
				t.Fatalf("%s locked no project", name)
			}
			same, fails := 0, 0
			left := map[string][]string{}
			for _, id := range sortedKeys(cases) {
				sc := cases[id]
				failed, want := has(at(id, "failed")), lock1[id]
				got, why := randomWrite(t, tool, sc, lock0[id])
				switch {
				case why != "" && failed:
					fails++
				case why != "":
					left[why] = append(left[why], id)
				case failed:
					out, _ := os.ReadFile(at(id, "failed"))
					t.Errorf("%s: guget wrote what the tool refuses\n%s%s", id, out, describe(sc))
				case string(got) != string(want):
					t.Errorf("%s differs:\n%s%s", id, lineDiff(string(want), string(got)), describe(sc))
				default:
					same++
				}
			}
			n := 0
			for _, why := range sortedKeys(left) {
				n += len(left[why])
				t.Logf("left %d %v: %s", len(left[why]), left[why][:min(4, len(left[why]))], why)
			}
			t.Logf("%s: %d edits, %d same, %d left, %d left where the tool fails", name, len(cases), same, n, fails)
		})
	}
}

// randomIndexes serves each index below its name.
type randomIndexes struct {
	indexes map[string]*lockIndex
	mu      sync.Mutex
}

func (x *randomIndexes) serve(t *testing.T) string {
	l := &lockIndex{}
	return serveHandler(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		x.mu.Lock()
		at := x.indexes[id]
		x.mu.Unlock()
		if at == nil {
			http.NotFound(w, r)
			return
		}
		r = r.Clone(r.Context())
		r.URL.Path = "/" + rest
		at.ServeHTTP(w, r)
	}))
}

// randomWrite is guget's lockfile for sc, or why it leaves it.
func randomWrite(t *testing.T, tool randomTool, sc lockScenario, lock0 []byte) ([]byte, string) {
	change, _, ok, why, err := writeLockScenario(t, tool.lock, sc, lock0)
	if err != nil {
		return nil, "error: " + err.Error()
	} else if !ok {
		return nil, why
	} else if change.Path == "" {
		return lock0, ""
	}
	return change.After, ""
}

func describe(sc lockScenario) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nbefore: %s\nafter: %s\n", sc.manifest, sc.after)
	for i, stage := range sc.stages {
		fmt.Fprintf(&b, "stage %d\n", i)
		for _, name := range sortedKeys(stage) {
			for _, r := range stage[name] {
				if i > 0 && slices.ContainsFunc(sc.stages[0][name], func(o lockRelease) bool { return o.version == r.version }) {
					continue
				}
				fmt.Fprintf(&b, "  %s %s %q python %q yanked %v\n", name, r.version, r.requires, r.python, r.yanked)
			}
		}
	}
	return b.String()
}

// randomScenario is an edit of a project against a set of packages.
func randomScenario(seed int64, tool, shape string) lockScenario {
	r := rand.New(rand.NewSource(seed))
	has := func(letter string) bool { return strings.Contains(shape, letter) }
	names := []string{"ant", "bee", "cat", "dog", "elk", "fox", "gnu", "hen", "ibis", "jay"}[:5+r.Intn(6)]
	versions := []string{"1.0", "1.1", "1.2.1", "2.0", "2.1", "3.0"}
	markers := []string{`python_version < "3.11"`, `python_version >= "3.11"`, `python_version >= "3.10"`, `sys_platform == "win32"`, `sys_platform != "win32"`,
		`platform_system == "Windows"`, `platform_python_implementation == "CPython"`, `python_version < "3.12" and sys_platform == "linux"`,
		`sys_platform == "darwin" or sys_platform == "win32"`, `python_full_version < "3.12.4"`, `platform_machine == "x86_64" or platform_machine == "aarch64"`}
	spec := func() string {
		v := versions[r.Intn(len(versions))]
		switch r.Intn(12) {
		case 0, 1, 2:
			return ">=" + v
		case 3, 4:
			return "<" + versions[1+r.Intn(len(versions)-1)]
		case 5:
			return "==" + v
		case 6:
			return "~=" + versions[r.Intn(len(versions))]
		case 7:
			return "!=" + v
		case 8:
			return ">=" + versions[r.Intn(3)] + ",<" + versions[3+r.Intn(3)]
		case 9:
			if has("p") {
				return ">=" + v + "rc1"
			}
			return "==" + v[:1] + ".*"
		}
		return ""
	}
	extrasOf := map[string]bool{}
	if has("e") {
		for _, n := range names {
			extrasOf[n] = r.Intn(3) == 0
		}
	}
	ask := func(n string) string {
		if extrasOf[n] && r.Intn(2) == 0 {
			return n + []string{"[x]", "[y]", "[x,y]"}[r.Intn(3)]
		}
		return n
	}
	stage0, stage1 := map[string][]lockRelease{}, map[string][]lockRelease{}
	for i, n := range names {
		late := r.Intn(3) == 0
		var all []lockRelease
		for _, v := range versions {
			if r.Intn(3) == 0 && len(all) > 0 {
				continue
			}
			rel := lockRelease{version: v, sdist: r.Intn(3) == 0, provides: nil}
			if has("p") && r.Intn(6) == 0 {
				rel.version += []string{"rc1", "a1", ".dev1"}[r.Intn(3)]
			}
			if has("r") && r.Intn(5) == 0 {
				rel.python = []string{">=3.8", ">=3.10", ">=3.7,<4", ">=3.13", "<3.11"}[r.Intn(5)]
			}
			used := map[string]bool{}
			for range r.Intn(4) {
				d := names[r.Intn(len(names))]
				if j := slices.Index(names, d); d == n || used[d] || j < i && r.Intn(6) > 0 {
					continue
				}
				used[d] = true
				line := ask(d) + spec()
				if has("m") && r.Intn(3) == 0 {
					line += "; " + markers[r.Intn(len(markers))]
				}
				rel.requires = append(rel.requires, line)
			}
			if extrasOf[n] {
				rel.provides = []string{"x", "y"}
				for _, x := range rel.provides {
					for range r.Intn(3) {
						if d := names[r.Intn(len(names))]; d != n && !used[d] {
							used[d] = true
							rel.requires = append(rel.requires, ask(d)+spec()+`; extra == "`+x+`"`)
						}
					}
				}
			}
			all = append(all, rel)
		}
		stage1[n], stage0[n] = all, all
		if late && len(all) > 1 {
			stage0[n] = all[:len(all)-1]
		}
	}
	type dep struct{ name, text string }
	var deps []dep
	request := func(n string) dep {
		s := spec()
		if strings.HasPrefix(s, "==") && r.Intn(2) == 0 {
			s = ""
		}
		text := ask(n) + s
		if has("m") && r.Intn(5) == 0 {
			text += "; " + strings.ReplaceAll(markers[r.Intn(len(markers))], `"`, "'")
		}
		return dep{n, text}
	}
	for _, i := range r.Perm(len(names))[:2+r.Intn(3)] {
		deps = append(deps, request(names[i]))
	}
	after := slices.Clone(deps)
	i := r.Intn(len(deps))
	switch r.Intn(4) {
	case 0:
		after = slices.Delete(after, i, i+1)
	case 1:
		for _, n := range names {
			if !slices.ContainsFunc(deps, func(d dep) bool { return d.name == n }) {
				after = append(after, request(n))
				break
			}
		}
	default:
		for range 10 {
			if after[i] = request(deps[i].name); after[i] != deps[i] {
				break
			}
		}
	}
	python := ">=3.9"
	if has("r") {
		python = []string{">=3.9", ">=3.10", ">=3.10,<4.0", ">=3.12"}[r.Intn(4)]
	}
	text := func(list []dep) string {
		lines := make([]string, len(list))
		for i, d := range list {
			lines[i] = d.text
		}
		if tool == "pip-tools" {
			return pipIn(lines...)
		}
		for i := range lines {
			lines[i] = strconv.Quote(lines[i])
		}
		s := "[project]\nname = \"demo\"\nversion = \"0.1.0\"\nrequires-python = \"" + python + "\"\ndependencies = [" + strings.Join(lines, ", ") + "]\n"
		switch tool {
		case "poetry":
			s += onPyPI
		case "pdm":
			s += "\n[tool.pdm]\ndistribution = false\n"
		}
		return s
	}
	sc := lockScenario{name: fmt.Sprint(seed), stages: []map[string][]lockRelease{stage0, stage1}, manifest: text(deps), after: text(after)}
	if tool == "pip-tools" {
		sc.input = "requirements.in"
	}
	return sc
}
