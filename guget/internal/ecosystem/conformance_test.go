package ecosystem_test

// This file checks every adapter against the rules the Adapter contract
// states for all of them, on a small workspace written for each one. The
// most important rule is privacy: a package served by a private registry
// must never be named to OSV or linked to a public index page.
//
// Every registry, index, proxy, CDN, and OSV itself is an httptest server.
// Requests for the public hosts are routed to the public fakes; a request
// for any other non-loopback host fails the test, so nothing reaches the
// network. The user's own configuration is never read: adapters get a fake
// home and environment, and the process environment is cleared too.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nulifyer/guget/internal/edit"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/libman"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
)

// fixture is one adapter with a workspace and the fakes it talks to.
type fixture struct {
	adapter ecosystem.Adapter
	root    string
	osv     *osvRecorder
	// private are packages served only by a private registry: OSV must not
	// hear of them and PackageURL must be empty for them.
	private []string
	// public are packages from the public registry that must reach OSV, so
	// that the privacy check is not vacuous.
	public []string
	// privateAsked are path fragments the private registry must have been
	// asked for, proving the private packages were really served by it.
	// Empty when the adapter rightly asks no registry (GOPRIVATE).
	privateAsked []string
	privateReg   *fakeServer
	// publicReg, when set, is the ecosystem's public registry served by a
	// fake that would answer for any name. It must never hear a private
	// package's name, and must have heard each of publicAsked, so the check
	// is not vacuous. NuGet uses it: its sources are configured by URL and
	// its advisories come from the sources, not OSV.
	publicReg   *fakeServer
	publicAsked []string
	// router carries every request the adapter makes, so the PackageManager
	// privacy rule can see which hosts heard which names.
	router *router
	// bump is a version UpdateVersion moves every editable dependency to.
	bump string
	// skip maps a rule to a known adapter finding; that rule is skipped
	// for this fixture with the reason.
	skip map[string]string
}

type adapterCase struct {
	name  string
	setup func(t *testing.T) *fixture
}

var cases = []adapterCase{
	{"npm", npmFixture},
	{"libman", libmanFixture},
	{"gomod/goprivate", goPrivateFixture},
	{"gomod/private-proxy", goPrivateProxyFixture},
	{"cargo", cargoFixture},
	{"pypi", pypiFixture},
	{"maven", mavenFixture},
	{"nuget", nugetFixture},
}

func TestAdapterConformance(t *testing.T) {
	seen := map[ecosystem.ID]bool{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			isolate(t)
			f := c.setup(t)
			seen[f.adapter.ID()] = true
			conform(t, f)
		})
	}
	for _, id := range []ecosystem.ID{ecosystem.NPM, ecosystem.LibMan, ecosystem.Go, ecosystem.Cargo, ecosystem.PyPI, ecosystem.Maven, ecosystem.NuGet} {
		if !seen[id] {
			t.Errorf("no conformance fixture for %s", id)
		}
	}
}

