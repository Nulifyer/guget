package nuget

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// fakePackage is a package the fake feed serves.
type fakePackage struct {
	id, version string
	// groups are the nuspec's dependency groups, by target framework
	// ("" for a group without one); plain lists dependencies outside
	// groups.
	groups []fakeGroup
	plain  []fakeDep
	// lib is the framework folder of its one lib file; "" is
	// netstandard2.0.
	lib string
}

type fakeGroup struct {
	framework string
	deps      []fakeDep
}

type fakeDep struct{ id, version string }

func pkg(id, version string, groups ...fakeGroup) fakePackage {
	return fakePackage{id: id, version: version, groups: groups}
}

func group(framework string, deps ...fakeDep) fakeGroup {
	return fakeGroup{framework: framework, deps: deps}
}

func dep(id, version string) fakeDep { return fakeDep{id: id, version: version} }

func (p fakePackage) nuspec() string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString(`<package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd">` + "\n")
	b.WriteString("  <metadata>\n")
	fmt.Fprintf(&b, "    <id>%s</id>\n    <version>%s</version>\n    <authors>acme</authors>\n    <description>%s</description>\n", p.id, p.version, p.id)
	if len(p.groups) > 0 || len(p.plain) > 0 {
		b.WriteString("    <dependencies>\n")
		for _, d := range p.plain {
			fmt.Fprintf(&b, "      <dependency id=%q version=%q />\n", d.id, d.version)
		}
		for _, g := range p.groups {
			if g.framework == "" {
				b.WriteString("      <group>\n")
			} else {
				fmt.Fprintf(&b, "      <group targetFramework=%q>\n", g.framework)
			}
			for _, d := range g.deps {
				fmt.Fprintf(&b, "        <dependency id=%q version=%q exclude=\"Build,Analyzers\" />\n", d.id, d.version)
			}
			b.WriteString("      </group>\n")
		}
		b.WriteString("    </dependencies>\n")
	}
	b.WriteString("  </metadata>\n</package>\n")
	return b.String()
}

// nupkg is the package, built the same way every time so its hash is
// stable.
func (p fakePackage) nupkg() []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	stamp := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, f := range []struct{ name, body string }{
		{p.id + ".nuspec", p.nuspec()},
		{"lib/" + p.libFolder() + "/_._", ""},
	} {
		fw, err := w.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Store, Modified: stamp})
		if err != nil {
			panic(err)
		}
		fw.Write([]byte(f.body))
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func (p fakePackage) libFolder() string {
	if p.lib == "" {
		return "netstandard2.0"
	}
	return p.lib
}

// fakeFeed is a NuGet v3 feed: a service index and a flat container.
type fakeFeed struct {
	base     string
	packages map[string][]fakePackage // by lowercase id
	mu       sync.Mutex
	requests []string
}

func normalizedVersion(v string) string {
	return strings.ToLower(nugetversion.ParseSemVer(v).Normalized())
}

// serveFeed serves packages on the loopback interface, which a container
// on the host network reaches too.
func serveFeed(t testing.TB, packages []fakePackage) *fakeFeed {
	t.Helper()
	feed := &fakeFeed{packages: map[string][]fakePackage{}}
	for _, p := range packages {
		key := strings.ToLower(p.id)
		feed.packages[key] = append(feed.packages[key], p)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	feed.base = "http://" + ln.Addr().String()
	srv := &http.Server{Handler: http.HandlerFunc(feed.serve)}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return feed
}

// publish adds packages to the feed.
func (f *fakeFeed) publish(packages []fakePackage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range packages {
		key := strings.ToLower(p.id)
		f.packages[key] = append(f.packages[key], p)
	}
}

func (f *fakeFeed) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.URL.Path)
	f.mu.Unlock()
	path := r.URL.Path
	switch {
	case path == "/v3/index.json":
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"version": "3.0.0",
			"resources": []map[string]string{
				{"@id": f.base + "/flat/", "@type": "PackageBaseAddress/3.0.0"},
				{"@id": f.base + "/reg/", "@type": "RegistrationsBaseUrl/3.6.0"},
				{"@id": f.base + "/query", "@type": "SearchQueryService/3.5.0"},
			},
		})
		return
	case strings.HasPrefix(path, "/flat/"):
		parts := strings.Split(strings.TrimPrefix(path, "/flat/"), "/")
		list := f.packages[parts[0]]
		if len(parts) == 2 && parts[1] == "index.json" && len(list) > 0 {
			var versions []string
			for _, p := range list {
				versions = append(versions, normalizedVersion(p.version))
			}
			sort.Slice(versions, func(i, j int) bool {
				return nugetversion.ParseSemVer(versions[i]).Compare(nugetversion.ParseSemVer(versions[j])) < 0
			})
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"versions": versions})
			return
		}
		if len(parts) == 3 {
			for _, p := range list {
				v := normalizedVersion(p.version)
				if v != parts[1] {
					continue
				}
				switch parts[2] {
				case parts[0] + "." + v + ".nupkg":
					w.Header().Set("Content-Type", "application/octet-stream")
					w.Write(p.nupkg())
					return
				case parts[0] + ".nuspec":
					w.Header().Set("Content-Type", "application/xml")
					w.Write([]byte(p.nuspec()))
					return
				}
			}
		}
	}
	http.NotFound(w, r)
}

// lockScenario is a workspace before and after an edit, with the lock
// files restore writes for each.
type lockScenario struct {
	name     string
	packages []fakePackage
	// files are the workspace before the edit; after replaces or adds
	// files ("" deletes one).
	files map[string]string
	// prior, when set, is restored before files are written over it, so
	// the lock files before the edit are what restore keeps from it.
	prior map[string]string
	// behind writes files over prior without a restore: the lock files were
	// behind the project before the edit.
	behind bool
	// lockedMode restores with --locked-mode.
	lockedMode bool
	// log is the packages the log names, by lock file: only for a lock file
	// that was behind.
	log   map[string]string
	after map[string]string
	// restore are the projects restore runs on; lockfiles the lock files
	// compared, both relative to the workspace.
	restore   []string
	lockfiles []string
	// left, when set, is why guget leaves a lock file to restore, by lock
	// file.
	left map[string]string
	// published are packages the feed gains after the lock files before
	// the edit are written.
	published []fakePackage
	// fails is set when restore fails after the edit.
	fails bool
	// assets keeps the project section of each project.assets.json restore
	// wrote before the edit, for the replay.
	assets bool
	// forceEvaluate restores with --force-evaluate, as guget does in
	// locked mode.
	forceEvaluate bool
}

