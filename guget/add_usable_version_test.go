package main

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ui/text"
)

// addRegistry serves docs as npmRegistryWith does, finds each of them by name
// in a search, and keeps the requests made.
type addRegistry struct {
	mu   sync.Mutex
	asks []string
}

func serveNpmAdds(t *testing.T, docs peerDocs) *addRegistry {
	t.Helper()
	isolateNuGetUser(t)
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	npmRegistryWith(t, docs)
	target, err := url.Parse(os.Getenv("npm_config_registry"))
	if err != nil {
		t.Fatal(err)
	}
	asked, proxy := &addRegistry{}, httputil.NewSingleHostReverseProxy(target)
	server := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/-/v1/search" {
			name, _ := json.Marshal(r.URL.Query().Get("text"))
			io.WriteString(w, `{"total":1,"objects":[{"package":{"name":`+string(name)+`,"version":"1.0.0"}}]}`)
			return
		}
		asked.mu.Lock()
		asked.asks = append(asked.asks, r.Method+" "+r.URL.Path)
		asked.mu.Unlock()
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("npm_config_registry", server.URL)
	return asked
}

// requests are those made since the last call, sorted.
func (r *addRegistry) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := slices.Sorted(slices.Values(r.asks))
	r.asks = nil
	return out
}

// piniaDocs is pinia as its registry has it: 4.1.1 needs typescript >=5.6.0.
var piniaDocs = peerDocs{
	"vue":        {{"3.5.48", ""}},
	"typescript": {{"5.1.3", ""}, {"5.1.6", ""}, {"5.6.0", ""}, {"5.9.3", ""}},
	"pinia":      {{"3.0.2", `"typescript":">=4.5.0","vue":"^3.5.11"`}, {"3.0.3", `"typescript":">=4.5.0","vue":"^3.5.11"`}, {"4.1.1", `"typescript":">=5.6.0","vue":"^3.5.11"`}},
	// Every version of newer needs a typescript the project does not have.
	"newer": {{"1.0.0", `"typescript":">=5.6.0"`}, {"2.0.0", `"typescript":">=5.9.0"`}},
	// host 2.0.0 is past what plugin, which the project has, works with.
	"plugin": {{"1.0.0", `"host":"^1.0.0"`}},
	"host":   {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}},
	// An install of ^4.0.0 takes 4.1.0, so 4.0.0 is no way out of its peer.
	"eased": {{"1.0.0", `"typescript":">=5.6.0"`}, {"1.1.0", ""}},
	"lands": {{"3.0.0", ""}, {"4.0.0", ""}, {"4.1.0", `"typescript":">=5.6.0"`}},
}

func webWith(typescript string) string {
	return packageJSON("web", `"dependencies":{"vue":"^3.5.48"},"devDependencies":{"plugin":"^1.0.0","typescript":"`+typescript+`"}`)
}