func conform(t *testing.T, f *fixture) {
	a := f.adapter
	files := walk(t, a, f.root)
	if len(files) == 0 {
		t.Fatal("the walk handed the adapter no files")
	}
	skipKnown := func(t *testing.T, rule string) {
		if reason, ok := f.skip[rule]; ok {
			t.Skip(reason)
		}
	}

	t.Run("Info", func(t *testing.T) {
		skipKnown(t, "Info")
		info := a.Info()
		if info.DisplayName == "" {
			t.Error("Info().DisplayName is empty")
		}
		if len(info.Manifests) == 0 {
			t.Fatal("Info().Manifests is empty")
		}
		for _, file := range files {
			base := filepath.Base(file)
			matched := false
			for _, glob := range info.Manifests {
				if ok, err := path.Match(glob, base); err != nil {
					t.Errorf("Info().Manifests glob %q: %v", glob, err)
				} else if ok {
					matched = true
				}
			}
			if !matched {
				t.Errorf("Wants(%q) is true but no Info().Manifests glob matches it: %q", base, info.Manifests)
			}
		}
	})

	projects, warnings := a.Load(f.root, files)
	if len(warnings) > 0 {
		t.Errorf("Load warnings: %q", warnings)
	}
	if len(projects) == 0 {
		t.Fatal("Load found no projects")
	}

	t.Run("Load", func(t *testing.T) {
		skipKnown(t, "Load")
		for _, p := range projects {
			if p.Ecosystem != a.ID() {
				t.Errorf("%s: Ecosystem = %q, want %q", p.Manifest, p.Ecosystem, a.ID())
			}
			if !filepath.IsAbs(p.Manifest) {
				t.Errorf("Manifest %q is not absolute", p.Manifest)
			}
			if !slices.Contains(p.Inputs, p.Manifest) {
				t.Errorf("%s: Inputs lack the manifest: %q", p.Manifest, p.Inputs)
			}
			for _, d := range p.Dependencies {
				where := fmt.Sprintf("%s: %s %s", p.Manifest, d.Kind, d.Name)
				if d.VersionOwner == "" {
					t.Errorf("%s: VersionOwner is empty", where)
				}
				if d.Via != "" && d.VersionRef == "" {
					t.Errorf("%s: Via %q without a VersionRef", where, d.Via)
				}
				if !validRoles[d.Role] {
					t.Errorf("%s: Role %q is not a declared Role", where, d.Role)
				}
			}
		}
	})

	// Assess streams: one emit per dependency, never two at once.
	results := make([][]ecosystem.Assessment, len(projects))
	calls := make([][]int, len(projects))
	for i, p := range projects {
		results[i] = make([]ecosystem.Assessment, len(p.Dependencies))
		calls[i] = make([]int, len(p.Dependencies))
	}
	var emitMu sync.Mutex
	var inEmit atomic.Int32
	var concurrent bool
	var outOfRange, late []string
	a.Assess(context.Background(), projects, func(i, j int, r ecosystem.Assessment) {
		if inEmit.Add(1) > 1 {
			emitMu.Lock()
			concurrent = true
			emitMu.Unlock()
		}
		defer inEmit.Add(-1)
		emitMu.Lock()
		defer emitMu.Unlock()
		if i < 0 || i >= len(results) || j < 0 || j >= len(results[i]) {
			outOfRange = append(outOfRange, fmt.Sprintf("(%d, %d)", i, j))
			return
		}
		if r.AdvisoriesPending && calls[i][j] > 0 {
			late = append(late, fmt.Sprintf("(%d, %d)", i, j))
		}
		if !r.AdvisoriesPending {
			calls[i][j]++ // a provisional answer comes before the one that counts
		}
		results[i][j] = r
	})

	t.Run("Assess", func(t *testing.T) {
		skipKnown(t, "Assess")
		if concurrent {
			t.Error("Assess called emit from two goroutines at once")
		}
		if len(outOfRange) > 0 {
			t.Errorf("Assess emitted for dependencies that do not exist: %s", strings.Join(outOfRange, ", "))
		}
		if len(late) > 0 {
			t.Errorf("Assess emitted a provisional answer after the complete one: %s", strings.Join(late, ", "))
		}
		for i, p := range projects {
			for j, d := range p.Dependencies {
				if calls[i][j] != 1 {
					t.Errorf("%s: %s %s: emitted %d complete answers, want one", p.Manifest, d.Kind, d.Name, calls[i][j])
				}
				if i < len(results) && j < len(results[i]) && results[i][j].AdvisoriesPending {
					t.Errorf("%s: %s %s: the last answer is provisional", p.Manifest, d.Kind, d.Name)
				}
			}
		}
	})

	t.Run("Versions", func(t *testing.T) {
		skipKnown(t, "Versions")
		listed := 0
		for i, p := range projects {
			if i >= len(results) {
				break
			}
			for j, d := range p.Dependencies {
				if j >= len(results[i]) {
					break
				}
				r := results[i][j]
				if len(r.Versions) > 0 {
					listed++
				}
				checkVersions(t, a.Versioning(), fmt.Sprintf("%s: %s %s", p.Manifest, d.Kind, d.Name), r)
			}
		}
		if listed == 0 {
			t.Error("fixture problem: no assessment lists any versions")
		}
	})

	t.Run("Privacy", func(t *testing.T) {
		asked := f.osv.names()
		t.Run("public", func(t *testing.T) {
			skipKnown(t, "Privacy/public")
			for _, name := range f.public {
				if !slices.Contains(asked, name) {
					t.Errorf("public package %s never reached OSV (OSV heard %q); the privacy check would be vacuous", name, asked)
				}
			}
			for _, name := range asked {
				if _, known := f.skip["Privacy/"+name]; !known && !slices.Contains(f.public, name) {
					t.Errorf("OSV was asked about %s, which is not a known public package", name)
				}
			}
			for _, frag := range f.privateAsked {
				if !f.privateReg.asked(frag) {
					t.Errorf("the private registry was never asked for %s (it saw %q)", frag, f.privateReg.paths())
				}
			}
			for _, frag := range f.publicAsked {
				if !f.publicReg.asked(frag) {
					t.Errorf("the public registry was never asked for %s (it saw %q)", frag, f.publicReg.paths())
				}
			}
		})
		for _, name := range f.private {
			t.Run(name, func(t *testing.T) {
				skipKnown(t, "Privacy/"+name)
				if slices.Contains(asked, name) {
					t.Errorf("private package %s was sent to OSV (OSV heard %q)", name, asked)
				}
				if f.publicReg != nil && f.publicReg.heard(name) {
					t.Errorf("private package %s reached the public registry (it saw %q)", name, f.publicReg.paths())
				}
				found := false
				for _, p := range projects {
					for _, d := range p.Dependencies {
						if d.Name != name {
							continue
						}
						found = true
						if u := a.PackageURL(d); u != "" {
							t.Errorf("PackageURL(private %s from %q) = %q, want empty", d.Name, d.Source, u)
						}
					}
				}
				if !found {
					t.Errorf("fixture problem: Load reported no dependency named %s", name)
				}
			})
		}
	})

	t.Run("PackageManager", func(t *testing.T) {
		pm, ok := a.(ecosystem.PackageManager)
		if !ok {
			t.Fatalf("%T does not implement ecosystem.PackageManager", a)
		}
		ctx := context.Background()
		// A private package's name stays private through every method that
		// asks a registry about a declared package. A refusal is fine; a
		// request to a public host naming the package is not.
		for _, name := range f.private {
			t.Run("Privacy/"+name, func(t *testing.T) {
				skipKnown(t, "PackageManager/Privacy/"+name)
				for _, p := range projects {
					for _, d := range p.Dependencies {
						if d.Name != name {
							continue
						}
						_, _ = pm.Package(ctx, p, name)
						version := d.Resolved
						if version == "" {
							version = f.bump
						}
						_, _ = pm.Dependencies(ctx, p, name, version)
						if notes, ok := a.(ecosystem.NotesSource); ok {
							_, _ = notes.VersionNotes(ctx, p, name, version)
						}
					}
				}
				if hits := f.router.heardBy(name); len(hits) > 0 {
					t.Errorf("private package %s reached a public host: %q", name, hits)
				}
				if f.publicReg != nil && f.publicReg.heard(name) {
					t.Errorf("private package %s reached the public registry (it saw %q)", name, f.publicReg.paths())
				}
				if slices.Contains(f.osv.names(), name) {
					t.Errorf("private package %s reached OSV", name)
				}
			})
		}
		t.Run("Registries", func(t *testing.T) {
			skipKnown(t, "PackageManager/Registries")
			for _, p := range projects {
				regs := pm.Registries(p)
				if len(regs) == 0 {
					t.Errorf("%s: Registries is empty", p.Manifest)
				}
				for _, r := range regs {
					if u, err := url.Parse(r.URL); err == nil && u.User != nil {
						t.Errorf("%s: Registries returns credentials in %q", p.Manifest, r.URL)
					}
				}
			}
		})
		t.Run("AddPlaces", func(t *testing.T) {
			skipKnown(t, "PackageManager/AddPlaces")
			for _, p := range projects {
				for _, place := range pm.AddPlaces(p) {
					if place.Kind == "" {
						t.Errorf("%s: AddPlaces contains an empty kind", p.Manifest)
					}
					if !filepath.IsAbs(place.File) {
						t.Errorf("%s: AddPlaces file %q is not absolute", p.Manifest, place.File)
					}
				}
			}
		})
		if sc, ok := a.(ecosystem.SourceChooser); ok {
			t.Run("AddSources", func(t *testing.T) {
				for _, p := range projects {
					if places := pm.AddPlaces(p); len(places) > 0 && len(sc.AddSources(p)) == 0 {
						t.Errorf("%s: a project that can add dependencies lists no AddSources", p.Manifest)
					}
				}
			})
		}
	})

	// Transitive packages are assessed as RoleTransitive dependencies whose
	// Source the adapter's Graph fills the way Load fills a declaration's.
	// The fixture's own packages, as transitive nodes with Load's sources,
	// are assessed under the same privacy rule: a private one reaches no
	// public host or OSV, and a public one is still looked up.
	t.Run("Transitive", func(t *testing.T) {
		skipKnown(t, "Transitive")
		var tps []ecosystem.Project
		for _, p := range projects {
			var g ecosystem.Graph
			for _, d := range p.Dependencies {
				version := d.Resolved
				if version == "" {
					version = a.Versioning().Floor(d.EffectiveSpec)
				}
				if version == "" {
					version = f.bump
				}
				g.Nodes = append(g.Nodes, ecosystem.GraphNode{Name: d.Name, Version: version, Source: d.Source})
			}
			tp, _ := ecosystem.TransitiveProject(p, g)
			for _, d := range tp.Dependencies {
				if d.Role != ecosystem.RoleTransitive || d.Edit.Supported || d.Edit.Reason == "" || d.VersionOwner == "" {
					t.Errorf("%s: transitive %s = %+v", p.Manifest, d.Name, d)
				}
			}
			tps = append(tps, tp)
		}
		answered := map[string]bool{}
		var mu sync.Mutex
		a.Assess(context.Background(), tps, func(i, j int, r ecosystem.Assessment) {
			if r.AdvisoriesPending {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if r.Err == "" {
				answered[tps[i].Dependencies[j].Name] = true
			}
		})
		for _, name := range f.private {
			if hits := f.router.heardBy(name); len(hits) > 0 {
				t.Errorf("transitive private package %s reached a public host: %q", name, hits)
			}
			if f.publicReg != nil && f.publicReg.heard(name) {
				t.Errorf("transitive private package %s reached the public registry (it saw %q)", name, f.publicReg.paths())
			}
			if slices.Contains(f.osv.names(), name) {
				t.Errorf("transitive private package %s reached OSV", name)
			}
		}
		for _, name := range f.public {
			if !answered[name] {
				t.Errorf("transitive public package %s got no answer; the privacy check would be vacuous", name)
			}
		}
	})

	t.Run("UpdateVersion", func(t *testing.T) {
		skipKnown(t, "UpdateVersion")
		edited := 0
		for _, p := range projects {
			for j, d := range p.Dependencies {
				if !d.Edit.Supported {
					continue
				}
				edited++
				update, err := a.UpdateVersion(context.Background(), nil, p, j, f.bump)
				if err != nil {
					t.Errorf("UpdateVersion(%s %s, %s): %v", p.Manifest, d.Name, f.bump, err)
					continue
				}
				// A front end says before planning whether the update
				// moves the lockfile alone; its answer is the plan's.
				if mover, ok := a.(ecosystem.LockfileMover); ok {
					if got, want := mover.MovesLockfileOnly(p, j, f.bump), len(update.Commands) > 0; got != want {
						t.Errorf("MovesLockfileOnly(%s %s, %s) = %v, but UpdateVersion plans commands: %v", p.Manifest, d.Name, f.bump, got, want)
					}
				}
				// A move inside the spec is the package manager's command
				// in the lockfile's directory, and edits nothing.
				if len(update.Commands) > 0 {
					if p.Lockfile == "" || len(update.Changes) > 0 {
						t.Errorf("UpdateVersion(%s %s, %s) = %d edits and %v, want commands alone, for a project with a lockfile", p.Manifest, d.Name, f.bump, len(update.Changes), update.Commands)
					}
					if match, ok := a.Versioning().Matches(d.EffectiveSpec, f.bump); !ok || !match {
						t.Errorf("UpdateVersion(%s %s, %s) moves the lockfile outside the spec %q", p.Manifest, d.Name, f.bump, d.EffectiveSpec)
					}
					for _, c := range update.Commands {
						if len(c.Argv) == 0 || c.Dir != filepath.Dir(p.Lockfile) {
							t.Errorf("UpdateVersion(%s %s): command %v runs in %s, want the lockfile's directory", p.Manifest, d.Name, c.Argv, c.Dir)
						}
					}
					continue
				}
				// Guards (edit.Guard) check files the plan read; only the
				// edits write.
				edits := slices.DeleteFunc(slices.Clone(update.Changes), func(c edit.Change) bool { return c.ReadOnly })
				if len(edits) != 1 {
					t.Errorf("UpdateVersion(%s %s, %s) = %d edits, want one", p.Manifest, d.Name, f.bump, len(edits))
					continue
				}
				change := edits[0]
				if filepath.Clean(change.Path) != filepath.Clean(d.VersionOwner) {
					t.Errorf("UpdateVersion(%s %s) changes %s, want its VersionOwner %s", p.Manifest, d.Name, change.Path, d.VersionOwner)
				}
				if string(change.Before) == string(change.After) {
					t.Errorf("UpdateVersion(%s %s, %s) changes nothing", p.Manifest, d.Name, f.bump)
				}
			}
		}
		if edited == 0 {
			t.Error("fixture problem: no dependency supports editing")
		}
	})

	t.Run("Restore", func(t *testing.T) {
		skipKnown(t, "Restore")
		r, ok := a.(ecosystem.Restorer)
		if !ok {
			t.Fatal("the adapter does not implement Restorer")
		}
		req := ecosystem.RestoreRequest{Projects: projects}
		for i := range projects {
			req.Requested = append(req.Requested, i)
		}
		steps := r.Restore(req)
		covered := make(map[string]int)
		for _, step := range steps {
			if len(step.Commands) == 0 {
				t.Errorf("step %q has no commands", step.Label)
			}
			if step.Label == "" || len(step.Manifests) == 0 {
				t.Errorf("step %+v has no label or no manifests", step)
			}
			for _, m := range step.Manifests {
				covered[m]++
			}
			for _, c := range step.Commands {
				if len(c.Argv) == 0 || c.Argv[0] == "" {
					t.Errorf("%s: command with empty Argv: %+v", step.Label, c)
				}
				// An empty Dir runs in guget's working directory (dotnet
				// restore takes the project path).
				if c.Dir != "" && !filepath.IsAbs(c.Dir) {
					t.Errorf("%s: command Dir %q is not absolute", step.Label, c.Dir)
				}
			}
		}
		for _, p := range projects {
			if p.Lockfile != "" && covered[p.Manifest] == 0 {
				t.Errorf("%s has lockfile %s but no restore step", p.Manifest, p.Lockfile)
			}
			if covered[p.Manifest] > 1 {
				t.Errorf("%s is in %d steps, want one", p.Manifest, covered[p.Manifest])
			}
		}
		if len(steps) == 0 {
			t.Error("fixture problem: no project has anything to restore")
		}
		if again := r.Restore(ecosystem.RestoreRequest{Projects: projects}); len(again) != 0 {
			t.Errorf("Restore with nothing requested planned %+v", again)
		}
	})
}

// checkVersions applies the rules for Assessment.Versions to one result:
// newest first under the adapter's own Versioning, each version's
// Prerelease flag as the Versioning reads it, and Recommended and Resolved
// listed, though either may be unlisted.
func checkVersions(t *testing.T, v ecosystem.Versioning, where string, r ecosystem.Assessment) {
	t.Helper()
	list := r.Versions
	for x := range list {
		if list[x].Prerelease != v.Prerelease(list[x].Version) {
			t.Errorf("%s: %s has Prerelease %v, but the Versioning says %v", where, list[x].Version, list[x].Prerelease, !list[x].Prerelease)
		}
		for y := x + 1; y < len(list); y++ {
			if c, ok := v.Compare(list[x].Version, list[y].Version); ok && c < 0 {
				t.Errorf("%s: Versions are not newest first: %s comes before %s", where, list[x].Version, list[y].Version)
			}
		}
	}
	for _, named := range []struct{ field, version string }{{"Recommended", r.Recommended}, {"Resolved", r.Resolved}} {
		if named.version == "" {
			continue
		}
		if !slices.ContainsFunc(list, func(pv ecosystem.PublishedVersion) bool { return pv.Version == named.version }) {
			t.Errorf("%s: %s %s is not in Versions", where, named.field, named.version)
		}
	}
}

var validRoles = map[ecosystem.Role]bool{
	ecosystem.RoleRuntime: true, ecosystem.RoleDev: true, ecosystem.RolePeer: true, ecosystem.RoleOptional: true,
	ecosystem.RoleBuild: true, ecosystem.RoleIndirect: true, ecosystem.RolePlatform: true, ecosystem.RoleManaged: true,
	ecosystem.RoleParent: true, ecosystem.RoleVendored: true, ecosystem.RoleCompile: true,
	ecosystem.RoleDownload: true, ecosystem.RoleImplicit: true,
}

// --- fixtures ---

func npmHandler(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "/-/npm/v1/security/") {
		// No bulk advisory endpoint, so the adapter must decide what may
		// go to OSV instead.
		http.NotFound(w, r)
		return
	}
	io.WriteString(w, `{"dist-tags":{"latest":"9.9.9"},"versions":{"1.0.0":{},"1.3.0":{},"3.0.1":{},"3.4.1":{},"9.9.9":{}}}`)
}

