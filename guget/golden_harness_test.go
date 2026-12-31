package main

// Shared harness for the golden frame and JSON tests:
// tui_nuget_states_golden_test.go, cli_nuget_golden_test.go, and
// tui_ecosystem_baseline_golden_test.go.
//
// Re-record their golden files after a deliberate change with
//
//	GUGET_GOLDEN_RECORD=1 go test -run 'Golden' .
//
// GUGET_GOLDEN_RECORD is the variable TestNuGetOnlyFramesMatchRecordedRelease
// already uses; any non-empty value records instead of comparing. Narrow -run
// to one test or subtest to re-record only its files, and review the diff of
// testdata/ before committing it: each changed byte is a change users see.
// Without the variable a test fails on any difference and prints the recorded
// and current output as plain text.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

// goldenRecording reports whether golden files are re-recorded instead of
// compared.
func goldenRecording() bool { return os.Getenv("GUGET_GOLDEN_RECORD") != "" }

// assertGolden compares got with testdata/<name>, or writes it there when
// recording. plain turns the content into readable text for the failure
// message.
func assertGolden(t *testing.T, name, got string, plain func(string) string) {
	t.Helper()
	golden := filepath.Join("testdata", filepath.FromSlash(name))
	if goldenRecording() {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (record it with GUGET_GOLDEN_RECORD=1)", err)
	}
	if got != string(want) {
		t.Errorf("%s changed; re-record with GUGET_GOLDEN_RECORD=1 if this is intended.\n--- recorded\n%s\n--- now\n%s", name, plain(string(want)), plain(got))
	}
}

// loopbackPort matches the port of a test server's loopback URL, which
// changes on every run. Ports are replaced digit for digit, so a URL keeps
// its width in a frame even where a column cuts it short.
var loopbackPort = regexp.MustCompile(`(127\.0\.0\.1:)([0-9]+)`)

// normalizeFrame replaces what differs between runs and machines: the
// workspace root, the test server's port, and on Windows the path
// separator.
func normalizeFrame(t *testing.T, frame, root string) string {
	t.Helper()
	frame = maskPorts(replaceRoot(frame, root))
	if runtime.GOOS == "windows" {
		// A backslash after ESC ends an OSC sequence; every other one is a
		// path separator.
		frame = pathSeparator.ReplaceAllString(frame, "$1/")
	}
	if tmp := os.TempDir(); strings.Contains(frame, tmp) {
		t.Fatalf("frame shows a temporary path that differs between machines:\n%s", stripFrame(frame))
	}
	return frame
}

var pathSeparator = regexp.MustCompile(`(^|[^\x1b])\\`)

// replaceRoot writes the workspace root as <root>, in the form the test
// created and in its resolved form (macOS /private/var, Windows long
// names), plainly and escaped inside JSON strings.
func replaceRoot(s, root string) string {
	roots := []string{root}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != root {
		roots = append(roots, resolved)
	}
	slices.SortFunc(roots, func(a, b string) int { return len(b) - len(a) })
	for _, r := range roots {
		escaped, _ := json.Marshal(r)
		s = strings.ReplaceAll(s, strings.Trim(string(escaped), `"`), "<root>")
		s = strings.ReplaceAll(s, r, "<root>")
	}
	return s
}

// maskPorts replaces each digit of a loopback URL's port with P.
func maskPorts(s string) string {
	return loopbackPort.ReplaceAllStringFunc(s, func(m string) string {
		parts := loopbackPort.FindStringSubmatch(m)
		return parts[1] + strings.Repeat("P", len(parts[2]))
	})
}

// isolateGitIgnores keeps the user's git configuration and global ignore
// file out of the workspace walk, which reads them even outside a
// repository.
func isolateGitIgnores(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	empty := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
}