const nugetConfig = `<?xml version="1.0" encoding="utf-8"?>
<configuration>
  <packageSources>
    <clear />
    <add key="fake" value="%s/v3/index.json" allowInsecureConnections="true" />
  </packageSources>
</configuration>
`

// writeWorkspace writes sc's files, with after applied when after is set,
// and a NuGet.Config naming feed.
func writeWorkspace(t testing.TB, dir string, sc lockScenario, feed *fakeFeed, after bool) {
	t.Helper()
	files := map[string]string{}
	for name, body := range sc.files {
		files[name] = body
	}
	if after {
		for name, body := range sc.after {
			files[name] = body
		}
	}
	files["NuGet.Config"] = fmt.Sprintf(nugetConfig, feed.base)
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if body == "" {
			os.Remove(path)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// recordedAssets is the testdata path of the project section of the
// project.assets.json next to lockfile before the edit.
func recordedAssets(sc lockScenario, lockfile string) string {
	return filepath.Join("testdata", "lockwrite", sc.name, strings.ReplaceAll(filepath.Dir(lockfile), "/", "_")+".assets0.json")
}

// recorded is the testdata path of lockfile's recording: lock0 before the
// edit, lock1 after.
func recorded(sc lockScenario, lockfile string, n int) string {
	return filepath.Join("testdata", "lockwrite", sc.name, fmt.Sprintf("%s.lock%d.json", strings.ReplaceAll(filepath.Dir(lockfile), "/", "_"), n))
}

func project(framework string, items ...string) string {
	return projectWith(framework, "", items...)
}

func projectWith(framework, properties string, items ...string) string {
	tf := "TargetFramework"
	if strings.Contains(framework, ";") {
		tf = "TargetFrameworks"
	}
	var b strings.Builder
	b.WriteString("<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup>\n")
	fmt.Fprintf(&b, "    <%s>%s</%s>\n", tf, framework, tf)
	b.WriteString("    <RestorePackagesWithLockFile>true</RestorePackagesWithLockFile>\n    <NuGetAudit>false</NuGetAudit>\n")
	b.WriteString(properties)
	b.WriteString("  </PropertyGroup>\n")
	if len(items) > 0 {
		b.WriteString("  <ItemGroup>\n")
		for _, item := range items {
			b.WriteString("    " + item + "\n")
		}
		b.WriteString("  </ItemGroup>\n")
	}
	b.WriteString("</Project>\n")
	return b.String()
}

func ref(id, version string) string {
	return fmt.Sprintf("<PackageReference Include=%q Version=%q />", id, version)
}

func cref(id string) string { return fmt.Sprintf("<PackageReference Include=%q />", id) }

func pref(path string) string { return fmt.Sprintf("<ProjectReference Include=%q />", path) }

func central(pinning bool, items ...string) string {
	var b strings.Builder
	b.WriteString("<Project>\n  <PropertyGroup>\n    <ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>\n")
	if pinning {
		b.WriteString("    <CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled>\n")
	}
	b.WriteString("  </PropertyGroup>\n  <ItemGroup>\n")
	for _, item := range items {
		b.WriteString("    " + item + "\n")
	}
	b.WriteString("  </ItemGroup>\n</Project>\n")
	return b.String()
}

func pv(id, version string) string {
	return fmt.Sprintf("<PackageVersion Include=%q Version=%q />", id, version)
}

// netstandard are the packages a .NET Standard 2.0 project restores.
var netstandard = []fakePackage{
	pkg("NETStandard.Library", "2.0.3", group(".NETStandard1.0", dep("Microsoft.NETCore.Platforms", "1.1.0"))),
	pkg("Microsoft.NETCore.Platforms", "1.1.0"),
}

// netfx are the packages the SDK references for .NET Framework targets
// where the machine has no reference assemblies.
var netfx = []fakePackage{
	pkg("Microsoft.NETFramework.ReferenceAssemblies", "1.0.0",
		group(".NETFramework4.7.2", dep("Microsoft.NETFramework.ReferenceAssemblies.net472", "1.0.0")),
		group(".NETFramework4.8", dep("Microsoft.NETFramework.ReferenceAssemblies.net48", "1.0.0"))),
	pkg("Microsoft.NETFramework.ReferenceAssemblies", "1.0.3",
		group(".NETFramework4.7.2", dep("Microsoft.NETFramework.ReferenceAssemblies.net472", "1.0.3")),
		group(".NETFramework4.8", dep("Microsoft.NETFramework.ReferenceAssemblies.net48", "1.0.3"))),
	pkg("Microsoft.NETFramework.ReferenceAssemblies.net472", "1.0.0"),
	pkg("Microsoft.NETFramework.ReferenceAssemblies.net472", "1.0.3"),
	pkg("Microsoft.NETFramework.ReferenceAssemblies.net48", "1.0.0"),
	pkg("Microsoft.NETFramework.ReferenceAssemblies.net48", "1.0.3"),
}

var acme = []fakePackage{
	pkg("Acme.A", "1.0.0", group(".NETStandard2.0", dep("Acme.B", "1.0.0"))),
	pkg("Acme.A", "1.1.0", group(".NETStandard2.0", dep("Acme.B", "1.1.0"))),
	pkg("Acme.A", "2.0.0", group(".NETStandard2.0", dep("Acme.B", "2.0.0"), dep("Acme.C", "[1.0.0, 2.0.0)"))),
	pkg("Acme.B", "1.0.0"),
	pkg("Acme.B", "1.1.0"),
	pkg("Acme.B", "2.0.0", group(".NETStandard2.0", dep("Acme.Core", "[1.0.0]"))),
	pkg("Acme.C", "1.0.0", group(".NETStandard2.0", dep("Acme.Core", "1.0.0"))),
	pkg("Acme.C", "1.5.0", group(".NETStandard2.0", dep("Acme.Core", "1.0.0"))),
	pkg("Acme.Core", "1.0.0"),
	pkg("Acme.Core", "2.0.0"),
	pkg("acme.lower", "1.0"),
	pkg("Acme.Pre", "1.0.0-beta.1"),
	pkg("Acme.Pre", "1.0.0-beta.2", group("", dep("Acme.Core", "1.0.0"))),
	pkg("Acme.Multi", "1.0.0",
		group(".NETStandard2.0", dep("Acme.B", "1.0.0")),
		group("net8.0", dep("Acme.Core", "2.0.0")),
		group(".NETFramework4.6.2")),
	pkg("Acme.Cousin", "1.0.0", group(".NETStandard2.0", dep("Acme.Core", "2.0.0"))),
}

func with(lists ...[]fakePackage) []fakePackage {
	var out []fakePackage
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

var lockScenarios = []lockScenario{
	{
		name:     "in-range",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "[1.0.0, 2.0.0)"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "[1.1.0, 2.0.0)"))},
	},
	{
		name:     "past-range",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "[1.0.0, 2.0.0)"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "2.0.0"))},
	},
	{
		name:     "add",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.C", "1.0.0"), ref("acme.LOWER", "1.0"))},
	},
	{
		name:     "remove",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "2.0.0"), ref("Acme.Pre", "1.0.0-beta.2"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.Pre", "1.0.0-beta.2"))},
	},
	{
		name:     "remove-last",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0")},
	},
	{
		name:     "transitive-pin",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.B", "1.1.0"))},
	},
	{
		name:     "approximate",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.5"))},
	},
	{
		name:     "cousin",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.C", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.C", "1.5.0"), ref("Acme.Cousin", "1.0.0"))},
	},
	{
		name:     "central",
		packages: acme,
		files: map[string]string{
			"Directory.Packages.props": central(false, pv("Acme.A", "1.0.0"), pv("Acme.B", "1.0.0"), pv("Acme.C", "1.0.0")),
			"app/app.csproj":           project("net11.0", cref("Acme.A")),
		},
		after: map[string]string{
			"Directory.Packages.props": central(false, pv("Acme.A", "2.0.0"), pv("Acme.B", "2.0.0"), pv("Acme.C", "1.0.0")),
		},
	},
	{
		name:     "central-pinning",
		packages: acme,
		files: map[string]string{
			"Directory.Packages.props": central(true, pv("Acme.A", "1.0.0"), pv("Acme.B", "1.1.0"), pv("Acme.Core", "2.0.0")),
			"app/app.csproj":           project("net11.0", cref("Acme.A")),
		},
		after: map[string]string{
			"Directory.Packages.props": central(true, pv("Acme.A", "1.1.0"), pv("Acme.B", "1.1.0"), pv("Acme.Core", "2.0.0"), pv("Acme.C", "1.5.0")),
			"app/app.csproj":           project("net11.0", cref("Acme.A"), cref("Acme.C")),
		},
	},
	{
		name:     "project-reference",
		packages: with(acme, netstandard),
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/Lib.csproj")),
			"lib/Lib.csproj": project("netstandard2.0", ref("Acme.A", "1.0.0")),
		},
		after: map[string]string{
			"lib/Lib.csproj": project("netstandard2.0", ref("Acme.A", "1.1.0")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "app/packages.lock.json"},
	},
	{
		name:     "multi-target",
		packages: with(acme, netstandard),
		files:    map[string]string{"lib/lib.csproj": project("netstandard2.0;net11.0", ref("Acme.Multi", "1.0.0"))},
		after:    map[string]string{"lib/lib.csproj": project("netstandard2.0;net11.0", ref("Acme.Multi", "1.0.0"), ref("Acme.Pre", "1.0.0-beta.1"))},
	},
	{
		name:     "floating",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.*"))},
	},
	{
		// Each form of floating version takes the version restore does,
		// and the lock file writes it as restore does.
		name:     "floating-forms",
		packages: with(acme, floats),
		files:    map[string]string{"app/app.csproj": project("net11.0", floatRefs("Float.Minor", "1.*")...)},
		after:    map[string]string{"app/app.csproj": project("net11.0", floatRefs("Float.Minor", "2.*")...)},
	},
	{
		// A floating range that meets another dependency on its package
		// is compared as the highest version it can match: it evicts a
		// lower bound it can float above, and a direct one eclipses the
		// rest.
		name:     "floating-meets",
		packages: acme,
		files: map[string]string{
			"lib/lib.csproj":   project("net11.0", ref("Acme.B", "1.*")),
			"lib4/lib4.csproj": project("net11.0", ref("Acme.B", "1.0.*")),
			"app/app.csproj":   project("net11.0", ref("Acme.A", "1.0.0"), pref("../lib/lib.csproj")),
			"app2/app2.csproj": project("net11.0", pref("../lib/lib.csproj"), ref("Acme.A", "1.0.0")),
			"app3/app3.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.B", "1.*")),
			"app4/app4.csproj": project("net11.0", ref("Acme.A", "1.0.0"), pref("../lib4/lib4.csproj")),
		},
		after: map[string]string{
			"app/app.csproj":   project("net11.0", ref("Acme.A", "1.1.0"), pref("../lib/lib.csproj")),
			"app2/app2.csproj": project("net11.0", pref("../lib/lib.csproj"), ref("Acme.A", "1.1.0")),
			"app3/app3.csproj": project("net11.0", ref("Acme.A", "1.1.0"), ref("Acme.B", "1.*")),
			"app4/app4.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.C", "1.0.0"), pref("../lib4/lib4.csproj")),
		},
		restore:   []string{"app/app.csproj", "app2/app2.csproj", "app3/app3.csproj", "app4/app4.csproj"},
		lockfiles: []string{"app/packages.lock.json", "app2/packages.lock.json", "app3/packages.lock.json", "app4/packages.lock.json", "lib/packages.lock.json", "lib4/packages.lock.json"},
	},
	{
		// Central floating versions across project references, as
		// solutions that float every package by major version do.
		name:     "floating-meets-central",
		packages: acme,
		files: map[string]string{
			"Directory.Build.props":    "<Project>\n  <PropertyGroup>\n    <CentralPackageFloatingVersionsEnabled>true</CentralPackageFloatingVersionsEnabled>\n  </PropertyGroup>\n</Project>\n",
			"Directory.Packages.props": central(false, pv("Acme.A", "1.0.0"), pv("Acme.B", "1.*"), pv("Acme.C", "1.*")),
			"lib/lib.csproj":           project("net11.0", cref("Acme.B")),
			"app/app.csproj":           project("net11.0", cref("Acme.A"), cref("Acme.B"), pref("../lib/lib.csproj")),
			"app2/app2.csproj":         project("net11.0", cref("Acme.A"), pref("../lib/lib.csproj")),
		},
		after: map[string]string{
			"Directory.Packages.props": central(false, pv("Acme.A", "1.1.0"), pv("Acme.B", "1.*"), pv("Acme.C", "1.*")),
			"lib/lib.csproj":           project("net11.0", cref("Acme.B"), cref("Acme.C")),
		},
		restore:   []string{"app/app.csproj", "app2/app2.csproj"},
		lockfiles: []string{"app/packages.lock.json", "app2/packages.lock.json", "lib/packages.lock.json"},
	},
	{
		// A floating range whose lower bound has no version is no
		// warning (restore's NU1601 skips floating ranges); one with no
		// version in its float takes the lowest above it.
		name: "floating-gap",
		packages: with(acme, []fakePackage{
			pkg("Gap.X", "1.3.0"), pkg("Gap.X", "1.4.0"),
			pkg("Gap.Y", "1.3.0"), pkg("Gap.Y", "2.0.0"),
		}),
		files: map[string]string{"app/app.csproj": projectWith("net11.0", "    <WarningsAsErrors>NU1601;NU1603</WarningsAsErrors>\n", ref("Gap.X", "1.*"), ref("Gap.Y", "1.2.*"))},
		after: map[string]string{"app/app.csproj": projectWith("net11.0", "    <WarningsAsErrors>NU1601;NU1603</WarningsAsErrors>\n", ref("Gap.X", "1.*"), ref("Gap.Y", "1.2.*"), ref("Acme.A", "1.0.0"))},
	},
	{
		// A version published inside a floating range after the lock file
		// was written: a lock file restore keeps stays, and one the edit
		// makes it rewrite floats to the new version.
		name: "floating-published",
		packages: with(acme, []fakePackage{
			pkg("Float.N", "1.0.0"), pkg("Float.N", "1.1.0", group(".NETStandard2.0", dep("Acme.Core", "1.0.0"))),
		}),
		published: []fakePackage{pkg("Float.N", "1.2.0", group(".NETStandard2.0", dep("Acme.Core", "2.0.0")))},
		files: map[string]string{
			"lib/lib.csproj":   project("net11.0", ref("Float.N", "1.*")),
			"app/app.csproj":   project("net11.0", ref("Acme.A", "1.0.0"), pref("../lib/lib.csproj")),
			"app2/app2.csproj": project("net11.0", ref("Float.N", "1.*"), ref("Acme.Core", "1.0.0")),
		},
		after: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.A", "1.1.0"), pref("../lib/lib.csproj")),
		},
		restore:   []string{"app/app.csproj", "app2/app2.csproj"},
		lockfiles: []string{"app/packages.lock.json", "app2/packages.lock.json", "lib/packages.lock.json"},
	},
	{
		name:     "floating-central",
		packages: with(acme, floats),
		files: map[string]string{
			"Directory.Packages.props": central(false, `<PackageVersion Include="Float.Minor" Version="1.*" />`, `<PackageVersion Include="Float.Pre" Version="1.3.0-*" />`, `<PackageVersion Include="Acme.A" Version="1.0.0" />`),
			"app/app.csproj":           projectWith("net11.0", "    <CentralPackageFloatingVersionsEnabled>true</CentralPackageFloatingVersionsEnabled>\n", cref("Float.Minor"), cref("Float.Pre"), cref("Acme.A")),
		},
		after: map[string]string{
			"Directory.Packages.props": central(false, `<PackageVersion Include="Float.Minor" Version="1.*" />`, `<PackageVersion Include="Float.Pre" Version="1.3.0-*" />`, `<PackageVersion Include="Acme.A" Version="1.1.0" />`),
		},
	},
	{
		name:     "net8-project-reference",
		packages: with(acme, netstandard, targetingPack8),
		files: map[string]string{
			"app/App.csproj": project("net8.0", ref("Acme.Core", "1.0.0"), pref("../lib/Lib.csproj")),
			"lib/Lib.csproj": project("netstandard2.0", ref("Acme.A", "1.0.0")),
		},
		after: map[string]string{
			"app/App.csproj": project("net8.0", ref("Acme.Core", "2.0.0"), ref("Acme.Multi", "1.0.0"), pref("../lib/Lib.csproj")),
		},
		restore:   []string{"app/App.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "app/packages.lock.json"},
	},
	{
		name:     "central-shared",
		packages: with(acme, targetingPack8),
		files: map[string]string{
			"Directory.Packages.props": central(false, pv("Acme.A", "1.0.0"), pv("Acme.C", "1.0.0")),
			"one/one.csproj":           project("net11.0", cref("Acme.A")),
			"two/two.csproj":           project("net8.0", cref("Acme.A"), cref("Acme.C")),
		},
		after: map[string]string{
			"Directory.Packages.props": central(false, pv("Acme.A", "1.1.0"), pv("Acme.C", "1.0.0")),
		},
	},
	{
		name:     "pruning",
		packages: with(acme, system),
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Sys", "1.0.0"))},
	},
	{
		// Where restore prunes, a referenced project losing a reference
		// keeps the lock file valid, so restore leaves it as it is.
		name:     "pruning-project-remove",
		packages: with(acme, netstandard),
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.C", "1.0.0")),
		},
		after: map[string]string{
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "app/packages.lock.json"},
	},
	{
		// A lock file restore keeps for a referenced project's dropped
		// reference stays as it is through an edit that keeps it valid,
		// and is left to restore through one that does not.
		name:     "pruning-stale",
		log:      map[string]string{"app/packages.lock.json": "Acme.A, Acme.B"},
		packages: with(acme, netstandard),
		prior: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.C", "1.0.0")),
		},
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0")),
		},
		after: map[string]string{
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.1.0")),
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), ref("Acme.Pre", "1.0.0-beta.2"), pref("../lib/lib.csproj")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "app/packages.lock.json"},
	},
	{
		// The project file was edited by hand since the lock file was
		// written: a version, a package more and one less.
		name:     "behind",
		log:      map[string]string{"app/packages.lock.json": "Acme.A, Acme.Core, Acme.B"},
		packages: acme,
		prior:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Cousin", "1.0.0"), ref("Acme.Core", "2.0.0"))},
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.1.0"), ref("Acme.C", "1.0.0"), ref("Acme.Core", "1.0.0"))},
		behind:   true,
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "2.0.0"), ref("Acme.C", "1.0.0"), ref("Acme.Core", "1.0.0"))},
	},
	{
		// A library and a central version changed since.
		name:     "behind-library-central",
		log:      map[string]string{"app/packages.lock.json": "Acme.C"},
		packages: acme,
		prior: map[string]string{
			"Directory.Packages.props": central(true, pv("Acme.A", "1.0.0"), pv("Acme.B", "1.0.0"), pv("Acme.C", "1.0.0")),
			"app/app.csproj":           project("net11.0", cref("Acme.C"), pref("../lib/lib.csproj")),
			"lib/lib.csproj":           project("net11.0"),
		},
		files: map[string]string{
			"Directory.Packages.props": central(true, pv("Acme.A", "1.0.0"), pv("Acme.B", "1.1.0"), pv("Acme.C", "1.0.0")),
			"app/app.csproj":           project("net11.0", cref("Acme.C"), pref("../lib/lib.csproj")),
			"lib/lib.csproj":           project("net11.0", cref("Acme.A")),
		},
		behind: true,
		after: map[string]string{
			"Directory.Packages.props": central(true, pv("Acme.A", "1.0.0"), pv("Acme.B", "1.1.0"), pv("Acme.C", "1.5.0")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"app/packages.lock.json"},
	},
	{
		name:     "pruning-stale-kept",
		packages: with(acme, netstandard),
		prior: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.C", "1.0.0")),
		},
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0")),
		},
		after: map[string]string{
			"lib/lib.csproj": project("net11.0"),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "app/packages.lock.json"},
	},
	{
		// Without pruning, it does not.
		name:     "project-remove",
		packages: with(acme, netstandard),
		files: map[string]string{
			"app/app.csproj": projectWith("net11.0", noPruning, ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.C", "1.0.0")),
		},
		after: map[string]string{
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "app/packages.lock.json"},
	},
	{
		// In locked mode guget restores with --force-evaluate, which
		// rewrites a lock file restore would keep.
		name:     "locked-mode",
		packages: with(acme, netstandard),
		files: map[string]string{
			"app/app.csproj": projectWith("net11.0", locked, ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0")),
		},
		after: map[string]string{
			"app/app.csproj": projectWith("net11.0", locked, ref("Acme.Core", "1.0.0")),
		},
		restore:       []string{"app/app.csproj"},
		lockfiles:     []string{"app/packages.lock.json"},
		forceEvaluate: true,
	},
	{
		// Dropping a project reference keeps the lock file valid.
		name:     "remove-project-reference",
		packages: with(acme, netstandard),
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0")),
		},
		after: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"app/packages.lock.json"},
	},
	{
		// For .NET Framework the SDK references
		// Microsoft.NETFramework.ReferenceAssemblies, which does not flow
		// to projects that reference it.
		name:     "netfx-implicit",
		packages: with(acme, netfx),
		files: map[string]string{
			"app/app.csproj": project("net48", ref("Acme.A", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net472", ref("Acme.Core", "1.0.0")),
		},
		after: map[string]string{
			"app/app.csproj": project("net48", ref("Acme.A", "1.1.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net472", ref("Acme.Core", "2.0.0")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"app/packages.lock.json", "lib/packages.lock.json"},
	},
	{
		// A project's own reference replaces it; with pruning on for
		// .NET Framework next to .NET 11.
		name:     "netfx-explicit",
		packages: with(acme, netfx, netstandard),
		files: map[string]string{
			"app/app.csproj": project("net472;net11.0", ref("Acme.A", "1.0.0"), `<PackageReference Include="Microsoft.NETFramework.ReferenceAssemblies" Version="1.0.0" PrivateAssets="all" />`),
		},
		after: map[string]string{
			"app/app.csproj": project("net472;net11.0", ref("Acme.A", "1.1.0"), `<PackageReference Include="Microsoft.NETFramework.ReferenceAssemblies" Version="1.0.0" PrivateAssets="all" />`),
		},
	},
	{
		// Under central package management the implicit reference keeps
		// the SDK's version.
		name:     "netfx-central",
		packages: with(acme, netfx),
		files: map[string]string{
			"Directory.Packages.props": central(false, `<PackageVersion Include="Acme.A" Version="1.0.0" />`),
			"app/app.csproj":           project("net48", cref("Acme.A")),
		},
		after: map[string]string{
			"Directory.Packages.props": central(false, `<PackageVersion Include="Acme.A" Version="1.1.0" />`),
		},
	},
	{
		// A Directory.Build.targets condition can ask which packages a
		// project references so far (AnyHaveMetadataValue on Identity,
		// case-insensitive).
		name:     "item-function",
		packages: acme,
		files: map[string]string{
			"Directory.Packages.props": central(false, pv("Acme.Core", "1.0.0"), pv("Acme.A", "1.0.0"), pv("Acme.C", "1.0.0")),
			"Directory.Build.targets": `<Project>
  <ItemGroup Condition="@(PackageReference->AnyHaveMetadataValue('Identity', 'acme.core'))">
    <PackageReference Include="Acme.A" />
  </ItemGroup>
  <ItemGroup Condition="!@(PackageReference->AnyHaveMetadataValue('Identity', 'Acme.Core'))">
    <PackageReference Include="Acme.C" />
  </ItemGroup>
</Project>
`,
			"app/app.csproj": project("net11.0", cref("Acme.Core")),
			"lib/lib.csproj": project("net11.0"),
		},
		after: map[string]string{
			"Directory.Packages.props": central(false, pv("Acme.Core", "1.0.0"), pv("Acme.A", "1.1.0"), pv("Acme.C", "1.5.0")),
		},
		lockfiles: []string{"app/packages.lock.json", "lib/packages.lock.json"},
	},
	{
		// Conditions decide as restore does: Configuration is Debug and
		// Platform AnyCPU, but only after Directory.Build.props; a property
		// nothing sets is empty; IsTargetFrameworkCompatible is NuGet's.
		name:     "conditions",
		packages: with(acme, netstandard),
		files: map[string]string{
			"Directory.Build.props": conditionProps,
			"app/app.csproj":        projectWith("netstandard2.0;net11.0", noPruning, conditionItems("1.0.0")...),
			"lib/lib.csproj":        project("netstandard2.0", ref("Acme.C", "1.5.0")),
		},
		after: map[string]string{
			"app/app.csproj": projectWith("netstandard2.0;net11.0", noPruning, conditionItems("1.1.0")...),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"app/packages.lock.json", "lib/packages.lock.json"},
	},
	{
		// A project that references another requires at least its
		// version: PackageVersion, else Version, else VersionPrefix and
		// VersionSuffix.
		name:     "project-version",
		packages: with(acme, netstandard),
		files: map[string]string{
			"app/app.csproj":   project("net11.0", ref("Acme.Core", "1.0.0"), pref("../mid/mid.csproj")),
			"mid/mid.csproj":   projectWith("net11.0", "    <Version>1.23</Version>\n", pref("../lib/lib.csproj"), pref("../lib2/lib2.csproj")),
			"lib/lib.csproj":   projectWith("net11.0", "    <VersionPrefix>2.0.0</VersionPrefix>\n    <VersionSuffix>beta.1</VersionSuffix>\n", ref("Acme.A", "1.0.0")),
			"lib2/lib2.csproj": projectWith("net11.0", "    <Version>9.0.0</Version>\n    <PackageVersion>3.0.0.1+abc</PackageVersion>\n", pref("../lib3/lib3.csproj")),
			"lib3/lib3.csproj": projectWith("net11.0", "    <VersionPrefix>4.1</VersionPrefix>\n"),
		},
		after: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), ref("Acme.A", "1.0.0"), pref("../mid/mid.csproj")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"app/packages.lock.json", "mid/packages.lock.json", "lib2/packages.lock.json"},
	},
	{
		// A project referenced more than once counts once.
		name:     "project-reference-twice",
		packages: acme,
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../mid/mid.csproj"), pref("../lib/lib.csproj"), pref("../lib/./lib.csproj")),
			"mid/mid.csproj": project("net11.0", pref("../lib/lib.csproj"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": project("net11.0", ref("Acme.A", "1.0.0")),
		},
		after: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "2.0.0"), pref("../mid/mid.csproj"), pref("../lib/lib.csproj"), pref("../lib/./lib.csproj")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"app/packages.lock.json", "mid/packages.lock.json"},
	},
	{
		// Where restore prunes, a referenced project's new dependency
		// that is pruned keeps the lock file valid.
		name:     "pruning-project-add-pruned",
		packages: with(acme, system),
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/lib.csproj")),
			"lib/lib.csproj": projectWith("netstandard2.0", "    <DisableImplicitFrameworkReferences>true</DisableImplicitFrameworkReferences>\n", ref("Acme.A", "1.0.0")),
		},
		after: map[string]string{
			"lib/lib.csproj": projectWith("netstandard2.0", "    <DisableImplicitFrameworkReferences>true</DisableImplicitFrameworkReferences>\n", ref("Acme.A", "1.0.0"), ref("System.Buffers", "4.5.1")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "app/packages.lock.json"},
	},
	{
		// Restore skips a project reference that does not reference its
		// output, such as an analyzer project.
		name:     "analyzer-reference",
		packages: with(acme, netstandard),
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"), `<ProjectReference Include="../gen/gen.csproj" OutputItemType="Analyzer" ReferenceOutputAssembly="false" />`),
			"gen/gen.csproj": project("netstandard2.0", ref("Acme.Core", "1.0.0")),
		},
		after: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.A", "1.1.0"), `<ProjectReference Include="../gen/gen.csproj" OutputItemType="Analyzer" ReferenceOutputAssembly="false" />`),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"app/packages.lock.json"},
	},
	{
		// A lock file is used where it exists, unless the project turns it
		// off.
		name:     "lock-file-unset",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": strings.Replace(project("net11.0", ref("Acme.A", "1.1.0")), "    <RestorePackagesWithLockFile>true</RestorePackagesWithLockFile>\n", "", 1)},
	},
	{
		// net10.0 takes its data from the SDK's PrunePackageData folder.
		name:     "pruning-net10",
		packages: with(acme, system, targetingPack10),
		files:    map[string]string{"app/app.csproj": project("net10.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net10.0", ref("Acme.A", "1.0.0"), ref("Acme.Sys", "1.0.0"))},
	},
	{
		// A range that does not hold the framework's version is not pruned.
		name:     "pruning-range",
		packages: with(acme, system),
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.Sys", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.Sys", "1.0.0"), ref("Acme.SysRange", "1.0.0"))},
	},
	{
		name:     "pruning-off",
		packages: with(acme, system),
		files:    map[string]string{"app/app.csproj": projectWith("net11.0", noPruning, ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": projectWith("net11.0", noPruning, ref("Acme.A", "1.0.0"), ref("Acme.Sys", "1.0.0"))},
	},
	{
		// The ASP.NET Core shared framework prunes its own packages.
		name:     "pruning-web",
		packages: with(acme, system, targetingPack10),
		files:    map[string]string{"app/app.csproj": web(project("net10.0", ref("Acme.A", "1.0.0")))},
		after:    map[string]string{"app/app.csproj": web(project("net10.0", ref("Acme.A", "1.0.0"), ref("Acme.Ext", "1.0.0")))},
	},
	{
		name:     "pruning-framework-reference",
		packages: with(acme, system, targetingPack10),
		files:    map[string]string{"app/app.csproj": project("net10.0", ref("Acme.A", "1.0.0"), aspnet)},
		after:    map[string]string{"app/app.csproj": project("net10.0", ref("Acme.A", "1.0.0"), ref("Acme.Ext", "1.0.0"), aspnet)},
	},
	{
		// A referenced project prunes its own references, and the
		// project restoring prunes what the referenced one brings.
		name:     "pruning-project",
		packages: with(acme, system, netstandard),
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"), pref("../lib/lib.csproj"), pref("../std/std.csproj")),
			"lib/lib.csproj": project("net11.0", ref("System.Buffers", "4.5.1"), ref("Acme.B", "1.0.0")),
			"std/std.csproj": project("netstandard2.0", ref("System.Memory", "4.5.0")),
		},
		after: map[string]string{
			"lib/lib.csproj": project("net11.0", ref("System.Buffers", "4.5.1"), ref("Acme.B", "1.0.0"), ref("Acme.Sys", "1.0.0")),
			"std/std.csproj": project("netstandard2.0", ref("System.Memory", "4.5.0"), ref("Acme.Sys", "1.0.0")),
		},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "std/packages.lock.json", "app/packages.lock.json"},
	},
	{
		// The other frameworks of a project targeting .NET 10 prune too,
		// with data built into the SDK.
		name:     "pruning-multi",
		packages: with(acme, system, netstandard),
		files:    map[string]string{"lib/lib.csproj": project("netstandard2.0;net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"lib/lib.csproj": project("netstandard2.0;net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Sys", "1.0.0"))},
		left:     map[string]string{"lib/packages.lock.json": "package pruning in netstandard2.0: its data is built into the .NET SDK"},
	},
	{
		// Where restore recorded that data in project.assets.json, from
		// the same SDK, it serves.
		name:     "pruning-assets",
		packages: with(acme, system, oldSystem, netstandard),
		files:    map[string]string{"lib/lib.csproj": project("netstandard2.0;net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Old", "1.0.0"))},
		after:    map[string]string{"lib/lib.csproj": project("netstandard2.0;net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Old", "1.0.0"), ref("Acme.Sys", "1.0.0"))},
		assets:   true,
	},
	{
		name:     "pruning-assets-net8",
		packages: with(acme, system, oldSystem, targetingPack8),
		files:    map[string]string{"lib/lib.csproj": project("net8.0;net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Old", "1.0.0"))},
		after:    map[string]string{"lib/lib.csproj": project("net8.0;net11.0", ref("Acme.A", "1.1.0"), ref("Acme.Old", "1.0.0"), ref("Acme.Sys", "1.0.0"))},
		assets:   true,
	},
	{
		// Restore records nothing for .NET Framework, where it prunes
		// nothing.
		name:     "pruning-assets-netfx",
		packages: with(acme, system, oldSystem, netfx),
		files:    map[string]string{"lib/lib.csproj": project("net48;net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Old", "1.0.0"))},
		after:    map[string]string{"lib/lib.csproj": project("net48;net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Old", "1.0.0"), ref("Acme.Sys", "1.0.0"))},
		assets:   true,
	},
	{
		name:     "pruning-direct",
		packages: with(acme, system),
		files:    map[string]string{"app/app.csproj": projectWith("net11.0", strict, ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": projectWith("net11.0", strict, ref("Acme.A", "1.0.0"), ref("System.Buffers", "4.5.1"))},
		left:     map[string]string{"app/packages.lock.json": "restore would warn: System.Buffers is pruned (NU1510)"},
		fails:    true,
	},
	{
		name:     "incompatible",
		packages: with(acme, targetingPack8, []fakePackage{{id: "Acme.Net9", version: "1.0.0", lib: "net9.0"}}),
		files:    map[string]string{"app/app.csproj": project("net8.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net8.0", ref("Acme.A", "1.0.0"), ref("Acme.Net9", "1.0.0"))},
		left:     map[string]string{"app/packages.lock.json": "Acme.Net9 1.0.0 has no assets for net8.0 (NU1202)"},
		fails:    true,
	},
	{
		// A lower version takes its lower dependencies with it.
		name:     "lower",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "2.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
	},
	{
		name:     "lower-in-a-library",
		packages: with(acme, netstandard),
		files: map[string]string{
			"app/app.csproj": project("net11.0", ref("Acme.Core", "1.0.0"), pref("../lib/Lib.csproj")),
			"lib/Lib.csproj": project("netstandard2.0", ref("Acme.A", "1.1.0")),
		},
		after:     map[string]string{"lib/Lib.csproj": project("netstandard2.0", ref("Acme.A", "1.0.0"))},
		restore:   []string{"app/app.csproj"},
		lockfiles: []string{"lib/packages.lock.json", "app/packages.lock.json"},
	},
	{
		name:     "downgrade",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "2.0.0"), ref("Acme.B", "1.1.0"))},
		left:     map[string]string{"app/packages.lock.json": "Acme.A needs Acme.B [2.0.0, ); restore takes 1.1.0"},
		fails:    true,
	},
	{
		// A floating direct reference eclipses a transitive one, and
		// restore fails when the version it floats to is below it.
		name:     "floating-downgrade",
		packages: acme,
		files:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.B", "1.0.*"))},
		after:    map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.1.0"), ref("Acme.B", "1.0.*"))},
		left:     map[string]string{"app/packages.lock.json": "Acme.A needs Acme.B [1.1.0, ); restore takes 1.0.0"},
		fails:    true,
	},
	{
		name:     "warnings-as-errors",
		packages: acme,
		files:    map[string]string{"app/app.csproj": projectWith("net11.0", strict, ref("Acme.A", "1.0.0"))},
		after:    map[string]string{"app/app.csproj": projectWith("net11.0", strict, ref("Acme.A", "1.0.5"))},
		left:     map[string]string{"app/packages.lock.json": "restore would warn: Acme.A 1.0.5 is not found; restore takes 1.1.0 (NU1601)"},
		fails:    true,
	},
	{
		// A feed lists versions in lowercase; restore writes each
		// package's version as its .nuspec has it, whatever case the
		// reference or the dependency asks in.
		name: "label-case",
		packages: with(acme, []fakePackage{
			pkg("Acme.Label", "1.0.0-CI01", group(".NETStandard2.0", dep("Acme.Label.Dep", "1.0.0-ci01"))),
			pkg("Acme.Label.Dep", "1.0.0-CI01"),
		}),
		files: map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"))},
		after: map[string]string{"app/app.csproj": project("net11.0", ref("Acme.A", "1.0.0"), ref("Acme.Label", "1.0.0-ci01"))},
	},
}