func npmFixture(t *testing.T) *fixture {
	o := newOSV(t)
	public := newFakeServer(t, http.HandlerFunc(npmHandler))
	private := newFakeServer(t, http.HandlerFunc(npmHandler))
	rt := newRouter(t, map[string]*fakeServer{"registry.npmjs.org": public, "registry.yarnpkg.com": public})
	root := writeTree(t, map[string]string{
		// A scope served by a private registry, beside public packages.
		"package.json":      `{"name":"app","version":"1.0.0","dependencies":{"left-pad":"^1.3.0","@acme/secret":"^1.0.0"},"devDependencies":{"is-odd":"~3.0.0"}}`,
		".npmrc":            "@acme:registry=" + private.URL() + "/\n",
		"package-lock.json": `{"name":"app","lockfileVersion":3,"packages":{"":{"name":"app"},"node_modules/left-pad":{"version":"1.3.0"},"node_modules/@acme/secret":{"version":"1.0.0"},"node_modules/is-odd":{"version":"3.0.1"}}}`,
		// A project whose default registry is a private one (Artifactory,
		// Verdaccio): even an unscoped name may be private.
		"internal/package.json":      `{"name":"internal","version":"1.0.0","dependencies":{"internal-tool":"^1.0.0"}}`,
		"internal/.npmrc":            "registry=" + private.URL() + "/\n",
		"internal/package-lock.json": `{"name":"internal","lockfileVersion":3,"packages":{"":{"name":"internal"},"node_modules/internal-tool":{"version":"1.0.0"}}}`,
	})
	a := npm.New(npm.Options{HTTP: rt, Home: t.TempDir(), Env: envOf(nil), OSV: o.client(rt)})
	return &fixture{
		adapter: a, root: root, osv: o, router: rt,
		private: []string{"@acme/secret", "internal-tool"}, public: []string{"left-pad", "is-odd"},
		privateReg: private, privateAsked: []string{"secret", "internal-tool"},
		bump: "9.9.9",
	}
}