// goldenApp drives a real App headlessly, as main does: it loads the
// workspace at root through the normal reload, runs every effect, and lets
// tests press keys once the loads settle.
type goldenApp struct {
	t      *testing.T
	m      *App
	root   string
	events chan ui.Event
	// inFlight counts effects still running. Metadata fetches send from
	// their own goroutines and are tracked through the app's state instead.
	inFlight atomic.Int32
	// settledWhen overrides the default settle condition.
	settledWhen func(*App) bool
}

func newGoldenApp(t *testing.T, root string, width, height int) *goldenApp {
	t.Helper()
	return newGoldenAppWhen(t, root, width, height, nil)
}

// newGoldenAppWhen is newGoldenApp with a settle condition other than
// loaded, for frames taken while a load is still running.
func newGoldenAppWhen(t *testing.T, root string, width, height int, settled func(*App) bool) *goldenApp {
	t.Helper()
	return newGoldenAppWith(t, root, width, height, settled, BuiltFlags{NoUpdateCheck: true, NoMouse: true})
}

// newGoldenAppWith is newGoldenAppWhen with the app started with flags.
func newGoldenAppWith(t *testing.T, root string, width, height int, settled func(*App) bool, flags BuiltFlags) *goldenApp {
	t.Helper()
	isolateGitIgnores(t)
	initTheme("auto-dark", false)
	rebuildStyles()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	g := &goldenApp{t: t, root: root, events: make(chan ui.Event, 4096), settledWhen: settled}
	send := func(e ui.Event) {
		select {
		case g.events <- e:
		case <-ctx.Done():
		}
	}
	m := NewApp(root, &workspaceSnapshot{}, nil, flags)
	m.lifecycle = ctx
	m.SetSender(send)
	m.watchInputs = &workspaceWatchInputs{}
	g.m = m
	g.handle(ui.ResizeEvent{Width: width, Height: height})
	m.requestReload(reloadRequestedMsg{reason: initialLoadReason})
	g.settle()
	return g
}

func (g *goldenApp) run(effect ui.Effect) {
	if effect == nil {
		return
	}
	g.inFlight.Add(1)
	go func() {
		defer g.inFlight.Add(-1)
		result := effect()
		switch r := result.(type) {
		case nil:
		case ui.Effects:
			for _, e := range r {
				g.run(e)
			}
		default:
			select {
			case g.events <- r:
			case <-g.m.lifecycle.Done():
			}
		}
	}()
}

func (g *goldenApp) handle(e ui.Event) { g.run(g.m.HandleEvent(e)) }

// loaded reports whether the workspace, the other ecosystems' projects and
// every package's metadata have arrived. The ecosystems load on a goroutine
// the harness does not count, so a slow load is waited on by its flag.
func loaded(m *App) bool {
	return answered(m) && m.packages.settled.cancel == nil && m.packages.needs.cancel == nil // no run of settleRows or readRowNeeds
}

// answered is loaded while the rows may still be settling.
func answered(m *App) bool {
	if m.ctx.Reloading || m.ctx.Loading || m.ctx.Saving || m.eco.loading || m.ctx.PendingPackages.Len() > 0 || len(m.projects.items) == 0 ||
		slices.ContainsFunc(m.eco.batches, func(b *assessBatch) bool { return !b.done }) {
		return false
	}
	for _, p := range m.eco.projects {
		if p.assessments == nil {
			return false
		}
	}
	return true
}

// settle handles events until the app is idle: the settle condition holds,
// no effect is running, and no event arrives for a short while.
func (g *goldenApp) settle() {
	g.t.Helper()
	settled := g.settledWhen
	if settled == nil {
		settled = loaded
	}
	// A workspace of 300 projects takes 20 seconds to load on a busy Windows runner.
	deadline := time.After(time.Minute)
	const quiet = 30 * time.Millisecond
	timer := time.NewTimer(quiet)
	defer timer.Stop()
	for {
		select {
		case e := <-g.events:
			if _, tick := e.(interface{ isSpinnerTick() }); tick {
				continue // the spinner stays on its first frame
			}
			g.handle(e)
			timer.Reset(quiet)
		case <-timer.C:
			if settled(g.m) && g.inFlight.Load() == 0 && len(g.events) == 0 {
				return
			}
			timer.Reset(quiet)
		case <-deadline:
			g.t.Fatalf("the app did not settle: reloading %v loading %v saving %v pending %v projects %d",
				g.m.ctx.Reloading, g.m.ctx.Loading, g.m.ctx.Saving, g.m.ctx.PendingPackages.ToSlice(), len(g.m.projects.items))
		}
	}
}

