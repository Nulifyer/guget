//go:build integration

package bunlock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// randomScenario is a small registry with many peers and an edit of a
// project of it, the same for the same seed.
func randomScenario(seed int64) scenario {
	r := rand.New(rand.NewSource(seed))
	chance := func(p float64) bool { return r.Float64() < p }
	count := 5 + r.Intn(5)
	name := func(i int) string { return fmt.Sprintf("p%d", i) }
	pool := []string{"1.0.0", "1.1.0", "2.0.0", "2.1.0", "3.0.0"}
	versions := make([][]fakeVersion, count)
	for i := range versions {
		for _, ver := range pool {
			if chance(0.55) {
				stage := 0
				if chance(0.3) {
					stage = 1
				}
				versions[i] = append(versions[i], fakeVersion{v: ver, stage: stage})
			}
		}
		if !slices.ContainsFunc(versions[i], func(f fakeVersion) bool { return f.stage == 0 }) {
			versions[i] = append([]fakeVersion{{v: "0.9.0"}}, versions[i]...)
		}
	}
	// A range of i that a version published by stage satisfies.
	rangeOf := func(i, stage int) string {
		var at []string
		for _, f := range versions[i] {
			if f.stage <= stage {
				at = append(at, f.v)
			}
		}
		ver := at[r.Intn(len(at))]
		major := ver[:1]
		switch r.Intn(8) {
		case 0:
			return "*"
		case 1:
			return ">=" + ver
		case 2:
			return ver
		case 3:
			return "~" + ver
		case 4:
			other := at[r.Intn(len(at))]
			if other[:1] != major {
				return "^" + other + " || ^" + ver
			}
		}
		return "^" + ver
	}
	for i := range versions {
		for k := range versions[i] {
			f := &versions[i][k]
			used := map[int]bool{i: true}
			other := func(from int) int {
				for range 10 {
					j := from + r.Intn(count-from)
					if !used[j] {
						used[j] = true
						return j
					}
				}
				return -1
			}
			if i+1 < count {
				for range r.Intn(3) {
					if j := other(i + 1); j >= 0 {
						f.deps = append(f.deps, [2]string{name(j), rangeOf(j, f.stage)})
					}
				}
			}
			for range r.Intn(3) {
				if j := other(0); j >= 0 {
					f.peer = append(f.peer, [2]string{name(j), rangeOf(j, f.stage)})
					if chance(0.25) {
						f.peerOptional = append(f.peerOptional, name(j))
					}
				}
			}
		}
	}
	sc := scenario{name: fmt.Sprintf("random-%d", seed)}
	for i := range versions {
		sc.registry = append(sc.registry, fakePackage{name: name(i), versions: versions[i]})
	}
	project := func(n int) map[string]string {
		out := map[string]string{}
		for range n {
			i := r.Intn(count)
			out[name(i)] = rangeOf(i, 0)
		}
		return out
	}
	edit := func(deps map[string]string) map[string]string {
		out := map[string]string{}
		for k, d := range deps {
			out[k] = d
		}
		names := make([]string, 0, len(out))
		for k := range out {
			names = append(names, k)
		}
		sort.Strings(names)
		for range 1 + r.Intn(2) {
			switch {
			case chance(0.3):
				i := r.Intn(count)
				out[name(i)] = rangeOf(i, 1)
			case chance(0.15) && len(names) > 1:
				delete(out, names[r.Intn(len(names))])
			default:
				k := names[r.Intn(len(names))]
				i, _ := strconv.Atoi(k[1:])
				out[k] = rangeOf(i, 1)
			}
		}
		return out
	}
	print := func(head string, deps, peers map[string]string) string {
		obj := func(m map[string]string) string {
			var kv []string
			for k, d := range m {
				kv = append(kv, fmt.Sprintf("%q:%q", k, d))
			}
			sort.Strings(kv)
			return "{" + strings.Join(kv, ",") + "}"
		}
		s := "{" + head + `,"dependencies":` + obj(deps)
		if len(peers) > 0 {
			s += `,"peerDependencies":` + obj(peers)
		}
		return s + "}"
	}
	deps := project(2 + r.Intn(3))
	if chance(0.3) {
		sc.workspaces, sc.afterWorkspace = map[string]string{}, map[string]string{}
		head := `"name":"root","workspaces":["packages/*"]`
		sc.pkg = print(head, deps, nil)
		sc.after = sc.pkg
		if chance(0.5) {
			sc.after = print(head, edit(deps), nil)
		}
		for w := range 1 + r.Intn(2) {
			dir, head := fmt.Sprintf("packages/w%d", w), fmt.Sprintf(`"name":"w%d","version":"1.0.0"`, w)
			d := project(1 + r.Intn(3))
			var peers map[string]string
			if chance(0.3) {
				peers = project(1)
			}
			sc.workspaces[dir] = print(head, d, peers)
			sc.afterWorkspace[dir] = sc.workspaces[dir]
			if chance(0.6) {
				sc.afterWorkspace[dir] = print(head, edit(d), peers)
			}
		}
		return sc
	}
	sc.pkg = print(`"name":"app"`, deps, nil)
	sc.after = print(`"name":"app"`, edit(deps), nil)
	return sc
}