func libmanFixture(t *testing.T) *fixture {
	o := newOSV(t)
	publicNPM := newFakeServer(t, http.HandlerFunc(npmHandler))
	private := newFakeServer(t, http.HandlerFunc(npmHandler))
	cdnjs := newFakeServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"version":"3.7.1","versions":["3.4.1","3.7.1"]}`)
	}))
	rt := newRouter(t, map[string]*fakeServer{"registry.npmjs.org": publicNPM, "api.cdnjs.com": cdnjs})
	root := writeTree(t, map[string]string{
		"App.csproj": `<Project Sdk="Microsoft.NET.Sdk.Web"/>`,
		"libman.json": `{"defaultProvider":"cdnjs","libraries":[
  {"library":"jquery@3.4.1","destination":"wwwroot/lib/jquery"},
  {"provider":"filesystem","library":"acme-widgets@2.0.0","destination":"wwwroot/vendor/widgets"}
]}`,
		// A library copied in by hand whose name the company's private
		// npm registry (the project's default registry) also serves.
		"wwwroot/lib/acme-internal/acme-internal.js": "/*! acme-internal v1.0.0 */\n",
		".npmrc": "registry=" + private.URL() + "/\n",
	})
	reg := npm.New(npm.Options{HTTP: rt, Home: t.TempDir(), Env: envOf(nil), OSV: o.client(rt)}).Registry()
	a := libman.New(libman.Options{NPM: reg, HTTP: rt, CdnjsAPI: cdnjs.URL() + "/"})
	return &fixture{
		adapter: a, root: root, osv: o, router: rt,
		private: []string{"acme-internal", "acme-widgets"}, public: []string{"jquery"},
		privateReg: private, privateAsked: []string{"acme-internal"},
		bump: "3.7.1",
	}
}

// goProxyHandler serves every module path at v1.0.0, v1.2.0 and v1.9.9,
// except major-version suffixes, so successor probes find nothing.
func goProxyHandler(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/")
	mod, rest, ok := strings.Cut(p, "/@")
	if !ok || majorSuffix(mod) {
		http.NotFound(w, r)
		return
	}
	switch {
	case rest == "v/list":
		io.WriteString(w, "v1.0.0\nv1.2.0\nv1.9.9\n")
	case rest == "latest":
		io.WriteString(w, `{"Version":"v1.9.9","Time":"2024-01-01T00:00:00Z"}`)
	case strings.HasPrefix(rest, "v/") && strings.HasSuffix(rest, ".mod"):
		io.WriteString(w, "module "+mod+"\n\ngo 1.21\n")
	case strings.HasPrefix(rest, "v/") && strings.HasSuffix(rest, ".info"):
		v := strings.TrimSuffix(strings.TrimPrefix(rest, "v/"), ".info")
		io.WriteString(w, `{"Version":"`+v+`","Time":"2024-01-01T00:00:00Z"}`)
	default:
		http.NotFound(w, r)
	}
}

func majorSuffix(mod string) bool {
	last := mod[strings.LastIndex(mod, "/")+1:]
	return len(last) > 1 && last[0] == 'v' && strings.Trim(last[1:], "0123456789") == ""
}

const goMod = `module example.com/app