const strict = "    <TreatWarningsAsErrors>true</TreatWarningsAsErrors>\n"

const conditionProps = `<Project>
  <PropertyGroup>
    <UsePre Condition="'$(Configuration)' == ''">yes</UsePre>
  </PropertyGroup>
  <ItemGroup Condition="'$(Configuration)' == 'Release'">
    <PackageReference Include="Acme.C" Version="1.0.0" />
  </ItemGroup>
  <ItemGroup Condition="'$(Configuration)|$(Platform)' == 'Debug|AnyCPU'">
    <PackageReference Include="Acme.Core" Version="2.0.0" />
  </ItemGroup>
</Project>
`

func conditionItems(a string) []string {
	return []string{
		`<PackageReference Include="Acme.A" Version="` + a + `" Condition="$([MSBuild]::IsTargetFrameworkCompatible('$(TargetFramework)', 'net8.0'))" />`,
		`<PackageReference Include="Acme.Cousin" Version="1.0.0" Condition="'$(MyFlag)' != 'true'" />`,
		`<PackageReference Include="acme.lower" Version="1.0" Condition="'$(MyFlag)' == 'true'" />`,
		`<PackageReference Include="Acme.Pre" Version="1.0.0-beta.2" Condition="'$(UsePre)' == 'yes'" />`,
		`<ProjectReference Include="../lib/lib.csproj" Condition="'$(TargetFramework)' == 'netstandard2.0'" />`,
	}
}