// add without --version, and the version / opens on, is the newest version
// whose peers the project's declarations allow. Both say which newer one was
// passed over, and why.
func TestAddTakesTheNewestVersionThatInstalls(t *testing.T) {
	const older = "~5.1.3"
	for _, tc := range []struct {
		name, pkg, typescript string
		args                  []string
		want                  string // empty when nothing is written
		code                  ExitCode
		says, picker          string
	}{
		{"a peer the declared range leaves out", "pinia", older, nil, "^3.0.3", ExitSuccess,
			"pinia stops at 3.0.3, not 4.1.1: it needs typescript >=5.6.0, declared as ~5.1.3 (package.json)",
			"4.1.1: it needs typescript >=5.6.0, declared as ~5.1.3 (package.json)"},
		{"a peer the declared range allows", "pinia", "^5.1.3", nil, "^4.1.1", ExitSuccess, "", ""},
		{"a package here that allows older ones only", "host", older, nil, "^1.5.0", ExitSuccess,
			"host stops at 1.5.0, not 2.0.0: plugin ^1.0.0 allows host ^1.0.0 only (package.json)",
			"2.0.0: plugin ^1.0.0 allows host ^1.0.0 only (package.json)"},
		{"an install past the version", "lands", older, nil, "^3.0.0", ExitSuccess,
			"lands stops at 3.0.0, not 4.1.0: it needs typescript >=5.6.0, declared as ~5.1.3 (package.json)",
			"4.1.0: it needs typescript >=5.6.0, declared as ~5.1.3 (package.json)"},
		{"no version fits", "newer", older, nil, "", ExitRefused,
			"edit refused: no version of newer fits; 2.0.0: it needs typescript >=5.9.0, declared as ~5.1.3 (package.json); --version 2.0.0 adds it anyway",
			"no version fits; 2.0.0: it needs typescript >=5.9.0, declared as ~5.1.3 (package.json)"},
		{"a version named", "pinia", older, []string{"--version", "4.1.1"}, "^4.1.1", ExitSuccess,
			"guget: warning: pinia 4.1.1: it needs typescript >=5.6.0, declared as ~5.1.3 (package.json); restore may fail", ""},
		{"a version named that a package here is past", "host", older, []string{"--version", "2.0.0"}, "^2.0.0", ExitSuccess,
			"guget: warning: host 2.0.0: plugin ^1.0.0 allows host ^1.0.0 only (package.json); restore may fail", ""},
		{"a version named that fits", "pinia", older, []string{"--version", "3.0.2"}, "^3.0.2", ExitSuccess, "", ""},
		{"an install past the version named", "lands", older, []string{"--version", "4.0.0"}, "^4.0.0", ExitSuccess,
			"guget: warning: lands 4.0.0: it needs typescript >=5.6.0, declared as ~5.1.3 (package.json); restore may fail", ""},
		{"an install past a version named to one that fits", "eased", older, []string{"--version", "1.0.0"}, "^1.0.0", ExitSuccess, "", ""},
		{"the stable target", "pinia", older, []string{"--update-target", "stable"}, "^4.1.1", ExitSuccess, "", ""},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			registry := serveNpmAdds(t, piniaDocs)
			root := t.TempDir()
			manifest := filepath.Join(root, "package.json")
			mustWriteFile(t, manifest, webWith(tc.typescript))
			before := readFile(t, manifest)
			code, _, stderr := runHermetic(t, append([]string{"add", tc.pkg, "--project", root}, tc.args...)...)
			asked, after := registry.requests(), readFile(t, manifest)
			t.Logf("add exits %d, %d requests %q, says:\n%s", code, len(asked), asked, stderr)
			if code != tc.code || tc.want == "" && after != before || tc.want != "" && !strings.Contains(strings.ReplaceAll(after, " ", ""), `"`+tc.pkg+`":"`+tc.want+`"`) {
				t.Errorf("exit %d, want %d and %q:\n%s", code, tc.code, tc.want, after)
			}
			if tc.says != "" && strings.Count(stderr, tc.says) != 1 || tc.says == "" && (strings.Contains(stderr, "stops at") || strings.Contains(stderr, "needs ")) {
				t.Errorf("add does not say %q once:\n%s", tc.says, stderr)
			}
			if len(tc.args) > 0 {
				return
			}
			mustWriteFile(t, manifest, webWith(tc.typescript))
			g := versionsToAdd(t, root, "package.json", tc.pkg, "")
			picker := &g.m.ecoPicker
			// The box's text on one line, as the limit wraps in it.
			frame := strings.Join(strings.Fields(strings.ReplaceAll(text.Strip(picker.Render()), "│", " ")), " ")
			t.Logf("/ opens on %s:\n%s", picker.info.Versions[picker.cursor].Version, frame)
			if starts := "^" + picker.info.Versions[picker.cursor].Version; tc.want != "" && starts != tc.want {
				t.Errorf("/ opens on %s, want %s", starts, tc.want)
			}
			if !strings.Contains(frame, tc.picker) || tc.picker == "" && strings.Contains(frame, "needs") {
				t.Errorf("the picker does not say %q:\n%s", tc.picker, frame)
			}
			g.press("enter")
			g.settle()
			if g.m.ecoChoice.active { // the section
				g.press("enter")
				g.settle()
			}
			if tc.want != "" && !strings.Contains(strings.ReplaceAll(readFile(t, manifest), " ", ""), `"`+tc.pkg+`":"`+tc.want+`"`) {
				t.Errorf("/ writes:\n%s", readFile(t, manifest))
			}
		}))
	}
}