go 1.21

require (
	corp.example.com/secret v1.2.0
	github.com/pub/lib v1.0.0
)
`

const goSum = `corp.example.com/secret v1.2.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
corp.example.com/secret v1.2.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
github.com/pub/lib v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
github.com/pub/lib v1.0.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
`

// goPrivateFixture names a private module in GOPRIVATE beside a public
// module fetched through the public proxy.
func goPrivateFixture(t *testing.T) *fixture {
	o := newOSV(t)
	public := newFakeServer(t, http.HandlerFunc(goProxyHandler))
	private := newFakeServer(t, http.HandlerFunc(goProxyHandler))
	rt := newRouter(t, map[string]*fakeServer{"proxy.golang.org": public, "corp.example.com": private})
	root := writeTree(t, map[string]string{"go.mod": goMod, "go.sum": goSum})
	env := map[string]string{"GOPRIVATE": "corp.example.com", "HOME": t.TempDir(), "GOENV": "off"}
	a := gomod.New(gomod.Options{HTTP: rt, Env: envOf(env), OSV: o.client(rt)})
	return &fixture{
		adapter: a, root: root, osv: o, router: rt,
		private: []string{"corp.example.com/secret"}, public: []string{"github.com/pub/lib"},
		privateReg: private, bump: "v1.9.9",
	}
}

// goPrivateProxyFixture sends every module through a company GOPROXY,
// which also serves internal modules: nothing it serves is known public.
func goPrivateProxyFixture(t *testing.T) *fixture {
	o := newOSV(t)
	public := newFakeServer(t, http.HandlerFunc(goProxyHandler))
	private := newFakeServer(t, http.HandlerFunc(goProxyHandler))
	rt := newRouter(t, map[string]*fakeServer{"proxy.golang.org": public})
	root := writeTree(t, map[string]string{"go.mod": goMod, "go.sum": goSum})
	env := map[string]string{"GOPROXY": private.URL(), "HOME": t.TempDir(), "GOENV": "off"}
	a := gomod.New(gomod.Options{HTTP: rt, Env: envOf(env), OSV: o.client(rt)})
	return &fixture{
		adapter: a, root: root, osv: o, router: rt,
		private:    []string{"corp.example.com/secret", "github.com/pub/lib"},
		privateReg: private, privateAsked: []string{"corp.example.com/secret/@", "github.com/pub/lib/@"},
		bump: "v1.9.9",
	}
}

// cargoIndexHandler serves every crate at several versions in a sparse
// index, keyed by the last path segment.
func cargoIndexHandler(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if name == "config.json" {
		io.WriteString(w, `{"dl":"https://example.invalid/api/v1/crates"}`)
		return
	}
	for _, v := range []string{"1.0.0", "1.0.190", "2.0.0", "9.9.9"} {
		line, _ := json.Marshal(map[string]any{"name": name, "vers": v, "deps": []any{}, "cksum": "00", "yanked": false})
		w.Write(append(line, '\n'))
	}
}

func cargoFixture(t *testing.T) *fixture {
	o := newOSV(t)
	public := newFakeServer(t, http.HandlerFunc(cargoIndexHandler))
	private := newFakeServer(t, http.HandlerFunc(cargoIndexHandler))
	rt := newRouter(t, map[string]*fakeServer{"index.crates.io": public})
	priv := private.URL()
	root := writeTree(t, map[string]string{
		// An alternate registry beside crates.io.
		"app/Cargo.toml": `[package]
