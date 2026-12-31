//go:build integration

package gomod

import (
	"cmp"
	"context"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// tidyCase is one random module: its files, and the edits made to it.
type tidyCase struct {
	name    string
	project map[string]string
	modules map[string][]string // the versions of each module, ascending
	edits   []tidyEdit
	// joint is set for several updates, which guget writes as one go get, and
	// dropped when tidy drops the requirements of some of them.
	joint, dropped bool
}

type tidyEdit struct{ name, version string } // version "none" removes

// TestRandomTidy compares guget's go.mod and go.sum with those of go get for
// each edit and go mod tidy (go 1.27.5 in a container) on random modules.
// Set GUGET_ORACLE_RANDOM to the number of modules, and GUGET_ORACLE_SEED to
// repeat a set.
func TestRandomTidy(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("GUGET_ORACLE_RANDOM"))
	if n == 0 {
		t.Skip("set GUGET_ORACLE_RANDOM to the number of random modules to compare")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	seed, _ := strconv.ParseInt(os.Getenv("GUGET_ORACLE_SEED"), 10, 64)
	rnd := rand.New(rand.NewSource(seed))
	universe := map[string]map[string]map[string]string{}
	var cases []*tidyCase
	root := t.TempDir()
	for i := range n {
		c := randomTidyCase(rnd, fmt.Sprintf("c%d", i), universe)
		cases = append(cases, c)
		writeFiles(t, filepath.Join(root, c.name, "work"), c.project)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: sumProxy{modules: universe}}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	proxy := "http://" + ln.Addr().String()

	// The go command does not end on some of the modules: they count as failed.
	each := func(script string) {
		out, err := goShell(t, root, proxy, `ls -d c* | xargs -P 6 -I{} sh -c 'cd /work/{} && timeout -k 1 20 sh ./`+script+` > `+script+`.out 2>&1; echo $? > `+script+`.code'`)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	for _, c := range cases {
		writeFiles(t, filepath.Join(root, c.name), map[string]string{"first": "cd work && go mod tidy && touch go.sum\n"})
	}
	each("first")
	var ready []*tidyCase
	for _, c := range cases {
		dir := filepath.Join(root, c.name)
		if strings.TrimSpace(readFile(t, filepath.Join(dir, "first.code"))) != "0" {
			os.WriteFile(filepath.Join(dir, "second"), []byte("exit 1\n"), 0o644)
			continue
		}
		c.mutate(t, rnd, filepath.Join(dir, "work"))
		script := "cp -r work tool && cd tool"
		for _, e := range c.edits {
			if e.version == "none" {
				script += " && go mod edit -droprequire=" + e.name
			} else {
				script += " && go get " + e.name + "@" + e.version
			}
		}
		writeFiles(t, dir, map[string]string{"second": script + " && go mod tidy\n"})
		ready = append(ready, c)
	}
	each("second")

	// Guget writes several updates as one go get, less those the others go past,
	// and less those whose requirements go mod tidy drops, unless it drops all.
	type result struct {
		mod, sum string
		settled  bool
		why      string
	}
	results := map[string]result{}
	for _, c := range cases {
		dir := filepath.Join(root, c.name)
		script := "exit 1\n"
		if len(c.edits) > 0 {
			var r result
			r.mod, r.sum, r.settled, r.why = gugetFiles(t, sumTestAdapter(t, proxy), filepath.Join(dir, "work"), c.edits)
			results[c.name] = r
			if len(c.edits) > 1 && r.why == "" && c.edits[0].version != "none" {
				var all, kept string
				for _, e := range c.edits {
					arg := " " + e.name + "@" + e.version
					switch v := requiredVersion(t, r.mod, e.name); {
					case v == e.version:
						kept += arg
						fallthrough
					case v == "":
						all += arg
					}
				}
				c.joint, c.dropped = true, kept != "" && kept != all
				script = "rm -rf tool && cp -r work tool && cd tool && go get" + cmp.Or(kept, all) + " && go mod tidy\n"
			}
		}
		writeFiles(t, dir, map[string]string{"third": script})
	}
	kept := map[string][2]string{}
	files := func(dir string) [2]string {
		if _, err := os.Stat(filepath.Join(dir, "tool")); err != nil {
			return [2]string{}
		}
		return [2]string{readFile(t, filepath.Join(dir, "tool", "go.mod")), readFile(t, filepath.Join(dir, "tool", "go.sum"))}
	}
	for _, c := range ready {
		kept[c.name] = files(filepath.Join(root, c.name))
	}
	each("third")

	same, together, dropping, rewritten, different, left := 0, 0, 0, 0, 0, map[string]int{}
	for _, c := range ready {
		if len(c.edits) == 0 {
			continue
		}
		dir := filepath.Join(root, c.name)
		mod, sum, settled, why := results[c.name].mod, results[c.name].sum, results[c.name].settled, results[c.name].why
		failed := strings.TrimSpace(readFile(t, filepath.Join(dir, "second.code"))) != "0"
		toolMod, toolSum := kept[c.name][0], kept[c.name][1]
		if c.joint {
			failed = true // the third script has it
		}
		if c.dropped {
			dropping++
		}
		if why == "" && (failed || mod != toolMod || sum != toolSum) && strings.TrimSpace(readFile(t, filepath.Join(dir, "third.code"))) == "0" {
			failed = false
			toolMod, toolSum = files(dir)[0], files(dir)[1]
			together++
		}
		switch {
		case why != "":
			left[reasonKind(why)]++
		case !failed && mod == toolMod && sum == toolSum:
			same++
			if settled {
				rewritten++
			}
		default:
			different++
			if different <= 5 {
				t.Errorf("seed %d %s: %v\nbefore:\n%s\nguget:\n%s\ngo:\n%s\ngo.sum differs:\n%s\n%s", seed, c.name, c.edits,
					readFile(t, filepath.Join(dir, "work", "go.mod")), mod, toolMod, lineDiff(sum, toolSum), readFile(t, filepath.Join(dir, "second.out")))
			}
		}
	}
	t.Logf("seed %d: %d same (%d with go.mod rewritten, %d as one go get, %d with an update dropped), %d different, left: %v", seed, same, rewritten, together, dropping, different, left)
}

// lineDiff is the lines a has and b lacks, with "-", and the reverse, with "+".
func lineDiff(a, b string) string {
	var out []string
	for _, d := range []struct{ sign, in, notIn string }{{"-", a, b}, {"+", b, a}} {
		for _, line := range strings.Split(d.in, "\n") {
			if !slices.Contains(strings.Split(d.notIn, "\n"), line) {
				out = append(out, d.sign+line)
			}
		}
	}
	return strings.Join(out, "\n")
}

// requiredVersion is what the go.mod text requires name at, or "".
func requiredVersion(t *testing.T, text, name string) string {
	t.Helper()
	f, err := modfile.Parse("go.mod", []byte(text), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.Require {
		if r.Mod.Path == name {
			return r.Mod.Version
		}
	}
	return ""
}

// reasonKind is why without its names and versions.
func reasonKind(why string) string {
	words := strings.Fields(why)
	for i, w := range words {
		if strings.Contains(w, "example.com/") {
			words[i] = "X"
		} else if strings.Trim(w, "v.0123456789:") == "" {
			words[i] = "V"
		}
	}
	return strings.Join(words, " ")
}

// gugetFiles are go.mod and go.sum after edits to the module in dir, which
// stays as it is, or why guget leaves them. settled reports a go.mod that
// tidy rewrote.
func gugetFiles(t *testing.T, a *Adapter, dir string, edits []tidyEdit) (mod, sum string, settled bool, why string) {
	t.Helper()
	ctx := context.Background()
	gomod, gosum := filepath.Join(dir, "go.mod"), filepath.Join(dir, "go.sum")
	projects, warnings := a.Load(dir, []string{gomod})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("Load: %v %v", projects, warnings)
	}
	p := projects[0]
	var changes []edit.Change
	var moves []ecosystem.LockMove
	var ahead []int
	var versions []string
	for _, e := range edits {
		i := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == e.name })
		if i >= 0 && e.version != "none" {
			ahead, versions = append(ahead, i), append(versions, e.version)
		}
	}
	if len(ahead) > 1 {
		a.ReadAhead(ctx, p, ahead, versions)
	}
	for _, e := range edits {
		i := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == e.name })
		if i < 0 {
			out, err := a.AddDependency(ctx, changes, p, e.name, e.version, "")
			if err != nil {
				return "", "", false, err.Error()
			}
			changes, moves = out, append(moves, ecosystem.LockMove{Name: e.name, Version: e.version})
			continue
		}
		if e.version == "none" {
			out, err := a.RemoveDependency(ctx, changes, p, i)
			if err != nil {
				return "", "", false, err.Error()
			}
			changes = out
			continue
		}
		up, err := a.UpdateVersion(ctx, changes, p, i, e.version)
		if err != nil {
			return "", "", false, err.Error()
		}
		changes, moves = up.Changes, append(moves, up.Lock...)
	}
	var whole ecosystem.Settled
	change, _, ok, why, err := a.WriteLock(ecosystem.WithSettled(ctx, &whole), gosum, changes, moves)
	if err != nil {
		return "", "", false, err.Error()
	}
	if !ok {
		return "", "", false, why
	}
	data, err := edit.ReadAfter(changes, gomod)
	if err != nil {
		t.Fatal(err)
	}
	mod, sum = string(data), readFile(t, gosum)
	if whole.Change.Path != "" {
		mod = string(whole.Change.After)
	}
	if change.Path != "" {
		sum = string(change.After)
	}
	return mod, sum, whole.Change.Path != "", ""
}