// Targets get one version that installs in all of them, and the reason names
// the one that keeps it back.
func TestAddTakesAVersionThatInstallsInEveryTarget(t *testing.T) {
	serveNpmAdds(t, piniaDocs)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "new", "package.json"), packageJSON("new", `"devDependencies":{"typescript":"^5.9.0"}`))
	mustWriteFile(t, filepath.Join(root, "old", "package.json"), packageJSON("old", `"devDependencies":{"typescript":"~5.1.3"}`))
	code, _, stderr := runHermetic(t, "add", "pinia", "--file", "new/package.json", "--file", "old/package.json", "--project", root)
	if want := "pinia stops at 3.0.3, not 4.1.1: it needs typescript >=5.6.0, declared as ~5.1.3 in old"; code != ExitSuccess || !strings.Contains(stderr, want) {
		t.Errorf("exit %d, want %q:\n%s", code, want, stderr)
	}
	for _, dir := range []string{"new", "old"} {
		if got := readFile(t, filepath.Join(root, dir, "package.json")); !strings.Contains(got, `"pinia":"^3.0.3"`) {
			t.Errorf("%s has %s", dir, got)
		}
	}
}

// Peers npm is told to ignore keep no version out.
func TestAddTakesPeersTheProjectAccepts(t *testing.T) {
	serveNpmAdds(t, piniaDocs)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, ".npmrc"), "legacy-peer-deps=true\n")
	mustWriteFile(t, filepath.Join(root, "package.json"), webWith("~5.1.3"))
	code, _, stderr := runHermetic(t, "add", "pinia", "--project", root)
	if got := readFile(t, filepath.Join(root, "package.json")); code != ExitSuccess || !strings.Contains(got, `"pinia":"^4.1.1"`) || strings.Contains(stderr, "stops at") {
		t.Errorf("exit %d, %s\n%s", code, got, stderr)
	}
}