var randomDep = regexp.MustCompile(`"(p\d)":"([^"]*)"`)

// randomPrerelease is randomScenario with some versions made pre-releases,
// some unions that start with an exact version, and some latest tags below
// the highest version.
func randomPrerelease(seed int64) scenario {
	sc := randomScenario(seed)
	r := rand.New(rand.NewSource(-1 - seed))
	renames := []map[string]string{
		{"2.0.0": "2.0.0-b.1", "2.1.0": "2.0.0-b.2", "3.0.0": "2.0.0"},
		{"2.0.0": "2.0.0-b.1", "2.1.0": "2.0.0-b.2", "3.0.0": "3.0.0-b.1"},
		{"3.0.0": "3.0.0-rc.1"},
		{"1.0.0": "1.0.0-b.1", "1.1.0": "1.0.0-b.2", "2.0.0": "1.0.0"},
		{},
	}
	exact := r.Float64() < 0.4
	version := regexp.MustCompile(`\d\.\d\.\d`)
	names := map[string]map[string]string{}
	for i := range sc.registry {
		names[sc.registry[i].name] = renames[r.Intn(len(renames))]
	}
	as := func(name, rng string) string {
		if exact && strings.Contains(rng, "||") {
			rng = rng[1:]
		}
		return version.ReplaceAllStringFunc(rng, func(v string) string {
			if to, ok := names[name][v]; ok {
				return to
			}
			return v
		})
	}
	for i := range sc.registry {
		p := &sc.registry[i]
		for k := range p.versions {
			f := &p.versions[k]
			f.v = as(p.name, f.v)
			for _, list := range [][][2]string{f.deps, f.peer} {
				for j := range list {
					list[j][1] = as(list[j][0], list[j][1])
				}
			}
		}
		if r.Float64() < 0.3 {
			var at []string
			for _, f := range p.versions {
				if f.stage == 0 {
					at = append(at, f.v)
				}
			}
			p.latest = map[int]string{0: at[r.Intn(len(at))]}
		}
	}
	text := func(s string) string {
		return randomDep.ReplaceAllStringFunc(s, func(s string) string {
			m := randomDep.FindStringSubmatch(s)
			return fmt.Sprintf("%q:%q", m[1], as(m[1], m[2]))
		})
	}
	sc.name, sc.pkg, sc.after = "pre-"+sc.name, text(sc.pkg), text(sc.after)
	for _, m := range []map[string]string{sc.workspaces, sc.afterWorkspace} {
		for k := range m {
			m[k] = text(m[k])
		}
	}
	return sc
}

// randomCase is the project of a seed, by GUGET_ORACLE_RANDOM_KIND.
func randomCase(seed int64) scenario {
	switch os.Getenv("GUGET_ORACLE_RANDOM_KIND") {
	case "pre":
		return randomPrerelease(seed)
	case "over":
		return randomOverride(seed)
	}
	return randomScenario(seed)
}

// randomOverride is randomScenario with overrides, which the edit adds,
// changes, removes or keeps.
func randomOverride(seed int64) scenario {
	sc := randomScenario(seed)
	r := rand.New(rand.NewSource(-1 - seed))
	pick := func() (string, string) {
		p := sc.registry[r.Intn(len(sc.registry))]
		var at []string
		for _, f := range p.versions {
			if f.stage == 0 {
				at = append(at, f.v)
			}
		}
		v := at[r.Intn(len(at))]
		if r.Float64() < 0.15 {
			v = "^" + v
		}
		return p.name, v
	}
	was, now := map[string]string{}, map[string]string{}
	for range r.Intn(3) {
		k, v := pick()
		was[k] = v
		if r.Float64() < 0.7 {
			now[k] = v
		}
	}
	if len(was) == 0 || r.Float64() < 0.5 {
		k, v := pick()
		now[k] = v
	}
	with := func(pkg string, over map[string]string) string {
		if len(over) == 0 {
			return pkg
		}
		b, _ := json.Marshal(over)
		return strings.TrimSuffix(pkg, "}") + `,"overrides":` + string(b) + "}"
	}
	sc.name, sc.pkg, sc.after = "over-"+sc.name, with(sc.pkg, was), with(sc.after, now)
	return sc
}