name = "app"
version = "0.1.0"
edition = "2021"

[dependencies]
serde = "1.0"
corp-lib = { version = "1", registry = "corp" }
`,
		"app/.cargo/config.toml": "[registries.corp]\nindex = \"sparse+" + priv + "/alt/\"\n",
		"app/Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["corp-lib", "serde"]

[[package]]
name = "corp-lib"
version = "1.0.0"
source = "sparse+` + priv + `/alt/"

[[package]]
name = "serde"
version = "1.0.190"
source = "registry+https://github.com/rust-lang/crates.io-index"
`,
		// crates.io replaced by a company mirror: its crates are private.
		"mirrored/Cargo.toml": `[package]
name = "mirrored"
version = "0.1.0"
edition = "2021"

[dependencies]
internal-fork = "2"
`,
		"mirrored/.cargo/config.toml": "[source.crates-io]\nreplace-with = \"corp-mirror\"\n\n[source.corp-mirror]\nregistry = \"sparse+" + priv + "/mirror/\"\n",
		"mirrored/Cargo.lock": `version = 3

[[package]]
name = "internal-fork"
version = "2.0.0"
source = "registry+https://github.com/rust-lang/crates.io-index"

[[package]]
name = "mirrored"
version = "0.1.0"
dependencies = ["internal-fork"]
`,
	})
	a := cargo.New(cargo.Options{HTTP: rt, Index: public.URL() + "/", OSV: o.client(rt), Home: t.TempDir(), Env: envOf(nil)})
	return &fixture{
		adapter: a, root: root, osv: o, router: rt,
		private: []string{"corp-lib", "internal-fork"}, public: []string{"serde"},
		privateReg: private, privateAsked: []string{"/alt/", "/mirror/"},
		bump: "9.9.9",
	}
}