const locked = "    <RestoreLockedMode>true</RestoreLockedMode>\n"

const noPruning = "    <RestoreEnablePackagePruning>false</RestoreEnablePackagePruning>\n"

// aspnet is a reference to the ASP.NET Core shared framework.
const aspnet = `<FrameworkReference Include="Microsoft.AspNetCore.App" />`

// web makes a project a Microsoft.NET.Sdk.Web one.
func web(project string) string {
	project = strings.Replace(project, "  </PropertyGroup>", "    <UseAppHost>false</UseAppHost>\n  </PropertyGroup>", 1)
	return strings.Replace(project, `Sdk="Microsoft.NET.Sdk"`, `Sdk="Microsoft.NET.Sdk.Web"`, 1)
}

// system are packages the .NET shared frameworks provide, and packages
// depending on them.
var system = []fakePackage{
	pkg("Acme.Sys", "1.0.0", group(".NETStandard2.0", dep("System.Buffers", "4.5.1"), dep("Acme.Core", "1.0.0"))),
	pkg("Acme.SysRange", "1.0.0", group(".NETStandard2.0", dep("System.Memory", "[4.5.0, 5.0.0)"))),
	pkg("Acme.Ext", "1.0.0", group(".NETStandard2.0", dep("Microsoft.Extensions.Logging.Abstractions", "8.0.0"))),
	pkg("System.Buffers", "4.5.1"),
	pkg("System.Memory", "4.5.0", group(".NETStandard2.0", dep("System.Buffers", "4.5.1"))),
	pkg("Microsoft.Extensions.Logging.Abstractions", "8.0.0"),
}