func pick[T any](rnd *rand.Rand, list []T) T { return list[rnd.Intn(len(list))] }

// randomTidyCase adds the modules of a random case to universe.
func randomTidyCase(rnd *rand.Rand, name string, universe map[string]map[string]map[string]string) *tidyCase {
	c := &tidyCase{name: name, modules: map[string][]string{}}
	base := "example.com/" + name + "/"
	var paths []string
	for i := range 4 + rnd.Intn(6) {
		p := base + "m" + strconv.Itoa(i)
		if i > 0 && rnd.Intn(8) == 0 {
			p = paths[i-1] + "/n" // a nested module
		}
		paths = append(paths, p)
		versions := []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0-rc.1"}
		c.modules[p] = versions[:1+rnd.Intn(4)]
	}
	goLines := []string{"1.16", "1.20", "1.21", "1.21", "1.21", "1.21", "1.22", "1.22", "1.23.0", "1.26", "1.27"}
	mains := []string{"1.17", "1.18", "1.20", "1.21", "1.21", "1.22", "1.22", "1.23.0", "1.24", "1.27", "1.27.0"}
	if rnd.Intn(4) == 0 { // an old module of old ones
		goLines = []string{"1.16", "1.17", "1.17", "1.18", "1.18", "1.20"}
		mains = []string{"1.17", "1.17", "1.18", "1.19", "1.20"}
	}
	imports := func(from, most int) map[string]string { // package -> module
		out := map[string]string{}
		for range rnd.Intn(most + 1) {
			j := from + rnd.Intn(len(paths)-from)
			if rnd.Intn(12) == 0 {
				j = rnd.Intn(len(paths)) // a cycle
			}
			p := paths[j]
			if rnd.Intn(3) == 0 {
				p += "/s"
			}
			out[p] = paths[j]
		}
		return out
	}
	source := func(pkg string, imports map[string]string, tag string) string {
		names := make([]string, 0, len(imports))
		for p := range imports {
			names = append(names, p)
		}
		sort.Strings(names)
		s := goFile(pkg, names...)
		if tag != "" {
			s = "//go:build " + tag + "\n\n" + s
		}
		return s
	}
	files := func(from, most int, requires map[string]bool) map[string]string {
		out := map[string]string{}
		for _, f := range []struct {
			name, tag string
			odds      int
		}{{"p.go", "", 1}, {"p_test.go", "", 2}, {"p_windows.go", "", 6}, {"tag.go", "cgo && !linux", 6}, {"gen.go", "ignore", 6}, {"s/s.go", "", 1}, {"s/s_test.go", "", 4}} {
			if rnd.Intn(f.odds) > 0 {
				continue
			}
			got := imports(from, most)
			pkg := "p"
			if strings.HasPrefix(f.name, "s/") {
				pkg = "s"
			}
			out[f.name] = source(pkg, got, f.tag)
			if f.tag != "ignore" {
				for _, m := range got {
					requires[m] = true
				}
			}
		}
		return out
	}
	lines := func(self string, requires map[string]bool) []string {
		var out []string
		for _, p := range paths {
			if p != self && (requires[p] || rnd.Intn(12) == 0) {
				out = append(out, p+" "+pick(rnd, c.modules[p]))
			}
		}
		return out
	}
	for i, p := range paths {
		universe[p] = map[string]map[string]string{}
		for _, v := range c.modules[p] {
			requires := map[string]bool{}
			f := files(min(i+1, len(paths)-1), 2, requires)
			for name, content := range f { // no package imports itself
				f[name] = strings.ReplaceAll(strings.ReplaceAll(content, "import _ \""+p+"\"\n", ""), "import _ \""+p+"/s\"\n", "")
			}
			f["go.mod"] = gomodFile(p, pick(rnd, goLines), lines(p, requires)...)
			universe[p][v] = f
		}
	}
	requires := map[string]bool{}
	c.project = files(0, 4, requires)
	c.project["go.mod"] = gomodFile("example.com/main", pick(rnd, mains), lines("", requires)...)
	return c
}