const simpleJSON = "application/vnd.pypi.simple.v1+json"

func pypiHandler(w http.ResponseWriter, r *http.Request) {
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/simple/"), "/")
	w.Header().Set("Content-Type", simpleJSON)
	json.NewEncoder(w).Encode(map[string]any{
		"meta": map[string]any{"api-version": "1.1"}, "name": name,
		"versions": []string{"1.0.0", "1.4.0", "2.32.1", "9.9.9"}, "files": []any{},
	})
}

func pypiFixture(t *testing.T) *fixture {
	o := newOSV(t)
	public := newFakeServer(t, http.HandlerFunc(pypiHandler))
	private := newFakeServer(t, http.HandlerFunc(pypiHandler))
	rt := newRouter(t, map[string]*fakeServer{"pypi.org": public})
	priv := private.URL() + "/simple"
	root := writeTree(t, map[string]string{
		// A uv project that also installs from a private index; its
		// lockfile says which index served each package.
		"uvproj/pyproject.toml": `[project]
name = "uvproj"
version = "0.1.0"
dependencies = ["requests>=2", "corp-utils>=1"]

[[tool.uv.index]]
name = "corp"
url = "` + priv + `"
`,
		"uvproj/uv.lock": `version = 1

[[package]]
name = "corp-utils"
version = "1.4.0"
source = { registry = "` + priv + `" }

[[package]]
name = "requests"
version = "2.32.1"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "uvproj"
version = "0.1.0"
source = { editable = "." }
`,
		// pip with an extra index: pip asks every index for every name.
		"reqs/requirements.txt": "--extra-index-url " + priv + "\ncorp-extra==1.0.0\n",
	})
	a := pypi.New(pypi.Options{
		HTTP: rt, OSV: o.client(rt), Env: envOf(nil),
		Home: filepath.Join(root, "home"), SystemConfigDir: filepath.Join(root, "etc"),
	})
	return &fixture{
		adapter: a, root: root, osv: o, router: rt,
		private: []string{"corp-utils", "corp-extra"}, public: []string{"requests"},
		privateReg: private, privateAsked: []string{"corp-utils", "corp-extra"},
		bump: "9.9.9",
	}
}