// floats are packages a version floats over: stable and prerelease
// versions on two majors.
var floats = func() []fakePackage {
	var out []fakePackage
	for _, id := range []string{"Float.Minor", "Float.Major", "Float.Patch", "Float.Pre", "Float.PreLabel", "Float.PreMinor", "Float.Latest", "Float.Range", "Float.Revision"} {
		for _, v := range []string{"1.0.0", "1.2.0", "1.2.3", "1.2.3.4", "1.3.0-beta.1", "1.3.0-beta.2", "1.3.0-rc.1", "2.0.0", "2.1.0-rc.1"} {
			out = append(out, pkg(id, v))
		}
	}
	return out
}()

// floatRefs references each package of floats with its form of floating
// version, minor as given.
func floatRefs(id, minor string) []string {
	return []string{
		ref(id, minor),
		ref("Float.Major", "*"),
		ref("Float.Patch", "1.2.*"),
		ref("Float.Pre", "1.3.0-*"),
		ref("Float.PreLabel", "1.3.0-beta.*"),
		ref("Float.PreMinor", "1.*-*"),
		ref("Float.Latest", "*-*"),
		ref("Float.Range", "[1.0.*, 2.0.0)"),
		ref("Float.Revision", "1.2.3.*"),
	}
}

// oldSystem is a package on the System packages of .NET Standard 1.x.
var oldSystem = []fakePackage{
	pkg("Acme.Old", "1.0.0", group(".NETStandard1.0", dep("System.Collections", "4.3.0"), dep("System.Runtime", "4.3.0"))),
	pkg("System.Collections", "4.3.0", group(".NETStandard1.0", dep("System.Runtime", "4.3.0"))),
	pkg("System.Runtime", "4.3.0"),
}

// targetingPack10 are the .NET 10 targeting packs an SDK 11 restore
// downloads for net10.0.
var targetingPack10 = []fakePackage{pkg("Microsoft.NETCore.App.Ref", "10.0.16"), pkg("Microsoft.AspNetCore.App.Ref", "10.0.16")}

// targetingPack8 are the .NET 8 targeting packs an SDK 11 restore downloads
// for net8.0.
var targetingPack8 = []fakePackage{pkg("Microsoft.NETCore.App.Ref", "8.0.34"), pkg("Microsoft.AspNetCore.App.Ref", "8.0.34")}

func (sc lockScenario) restoreProjects() []string {
	if len(sc.restore) > 0 {
		return sc.restore
	}
	var out []string
	for name := range sc.files {
		if strings.HasSuffix(name, "proj") {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (sc lockScenario) lockFiles() []string {
	if len(sc.lockfiles) > 0 {
		return sc.lockfiles
	}
	var out []string
	for _, p := range sc.restoreProjects() {
		out = append(out, filepath.ToSlash(filepath.Join(filepath.Dir(p), "packages.lock.json")))
	}
	return out
}