// press sends keys, letting the app settle after each. A name longer than
// one rune is a named key; "text:abc" types each rune of abc.
func (g *goldenApp) press(keys ...string) {
	g.t.Helper()
	for _, key := range keys {
		if text, ok := strings.CutPrefix(key, "text:"); ok {
			for _, r := range text {
				g.handle(ui.KeyPress(ui.Key{Code: r, Text: string(r)}))
			}
			g.settle()
			continue
		}
		g.handle(ui.KeyPress(goldenKey(key)))
		g.settle()
	}
}

func goldenKey(name string) ui.Key {
	switch name {
	case "tab":
		return ui.Key{Code: ui.KeyTab}
	case "down":
		return ui.Key{Code: ui.KeyDown}
	case "up":
		return ui.Key{Code: ui.KeyUp}
	case "enter":
		return ui.Key{Code: ui.KeyEnter}
	case "esc":
		return ui.Key{Code: ui.KeyEscape}
	case "space":
		return ui.Key{Code: ' ', Text: " "}
	}
	if rest, ok := strings.CutPrefix(name, "ctrl+"); ok && len(rest) == 1 {
		return ui.Key{Code: rune(rest[0]), Mod: ui.ModCtrl}
	}
	r := []rune(name)
	if len(r) != 1 {
		panic("unknown key " + name)
	}
	return ui.Key{Code: r[0], Text: name}
}

// frame renders the app with run-specific text normalized.
func (g *goldenApp) frame() string {
	g.t.Helper()
	return normalizeFrame(g.t, g.m.Render().Content, g.root)
}