// mutate changes the tidied module in dir as people do, and picks c's edits.
func (c *tidyCase) mutate(t *testing.T, rnd *rand.Rand, dir string) {
	t.Helper()
	gomod := filepath.Join(dir, "go.mod")
	f, err := modfile.Parse(gomod, []byte(readFile(t, gomod)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Require) == 0 {
		return
	}
	if rnd.Intn(3) == 0 { // a file that imports what is there, or no longer
		delete(c.project, pick(rnd, []string{"p_test.go", "p_windows.go", "s/s.go"}))
		r := pick(rnd, f.Require)
		c.project["more.go"] = goFile("p", r.Mod.Path)
		if err := os.RemoveAll(filepath.Join(dir, "s")); err != nil {
			t.Fatal(err)
		}
		os.Remove(filepath.Join(dir, "p_test.go"))
		os.Remove(filepath.Join(dir, "p_windows.go"))
		for name, content := range c.project {
			if name != "go.mod" {
				writeFiles(t, dir, map[string]string{name: content})
			}
		}
	}
	text := readFile(t, gomod)
	if rnd.Intn(4) == 0 { // a requirement line lost
		lines := strings.SplitAfter(text, "\n")
		var at []int
		for i, line := range lines {
			if strings.Contains(line, " // indirect") {
				at = append(at, i)
			}
		}
		if len(at) > 0 {
			i := pick(rnd, at)
			text = strings.Join(slices.Delete(lines, i, i+1), "")
		}
	}
	if rnd.Intn(6) == 0 {
		text = strings.Replace(text, "\ngo "+f.Go.Version+"\n", "\ngo "+pick(rnd, []string{"1.17", "1.19", "1.21", "1.21"})+"\n", 1)
	}
	if rnd.Intn(8) == 0 {
		text += "\ntool " + pick(rnd, f.Require).Mod.Path + pick(rnd, []string{"", "/s"}) + "\n"
	}
	if rnd.Intn(8) == 0 {
		now, _ := modfile.Parse(gomod, []byte(text), nil)
		text = strings.Replace(text, "\ngo "+now.Go.Version+"\n", "\ngo "+now.Go.Version+"\n\ntoolchain go"+pick(rnd, []string{"1.22.3", "1.24.1", "1.27.4"})+"\n", 1)
	}
	writeFiles(t, dir, map[string]string{"go.mod": text})
	now, err := modfile.Parse(gomod, []byte(text), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	if rnd.Intn(4) == 0 { // update, without a package
		for _, r := range now.Require {
			if v := c.modules[r.Mod.Path][len(c.modules[r.Mod.Path])-1]; v != r.Mod.Version {
				c.edits = append(c.edits, tidyEdit{r.Mod.Path, v})
			}
		}
		return
	}
	remove := rnd.Intn(4) == 0 // guget plans removals apart from updates
	for range 1 + rnd.Intn(3) {
		if len(now.Require) == 0 {
			return
		}
		r := pick(rnd, now.Require).Mod
		if seen[r.Path] {
			continue
		}
		seen[r.Path] = true
		if remove {
			c.edits = append(c.edits, tidyEdit{r.Path, "none"})
			continue
		}
		v := pick(rnd, c.modules[r.Path])
		if rnd.Intn(4) > 0 {
			v = c.modules[r.Path][len(c.modules[r.Path])-1] // most edits raise
		}
		if v != r.Version {
			c.edits = append(c.edits, tidyEdit{r.Path, v})
		}
	}
}