// randomScript installs each case in a container: stage 0, then stage 1
// three times, each with other delays in the registry's answers. bun 1.3
// waits forever on some of them.
const randomScript = `
one() {
  c=$1; d=/tmp/run/$c; mkdir -p $d /out/$c
  cp -r /cases/$c/0/. $d; cd $d
  export NO_COLOR=1 BUN_INSTALL_CACHE_DIR=/tmp/cache/$c/0
  BUN_CONFIG_REGISTRY=$BASE$c/0/ timeout 8 bun install --lockfile-only --no-progress > log 2>&1 || { cp log /out/$c/error0; return; }
  cp bun.lock /out/$c/lock0
  cp -r /cases/$c/1/. $d
  for n in 1 2 3; do
    cp /out/$c/lock0 bun.lock
    export BUN_INSTALL_CACHE_DIR=/tmp/cache/$c/$n
    if BUN_CONFIG_REGISTRY=$BASE$c/$n/ timeout 8 bun install --lockfile-only --no-progress > log 2>&1; then cp bun.lock /out/$c/lock1.$n; else cp log /out/$c/error1.$n; fi
  done
  [ -f /out/$c/lock1.1 ] && { cp /out/$c/lock1.1 bun.lock
  BUN_CONFIG_REGISTRY=$BASE$c/1/ timeout 8 bun install --lockfile-only --frozen-lockfile --no-progress > log 2>&1 || cp log /out/$c/frozen; }
  rm -rf $d /tmp/cache/$c
}
if [ -n "$1" ]; then one "$1"; else ls /cases | xargs -r -n1 -P2 sh /script/run.sh; fi
`

// TestRandomMatchesBun compares the builder with real bun on random
// projects. GUGET_ORACLE_RANDOM is FROM-TO, the seeds; GUGET_ORACLE_RANDOM_DIR
// keeps what bun wrote, so that a second run asks bun only for new seeds.
// GUGET_ORACLE_RANDOM_KIND=pre adds pre-releases. It needs its own folder.
func TestRandomMatchesBun(t *testing.T) {
	from, to, ok := strings.Cut(os.Getenv("GUGET_ORACLE_RANDOM"), "-")
	if !ok {
		t.Skip("set GUGET_ORACLE_RANDOM=FROM-TO to compare random projects with bun")
	}
	lo, _ := strconv.ParseInt(from, 10, 64)
	hi, _ := strconv.ParseInt(to, 10, 64)
	keep := os.Getenv("GUGET_ORACLE_RANDOM_DIR")
	if keep == "" {
		keep = t.TempDir()
	}
	for _, image := range bunImages {
		tag := image[strings.LastIndex(image, ":")+1:]
		t.Run(tag, func(t *testing.T) {
			out := filepath.Join(keep, tag)
			installRandom(t, image, out, lo, hi)
			compareRandom(t, tag, out, lo, hi)
		})
	}
}

func installRandom(t *testing.T, image, out string, lo, hi int64) {
	cases := map[string]scenario{}
	for seed := lo; seed < hi; seed++ {
		id := strconv.FormatInt(seed, 10)
		if _, err := os.Stat(filepath.Join(out, id)); err != nil {
			cases[id] = randomCase(seed)
		}
	}
	installCases(t, image, out, cases)
}