// A version named with an unmet peer is written with a warning only where the
// project's tool refuses the tree: npm, and pnpm told to. The others install
// it. A peer whose registry gave no answer is said to be unchecked.
func TestAddWarnsOfAPeerOnlyWhereTheToolRefusesIt(t *testing.T) {
	const strict = "strictPeerDependencies: true\n"
	for _, tc := range []struct {
		name, manager, file, text string
		warns                     bool
	}{
		{"npm", "npm@11.0.0", "", "", true},
		{"npm that ignores peers", "npm@11.0.0", ".npmrc", "legacy-peer-deps=true\n", false},
		{"npm that ignores peers, no value", "npm@11.0.0", ".npmrc", "legacy-peer-deps\n", false},
		{"npm with force", "npm@11.0.0", ".npmrc", "force=true\n", false},
		{"npm with force, no value", "npm@11.0.0", ".npmrc", "force\n", false},
		{"npm with force and strict-peer-deps", "npm@11.0.0", ".npmrc", "force=1\nstrict-peer-deps=true\n", false},
		{"npm without force", "npm@11.0.0", ".npmrc", "force=false\n", true},
		{"pnpm 10, strict, with npm's force", "pnpm@10.0.0", ".npmrc", "strict-peer-dependencies=true\nforce=true\n", true},
		{"pnpm", "pnpm@11.0.0", "", "", false},
		{"pnpm 11, strict", "pnpm@11.0.0", "pnpm-workspace.yaml", strict, true},
		{"pnpm 10, strict", "pnpm@10.0.0", "pnpm-workspace.yaml", strict, true},
		{"pnpm 10, strict in .npmrc", "pnpm@10.0.0", ".npmrc", "strict-peer-dependencies=true\n", true},
		{"pnpm 11 does not read it there", "pnpm@11.0.0", ".npmrc", "strict-peer-dependencies=true\n", false},
		{"yarn 1", "yarn@1.22.22", "", "", false},
		{"yarn 4", "yarn@4.1.0", "", "", false},
		{"bun", "bun@1.3.0", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveNpmAdds(t, piniaDocs)
			root := t.TempDir()
			manifest := filepath.Join(root, "package.json")
			mustWriteFile(t, manifest, strings.Replace(webWith("~5.1.3"), "{", `{"packageManager":"`+tc.manager+`",`, 1))
			// pnpm 11 and yarn 4 read the registry from files of their own.
			registry := os.Getenv("npm_config_registry")
			files := map[string]string{}
			switch {
			case strings.HasPrefix(tc.manager, "pnpm"):
				files["pnpm-workspace.yaml"] = "registry: " + registry + "\n"
			case strings.HasPrefix(tc.manager, "yarn@4"):
				files[".yarnrc.yml"] = "npmRegistryServer: \"" + registry + "\"\nunsafeHttpWhitelist: [\"127.0.0.1\"]\n"
			}
			if tc.file != "" {
				files[tc.file] += tc.text
			}
			for file, text := range files {
				mustWriteFile(t, filepath.Join(root, file), text)
			}
			code, _, stderr := runHermetic(t, "add", "pinia", "--version", "4.1.1", "--project", root)
			if got := readFile(t, manifest); code != ExitSuccess || !strings.Contains(got, `4.1.1"`) || strings.Contains(stderr, "pinia 4.1.1: it needs typescript >=5.6.0, declared as ~5.1.3 (package.json); restore may fail") != tc.warns {
				t.Errorf("exit %d, warns should be %v:\n%s\n%s", code, tc.warns, got, stderr)
			}
		})
	}
	for _, force := range []string{"false", "true"} {
		t.Run("update, npm_config_force="+force, func(t *testing.T) {
			serveNpmAdds(t, piniaDocs)
			t.Setenv("npm_config_force", force)
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "package.json"), packageJSON("web", `"dependencies":{"pinia":"^3.0.3"},"devDependencies":{"typescript":"~5.1.3"}`))
			code, _, stderr := runHermetic(t, "update", "pinia", "--version", "4.1.1", "--project", root)
			if got := readFile(t, filepath.Join(root, "package.json")); code != ExitSuccess || !strings.Contains(got, `4.1.1"`) || strings.Contains(stderr, "restore may fail") != (force == "false") {
				t.Errorf("exit %d:\n%s\n%s", code, got, stderr)
			}
		})
	}
	docs := maps.Clone(piniaDocs)
	delete(docs, "typescript")
	serveNpmAdds(t, docs)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "package.json"), webWith("~5.1.3"))
	code, _, stderr := runHermetic(t, "add", "pinia", "--version", "4.1.1", "--project", root)
	if code != ExitSuccess || strings.Count(stderr, "could not read typescript to check") != 1 {
		t.Errorf("without typescript's versions: exit %d:\n%s", code, stderr)
	}
}

// / writes a version picked past what the project declares with the same
// warning as add --version.
func TestPickingAVersionWithAnUnmetPeer(t *testing.T) {
	serveNpmAdds(t, piniaDocs)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "package.json"), webWith("~5.1.3"))
	g := versionsToAdd(t, root, "package.json", "pinia", "")
	g.press("up")
	g.press("enter")
	g.settle()
	if g.m.ecoChoice.active { // the section
		g.press("enter")
		g.settle()
	}
	if got := readFile(t, filepath.Join(root, "package.json")); !strings.Contains(got, `"pinia": "^4.1.1"`) && !strings.Contains(got, `"pinia":"^4.1.1"`) {
		t.Errorf("/ wrote %s", got)
	}
	if said := g.m.ctx.StatusLine + g.m.lastWriteNotice; !strings.Contains(said, "pinia 4.1.1: it needs typescript >=5.6.0, declared as ~5.1.3 (package.json)") {
		t.Errorf("/ says %q", said)
	}
}