// selectProject moves the project cursor to the item named name ("All
// Projects" for the combined view) and focuses the package list.
func (g *goldenApp) selectProject(name string) {
	g.t.Helper()
	for i, item := range g.m.projects.items {
		if item.name == name || name == "All Projects" && item.isAll() {
			g.m.focus = focusProjects
			for g.m.projects.cursor != i {
				if g.m.projects.cursor < i {
					g.handle(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
				} else {
					g.handle(ui.KeyPress(ui.Key{Code: ui.KeyUp}))
				}
			}
			g.settle()
			g.press("enter")
			return
		}
	}
	var names []string
	for _, item := range g.m.projects.items {
		names = append(names, item.name)
	}
	g.t.Fatalf("no project %q in %v", name, names)
}

// selectPackage moves the package cursor to the row named name.
func (g *goldenApp) selectPackage(name string) {
	g.t.Helper()
	for i, row := range g.m.packages.rows {
		if row.name == name {
			for g.m.packages.cursor != i {
				if g.m.packages.cursor < i {
					g.handle(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
				} else {
					g.handle(ui.KeyPress(ui.Key{Code: ui.KeyUp}))
				}
			}
			g.settle()
			return
		}
	}
	var names []string
	for _, row := range g.m.packages.rows {
		names = append(names, row.name)
	}
	g.t.Fatalf("no package %q in %v", name, names)
}

// goldenFeedVersion is one version of a package on the fake NuGet feed.
type goldenFeedVersion struct {
	version string
	// frameworks become dependency groups, which is how a registration
	// tells NuGet the frameworks a version supports. deps apply to every
	// group: package ID to version range.
	frameworks  []string
	deps        map[string]string
	unlisted    bool
	vulnerable  int    // severity + 1; 0 has no advisory
	deprecation string // message; empty is not deprecated
	alternate   string // alternate package of the deprecation
	notes       string // nuspec releaseNotes
	assembly    bool   // the .nupkg has lib/net45/<id>.dll
}

// goldenFeedPackage is a package on the fake feed. fail answers the
// registration request instead of the versions: "broken" with JSON that does
// not parse, "missing" with 404, "hang" by blocking until the test ends.
type goldenFeedPackage struct {
	id          string
	description string
	authors     string
	projectURL  string
	versions    []goldenFeedVersion
	fail        string
}

// goldenFeed serves NuGet V3 resources for a fixed set of packages: the
// service index, registrations, search, and nuspec files.
type goldenFeed struct {
	*httptest.Server
	packages map[string]goldenFeedPackage
	release  chan struct{}
	hang     bool
	// indexReads counts the requests for the service index.
	indexReads atomic.Int64
	// registrationReads counts the registration requests, by lower-cased
	// package ID.
	registrationMu    sync.Mutex
	registrationReads map[string]int
	// gate, when set, holds each registration request until it returns.
	gate func(id string, r *http.Request)
}

// registrationReadsOf is how many times the feed served id's registration.
func (f *goldenFeed) registrationReadsOf(id string) int {
	f.registrationMu.Lock()
	defer f.registrationMu.Unlock()
	return f.registrationReads[strings.ToLower(id)]
}

// newGoldenFeed starts the feed. Packages whose fail is "hang" block only
// when hang is true; otherwise they are served normally.
func newGoldenFeed(t *testing.T, packages []goldenFeedPackage, hang bool) *goldenFeed {
	t.Helper()
	f := &goldenFeed{packages: map[string]goldenFeedPackage{}, release: make(chan struct{}), hang: hang}
	for _, p := range packages {
		f.packages[strings.ToLower(p.id)] = p
	}
	f.Server = serveHTTP(http.HandlerFunc(f.serve))
	// Cleanups run last first: release blocked handlers, then close.
	t.Cleanup(f.Close)
	t.Cleanup(func() { close(f.release) })
	return f
}

func (f *goldenFeed) indexURL() string { return f.URL + "/v3/index.json" }

func (f *goldenFeed) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path
	switch {
	case path == "/v3/index.json":
		f.indexReads.Add(1)
		fmt.Fprintf(w, `{"version":"3.0.0","resources":[
{"@id":"%[1]s/search","@type":"SearchQueryService/3.5.0"},
{"@id":"%[1]s/registration/","@type":"RegistrationsBaseUrl/3.6.0"},
{"@id":"%[1]s/flat/","@type":"PackageBaseAddress/3.0.0"}]}`, f.URL)
	case path == "/search":
		f.search(w, r.URL.Query().Get("q"))
	case strings.HasPrefix(path, "/registration/") && strings.HasSuffix(path, "/index.json"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/registration/"), "/index.json")
		f.registrationMu.Lock()
		if f.registrationReads == nil {
			f.registrationReads = map[string]int{}
		}
		f.registrationReads[strings.ToLower(id)]++
		f.registrationMu.Unlock()
		if f.gate != nil {
			f.gate(id, r)
		}
		f.registration(w, r, id)
	case strings.HasPrefix(path, "/flat/") && strings.HasSuffix(path, ".nuspec"):
		parts := strings.Split(strings.TrimPrefix(path, "/flat/"), "/")
		if len(parts) != 3 {
			http.NotFound(w, r)
			return
		}
		f.nuspec(w, r, parts[0], parts[1])
	case strings.HasPrefix(path, "/flat/") && strings.HasSuffix(path, ".nupkg"):
		f.nupkg(w, r)
	default:
		http.NotFound(w, r)
	}
}

// nupkg serves a package with its assembly, or an empty one.
func (f *goldenFeed) nupkg(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/flat/"), "/")
	p := f.packages[parts[0]]
	for _, v := range p.versions {
		if len(parts) == 3 && v.version == parts[1] {
			out := configPackage{ID: p.id, Version: v.version, Files: []string{"tools/readme.txt"}}
			if v.assembly {
				out.Assemblies = []configAssembly{{Path: "lib/net45/" + p.id + ".dll", Version: v.version + ".0"}}
			}
			serveNupkg(w, configPackages{}, out)
			return
		}
	}
	http.NotFound(w, r)
}

func (f *goldenFeed) registration(w http.ResponseWriter, r *http.Request, id string) {
	p, ok := f.packages[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch p.fail {
	case "broken":
		fmt.Fprint(w, `{"items": [ this is not JSON`)
		return
	case "missing":
		http.NotFound(w, r)
		return
	case "hang":
		if f.hang {
			select {
			case <-f.release:
			case <-r.Context().Done():
			}
			return
		}
	}
	type entry = map[string]any
	var items []entry
	for _, v := range p.versions {
		catalog := entry{"id": p.id, "version": v.version, "description": p.description, "authors": p.authors, "listed": !v.unlisted}
		if p.projectURL != "" {
			catalog["projectUrl"] = p.projectURL
		}
		var groups []entry
		for _, fw := range v.frameworks {
			var deps []entry
			for _, name := range goldenSortedKeys(v.deps) {
				deps = append(deps, entry{"id": name, "range": v.deps[name]})
			}
			groups = append(groups, entry{"targetFramework": fw, "dependencies": deps})
		}
		if groups != nil {
			catalog["dependencyGroups"] = groups
		}
		if v.vulnerable > 0 {
			catalog["vulnerabilities"] = []entry{{
				"advisoryUrl": "https://github.com/advisories/GHSA-gold-en00-" + strings.ToLower(strings.ReplaceAll(p.id, ".", "")),
				"severity":    fmt.Sprint(v.vulnerable - 1),
			}}
		}
		if v.deprecation != "" {
			deprecation := entry{"message": v.deprecation, "reasons": []string{"Legacy"}}
			if v.alternate != "" {
				deprecation["alternatePackage"] = entry{"id": v.alternate, "range": "*"}
			}
			catalog["deprecation"] = deprecation
		}
		items = append(items, entry{"catalogEntry": catalog})
	}
	lower, upper := "", ""
	if len(items) > 0 {
		lower, upper = p.versions[0].version, p.versions[len(p.versions)-1].version
	}
	data, err := json.Marshal(entry{"count": 1, "items": []entry{{"count": len(items), "lower": lower, "upper": upper, "items": items}}})
	if err != nil {
		panic(err)
	}
	w.Write(data)
}

func (f *goldenFeed) search(w http.ResponseWriter, query string) {
	type entry = map[string]any
	data := []entry{}
	for _, id := range goldenSortedKeys(f.packages) {
		p := f.packages[id]
		if p.fail != "" || len(p.versions) == 0 || !strings.Contains(strings.ToLower(p.id), strings.ToLower(query)) {
			continue
		}
		var versions []entry
		latest := ""
		for _, v := range p.versions {
			if !v.unlisted {
				versions = append(versions, entry{"version": v.version, "downloads": 100})
				latest = v.version
			}
		}
		data = append(data, entry{"id": p.id, "version": latest, "description": p.description, "authors": p.authors, "totalDownloads": 100 * len(versions), "versions": versions})
	}
	out, err := json.Marshal(entry{"totalHits": len(data), "data": data})
	if err != nil {
		panic(err)
	}
	w.Write(out)
}

func (f *goldenFeed) nuspec(w http.ResponseWriter, r *http.Request, id, version string) {
	p, ok := f.packages[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	for _, v := range p.versions {
		if v.version == version {
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata>
<id>%s</id><version>%s</version><authors>%s</authors><description>%s</description><releaseNotes>%s</releaseNotes>
</metadata></package>`, p.id, v.version, p.authors, p.description, v.notes)
			return
		}
	}
	http.NotFound(w, r)
}

func goldenSortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

var tookText = regexp.MustCompile(` in (\d+m)?(\d+[ms])\b`)

// untimed is a status without how long the action took, which it says from
// one second on: a test that expects the exact text may run on a slow
// machine.
func untimed(status string) string { return tookText.ReplaceAllString(status, "") }