// installCases writes what bun makes of each case to its folder in out.
func installCases(t *testing.T, image, out string, cases map[string]scenario) {
	work := t.TempDir()
	for id, sc := range cases {
		for stage, files := range []struct {
			pkg string
			ws  map[string]string
		}{{sc.pkg, sc.workspaces}, {sc.after, sc.afterWorkspace}} {
			dir := filepath.Join(work, "cases", id, strconv.Itoa(stage))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeProject(t, dir, files.pkg, files.ws)
		}
	}
	if len(cases) == 0 {
		return
	}
	for _, dir := range []string{out, filepath.Join(work, "script")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "script", "run.sh"), []byte(randomScript), 0o644); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /CASE/RUN/NAME
		parts := strings.SplitN(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/", 3)
		if len(parts) < 3 {
			http.NotFound(w, r)
			return
		}
		name, _ := url.PathUnescape(parts[2])
		reg := newFakeRegistry("http://registry.test/", cases[parts[0]].registry...)
		if parts[1] != "0" {
			reg.stage = 1
		}
		if parts[1] > "1" {
			time.Sleep(time.Duration(rand.Intn(30)) * time.Millisecond)
		}
		doc := reg.document(name, true)
		if doc == nil {
			http.NotFound(w, r)
			return
		}
		data, _ := jsonMarshal(doc)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(data)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	cmd := exec.Command("podman", "run", "--rm", "--pull=never", "--network=host", "--tmpfs", "/tmp",
		"-v", filepath.Join(work, "cases")+":/cases:Z", "-v", filepath.Join(work, "script")+":/script:Z", "-v", out+":/out:Z",
		"-e", "BASE=http://"+ln.Addr().String()+"/", image, "sh", "/script/run.sh")
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
}

func compareRandom(t *testing.T, tag, out string, lo, hi int64) {
	counts, whys := map[string]int{}, map[string]int{}
	shown := 0
	for seed := lo; seed < hi; seed++ {
		dir := filepath.Join(out, strconv.FormatInt(seed, 10))
		read := func(name string) string {
			data, _ := os.ReadFile(filepath.Join(dir, name))
			return string(data)
		}
		lock0 := read("lock0")
		if lock0 == "" {
			counts["stage 0 failed"]++
			continue
		}
		sc := randomCase(seed)
		if sc.pkg == sc.after && maps.Equal(sc.workspaces, sc.afterWorkspace) {
			counts["no edit"]++
			continue
		}
		runs := []string{read("lock1.1"), read("lock1.2"), read("lock1.3")}
		// bun 1.3 may hang in one run and not in another.
		varies := slices.ContainsFunc(runs, func(r string) bool { return r != "" && r != runs[0] })
		if varies {
			counts["bun varies"]++
		}
		if runs[0] == "" {
			counts["bun failed"]++
			continue
		}
		if read("frozen") != "" {
			counts["bun refuses its own"]++
		}
		reg := newFakeRegistry("http://registry.test/", sc.registry...)
		reg.stage = 1
		res, err := Build(context.Background(), reg, Input{Lock: []byte(lock0), Root: []byte(sc.after), Members: members(sc, true), Release: tag[:3]})
		switch {
		case errors.Is(err, ErrUnsupported):
			counts["left"]++
			why := strings.TrimPrefix(err.Error(), "unsupported: ")
			var words []string
			for _, w := range strings.Fields(why) {
				if strings.HasPrefix(w, "p") && len(w) > 1 && w[1] >= '0' && w[1] <= '9' || strings.HasPrefix(w, "w0") || strings.HasPrefix(w, "w1") {
					w = "X"
				}
				words = append(words, w)
			}
			whys[strings.Join(words, " ")]++
			if want := os.Getenv("GUGET_ORACLE_RANDOM_WHY"); want != "" && strings.Contains(why, want) {
				t.Logf("seed %d: %s", seed, why)
			}
		case err != nil:
			counts["error"]++
			t.Errorf("seed %d: %v, and bun writes", seed, err)
		case varies:
			counts["written where bun varies"]++
			t.Errorf("seed %d: bun's result varies, the builder wrote one\n%s\n%s", seed, describe(sc), lineDiff(runs[0], string(res.Lockfile)))
		case string(res.Lockfile) == runs[0]:
			counts["same"]++
		default:
			counts["different"]++
			if shown++; shown <= 12 {
				t.Errorf("seed %d:\n%s\n%s", seed, describe(sc), lineDiff(runs[0], string(res.Lockfile)))
			} else {
				t.Errorf("seed %d differs", seed)
			}
		}
	}
	t.Logf("%s: %v", tag, counts)
	keys := make([]string, 0, len(whys))
	for k := range whys {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return whys[keys[i]] > whys[keys[j]] })
	for _, k := range keys {
		t.Logf("%5d %s", whys[k], k)
	}
}

// describe prints a random scenario.
func describe(sc scenario) string {
	var b strings.Builder
	for _, p := range sc.registry {
		for _, f := range p.versions {
			fmt.Fprintf(&b, "%s@%s stage %d deps %v peers %v optional %v\n", p.name, f.v, f.stage, f.deps, f.peer, f.peerOptional)
		}
	}
	fmt.Fprintf(&b, "before %s %v\nafter  %s %v\n", sc.pkg, sc.workspaces, sc.after, sc.afterWorkspace)
	return b.String()
}