// A NuGet version that needs a package no source has, or a version of one that
// none has, is passed over by add as by update. --version writes it.
func TestAddLeavesAVersionWhoseDependencyIsMissing(t *testing.T) {
	for _, tc := range []struct {
		name, pkg string
		args      []string
		want      string
		says      string
	}{
		{"no source has it", "Ghosted", nil, "1.0.0", "Ghosted stops at 1.0.0, not 2.0.0: " + lacksGhost},
		{"no source has the version", "Future", nil, "1.0.0", "Future stops at 1.0.0, not 2.0.0: " + lacksFuture},
		{"missing deeper in the chain", "Deep", nil, "1.0.0", "Deep stops at 1.0.0, not 2.0.0: " + lacksGhost},
		{"nothing is missing", "CmpA", nil, "2.0.0", ""},
		{"no version fits", "Kept", nil, "", "edit refused: no version of Kept fits; 2.0.0: " + lacksGhost + "; --version 2.0.0 adds it anyway"},
		{"a version named", "Ghosted", []string{"--version", "2.0.0"}, "2.0.0", ""},
		{"the stable target", "Ghosted", []string{"--update-target", "stable"}, "2.0.0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := bulkCase{file: "one/one.csproj", feeds: oneFeed(lackingFeed...), files: map[string]string{"one/one.csproj": netProject("G", "1.0.0")}}
			work.serve(t)
			root := work.write(t)
			project := filepath.Join(root, "one", "one.csproj")
			code, _, stderr := runHermetic(t, append([]string{"add", tc.pkg, "--file", project, "--project", root}, tc.args...)...)
			t.Logf("add exits %d, says:\n%s", code, stderr)
			want, wantCode := "G 1.0.0", ExitRefused
			if tc.want != "" {
				want, wantCode = want+", "+tc.pkg+" "+tc.want, ExitSuccess
			}
			got := strings.Split(versionsIn(t, project), ", ")
			slices.Sort(got)
			wanted := strings.Split(want, ", ")
			slices.Sort(wanted)
			if code != wantCode || !slices.Equal(got, wanted) {
				t.Errorf("exit %d, %q, want %d, %q", code, got, wantCode, wanted)
			}
			if tc.says != "" && strings.Count(stderr, tc.says) != 1 || tc.says == "" && strings.Contains(stderr, "stops at") {
				t.Errorf("add does not say %q once:\n%s", tc.says, stderr)
			}
			if tc.want == "" || len(tc.args) > 0 {
				return
			}
			root = work.write(t)
			g := newGoldenApp(t, root, 200, 40)
			info, _, err := packageForAdd(t.Context(), newAddRequest(tc.pkg, "", g.m.eco.projects[:1]), g.m.eco.projects)
			if err != nil || info.AddVersion != tc.want {
				t.Errorf("/ opens on %q: %v", info.AddVersion, err)
			}
		})
	}
}

// A dependency that cannot be read keeps nothing out: add writes the newest
// version, says so, and exits 7. Each package is read once.
func TestAddSaysWhichDependencyItCouldNotRead(t *testing.T) {
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, []goldenFeedPackage{nugetPackage("G", "1.0.0"), nugetPackage("Deep", "1.0.0", "2.0.0 Mid=[1.0.0,)"),
		nugetPackage("Mid", "1.0.0 Ghost=[1.0.0,)"), {id: "Ghost", fail: "broken"}}, false)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	project := filepath.Join(root, "one.csproj")
	mustWriteFile(t, project, netProject("G", "1.0.0"))
	code, _, stderr := runHermetic(t, "add", "Deep", "--project", root)
	if got := versionsIn(t, project); code != ExitPartial || !strings.Contains(got, "Deep 2.0.0") || strings.Count(stderr, "could not read Ghost to check") != 1 {
		t.Errorf("exit %d, %s:\n%s", code, got, stderr)
	}
	for _, id := range []string{"Deep", "Mid"} {
		if n := feed.registrationReadsOf(id); n != 1 {
			t.Errorf("add reads %s %d times", id, n)
		}
	}
}