func mavenMetadata(w http.ResponseWriter) {
	io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<metadata><versioning><versions>
<version>1.0.0</version><version>2.0.0</version><version>4.13.1</version><version>32.0.0-jre</version><version>99.0.0</version>
</versions></versioning></metadata>`)
}

func mavenFixture(t *testing.T) *fixture {
	o := newOSV(t)
	// The public repositories serve every coordinate, as if someone had
	// published the company's names there: only the order of lookup and
	// the adapter's rules keep private names private.
	public := newFakeServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/maven-metadata.xml") {
			http.NotFound(w, r)
			return
		}
		mavenMetadata(w)
	}))
	private := newFakeServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/maven-metadata.xml") || !strings.Contains(r.URL.Path, "/com/acme/") {
			http.NotFound(w, r)
			return
		}
		mavenMetadata(w)
	}))
	rt := newRouter(t, nil)
	priv := private.URL() + "/maven"
	root := writeTree(t, map[string]string{
		"pom.xml": `<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId>
  <artifactId>app</artifactId>
  <version>1.0.0</version>
  <repositories>
    <repository><id>corp</id><url>` + priv + `</url></repository>
  </repositories>
  <dependencies>
    <dependency><groupId>com.acme</groupId><artifactId>secret</artifactId><version>1.0.0</version></dependency>
    <dependency><groupId>junit</groupId><artifactId>junit</artifactId><version>4.13.1</version><scope>test</scope></dependency>
  </dependencies>
</project>
`,
		"gradle-app/build.gradle": `repositories {
    maven { url '` + priv + `' }
    mavenCentral()
}

dependencies {
    implementation 'com.acme:gradle-secret:2.0.0'
    implementation 'com.google.guava:guava:32.0.0-jre'
}
`,
		"gradle-app/gradle.lockfile": "com.acme:gradle-secret:2.0.0=runtimeClasspath\ncom.google.guava:guava:32.0.0-jre=runtimeClasspath\nempty=\n",
	})
	a := maven.New(maven.Options{
		HTTP: rt, Central: public.URL() + "/central/", Google: public.URL() + "/google/", PluginPortal: public.URL() + "/portal/",
		OSV: o.client(rt), MavenSettings: filepath.Join(t.TempDir(), "settings.xml"),
		// Keep the fixture away from the real Maven installation's settings
		// and ~/.gradle/gradle.properties.
		MavenGlobalSettings: filepath.Join(t.TempDir(), "none.xml"), GradleUserHome: t.TempDir(),
	})
	return &fixture{
		adapter: a, root: root, osv: o, router: rt,
		private: []string{"com.acme:secret", "com.acme:gradle-secret"}, public: []string{"junit:junit", "com.google.guava:guava"},
		privateReg: private, privateAsked: []string{"/com/acme/secret/", "/com/acme/gradle-secret/"},
		bump: "99.0.0",
	}
}

// --- fakes and helpers ---

// isolate keeps the process environment from pointing any adapter at the
// real user's configuration, should one fall back to it.
func isolate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CARGO_HOME", filepath.Join(home, ".cargo"))
	t.Setenv("GOENV", "off")
	// NuGet's user and machine-wide configuration folders.
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("DOTNET_CLI_HOME", home)
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", filepath.Join(home, "NuGetCommon"))
	for _, k := range []string{
		"GOPROXY", "GOPRIVATE", "GONOPROXY", "GONOSUMDB", "NETRC",
		"npm_config_registry", "NPM_CONFIG_REGISTRY", "npm_config_userconfig", "NPM_CONFIG_USERCONFIG",
		"PIP_INDEX_URL", "PIP_EXTRA_INDEX_URL", "PIP_CONFIG_FILE", "UV_INDEX", "UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_EXTRA_INDEX_URL", "PDM_PYPI_URL",
	} {
		t.Setenv(k, "")
	}
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// walk collects the files the adapter wants, as the workspace walk does.
func walk(t *testing.T, a ecosystem.Adapter, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "wwwroot", "target", "vendor", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if a.Wants(d.Name()) {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// fakeServer is an httptest server that records the paths it was asked.
type fakeServer struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []string
}

func newFakeServer(t *testing.T, h http.Handler) *fakeServer {
	f := &fakeServer{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.got = append(f.got, r.URL.Path)
		f.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) URL() string { return f.srv.URL }

func (f *fakeServer) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

// heard reports whether any path the server was asked names name,
// ignoring case, as NuGet lowercases package IDs in its URLs.
func (f *fakeServer) heard(name string) bool {
	for _, p := range f.paths() {
		if strings.Contains(strings.ToLower(p), strings.ToLower(name)) {
			return true
		}
	}
	return false
}

func (f *fakeServer) asked(fragment string) bool {
	for _, p := range f.paths() {
		if strings.Contains(p, fragment) {
			return true
		}
	}
	return false
}

// router sends requests for the public hosts it knows to their fakes and
// lets requests to loopback fakes through. Any other request fails: the
// suite must never touch the network.
type router struct {
	t      *testing.T
	hosts  map[string]*fakeServer
	direct *http.Client
	mu     sync.Mutex
	log    []string // "host path?query", unescaped, as the adapter sent it
}

// publicHosts are the ecosystems' public services. A private package's name
// must never reach one of them.
var publicHosts = []string{
	"registry.npmjs.org", "registry.yarnpkg.com", "api.cdnjs.com", "data.jsdelivr.com", "cdn.jsdelivr.net", "unpkg.com",
	"proxy.golang.org", "sum.golang.org", "pkg.go.dev",
	"index.crates.io", "crates.io", "static.crates.io",
	"pypi.org", "files.pythonhosted.org",
	"repo.maven.apache.org", "repo1.maven.org", "search.maven.org", "central.sonatype.com", "plugins.gradle.org",
	"api.osv.dev",
}

// heardBy lists the requests to public hosts that mention name.
func (r *router) heardBy(name string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var hits []string
	for _, line := range r.log {
		host, rest, _ := strings.Cut(line, " ")
		if slices.Contains(publicHosts, host) && strings.Contains(strings.ToLower(rest), strings.ToLower(name)) {
			hits = append(hits, line)
		}
	}
	return hits
}

func newRouter(t *testing.T, hosts map[string]*fakeServer) *router {
	return &router{t: t, hosts: hosts, direct: &http.Client{}}
}

func (r *router) Do(req *http.Request) (*http.Response, error) {
	target := req.URL.Path
	if q, err := url.QueryUnescape(req.URL.RawQuery); err == nil && q != "" {
		target += "?" + q
	}
	r.mu.Lock()
	r.log = append(r.log, req.URL.Hostname()+" "+target)
	r.mu.Unlock()
	if f := r.hosts[req.URL.Hostname()]; f != nil {
		target, _ := url.Parse(f.URL())
		clone := req.Clone(req.Context())
		clone.URL.Scheme, clone.URL.Host, clone.Host = target.Scheme, target.Host, ""
		return f.srv.Client().Do(clone)
	}
	switch req.URL.Hostname() {
	case "127.0.0.1", "::1", "localhost":
		return r.direct.Do(req)
	}
	r.t.Errorf("request would leave the test: %s %s", req.Method, req.URL.Redacted())
	return nil, fmt.Errorf("conformance test: no network access to %s", req.URL.Host)
}

// osvRecorder is a fake OSV API that records every package it is asked
// about and reports no advisories.
type osvRecorder struct {
	srv   *httptest.Server
	mu    sync.Mutex
	asked []string
}

func newOSV(t *testing.T) *osvRecorder {
	o := &osvRecorder{}
	o.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Queries []struct {
				Package struct{ Name, Ecosystem string } `json:"package"`
			} `json:"queries"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		o.mu.Lock()
		for _, q := range body.Queries {
			o.asked = append(o.asked, q.Package.Name)
		}
		o.mu.Unlock()
		if r.URL.Path != "/v1/querybatch" {
			http.NotFound(w, r)
			return
		}
		results := make([]map[string]any, len(body.Queries))
		for i := range results {
			results[i] = map[string]any{}
		}
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(o.srv.Close)
	return o
}

func (o *osvRecorder) client(doer ecosystem.HTTPDoer) *osv.Client {
	return osv.New(osv.Options{HTTP: doer, API: o.srv.URL})
}

func (o *osvRecorder) names() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.asked)
}
