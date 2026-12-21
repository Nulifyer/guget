package nuget

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// installSDKs makes a dotnet with the SDK versions given, and returns its
// folder.
func installSDKs(t *testing.T, versions ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, v := range versions {
		dir := filepath.Join(root, "sdk", v)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "dotnet.dll"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved := dotnetRoot
	dotnetRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { dotnetRoot = saved })
	return root
}

// The SDK picked is the one the dotnet host rolls forward to.
func TestPruneSDK(t *testing.T) {
	installed := []string{"8.0.100", "8.0.204", "8.0.311", "10.0.100", "10.0.104", "10.0.200-preview.1", "10.0.300", "11.0.101", "12.0.100-preview.2"}
	for _, c := range []struct {
		name, global, want string
	}{
		{"no global.json", "", "12.0.100-preview.2"},
		{"no version", `{"sdk": {"allowPrerelease": false}}`, "11.0.101"},
		{"patch", `{"sdk": {"version": "10.0.100"}}`, "10.0.100"},
		{"patch missing", `{"sdk": {"version": "10.0.101"}}`, "10.0.104"},
		{"latestPatch", `{"sdk": {"version": "10.0.100", "rollForward": "latestPatch"}}`, "10.0.104"},
		{"feature", `{"sdk": {"version": "8.0.205", "rollForward": "feature"}}`, "8.0.311"},
		{"latestFeature", `{"sdk": {"version": "10.0.100", "rollForward": "latestFeature"}}`, "10.0.300"},
		{"latestFeature release", `{"sdk": {"version": "10.0.100", "rollForward": "latestFeature", "allowPrerelease": false}}`, "10.0.300"},
		{"minor", `{"sdk": {"version": "9.0.100", "rollForward": "minor"}}`, ""},
		{"major", `{"sdk": {"version": "9.0.100", "rollForward": "major"}}`, "10.0.104"},
		{"latestMajor", `{"sdk": {"version": "9.0.100", "rollForward": "latestMajor", "allowPrerelease": false}}`, "11.0.101"},
		{"disable", `{"sdk": {"version": "10.0.101", "rollForward": "disable"}}`, ""},
		{"comments", "{\n  // the SDK\n  \"sdk\": { /* pinned */ \"version\": \"8.0.204\" }\n}", "8.0.204"},
	} {
		t.Run(c.name, func(t *testing.T) {
			installSDKs(t, installed...)
			dir := t.TempDir()
			if c.global != "" {
				if err := os.WriteFile(filepath.Join(dir, "global.json"), []byte(c.global), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			project := filepath.Join(dir, "src", "app")
			if err := os.MkdirAll(project, 0o755); err != nil {
				t.Fatal(err)
			}
			sdk, why := pruneSDK(project)
			if c.want == "" {
				if why == "" {
					t.Fatalf("picked %s, want none", sdk.name)
				}
				return
			}
			if why != "" || sdk.name != c.want {
				t.Fatalf("pruneSDK = %v, %q; want %s", sdk, why, c.want)
			}
		})
	}
}

func TestPackagesToPrune(t *testing.T) {
	root := installSDKs(t, "11.0.101")
	write := func(rel, body string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("sdk/11.0.101/PrunePackageData/10.0/Microsoft.NETCore.App/PackageOverrides.txt", "\ufeffSystem.Buffers|5.0.0\r\nSystem.Text.Json|10.0.0\r\nbad line\r\n")
	write("sdk/11.0.101/PrunePackageData/10.0/Microsoft.AspNetCore.App/PackageOverrides.txt", "System.Text.Json|10.0.2\nMicrosoft.Extensions.Pre|10.0.0-rc.1\n")
	write("packs/Microsoft.NETCore.App.Ref/11.0.0/data/PackageOverrides.txt", "System.Buffers|4.0.0\n")
	write("packs/Microsoft.NETCore.App.Ref/11.0.1/data/PackageOverrides.txt", "System.Buffers|5.0.0\n")
	write("packs/Microsoft.NETCore.App.Ref/11.0.2/PackageOverrides.txt", "System.Buffers|6.0.0\n")
	sdk, why := pruneSDK(root)
	if why != "" {
		t.Fatal(why)
	}
	got, why := sdk.packagesToPrune(framework.ParseTargetFramework("net10.0"), []string{"Microsoft.NETCore.App", "Microsoft.AspNetCore.App"})
	if why != "" {
		t.Fatal(why)
	}
	want := map[string]string{"system.buffers": "5.0.32767", "system.text.json": "10.0.32767", "microsoft.extensions.pre": "10.0.0-rc.1"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for id, v := range want {
		if got[id].Normalized() != v {
			t.Errorf("%s = %s, want %s", id, got[id].Normalized(), v)
		}
	}
	got, why = sdk.packagesToPrune(framework.ParseTargetFramework("net11.0"), []string{"Microsoft.NETCore.App"})
	if why != "" || got["system.buffers"].Normalized() != "5.0.32767" {
		t.Fatalf("net11.0 from the targeting pack = %v, %q", got, why)
	}
	if _, why := sdk.packagesToPrune(framework.ParseTargetFramework("net11.0"), []string{"Microsoft.AspNetCore.App"}); why != "no pruning data for Microsoft.AspNetCore.App in .NET SDK 11.0.101" {
		t.Errorf("missing data: %q", why)
	}
	if _, why := sdk.packagesToPrune(framework.ParseTargetFramework("net12.0"), []string{"Microsoft.NETCore.App"}); why != ".NET SDK 11.0.101 does not target net12.0" {
		t.Errorf("newer framework: %q", why)
	}
	if _, why := sdk.packagesToPrune(framework.ParseTargetFramework("net8.0"), []string{"Microsoft.NETCore.App"}); why != "its data is built into the .NET SDK" {
		t.Errorf("older framework: %q", why)
	}
}

// TestRestoredPrune serves the pruning data in project.assets.json only
// where restore wrote it with the SDK restore uses now, for the same
// project and shared frameworks.
func TestRestoredPrune(t *testing.T) {
	assets, err := os.ReadFile(filepath.Join("testdata", "lockwrite", "pruning-assets-net8", "lib.assets0.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, from, to string
		refs           []string
		want           bool
	}{
		{name: "same", refs: []string{"Microsoft.NETCore.App"}, want: true},
		{name: "other sdk", from: "sdk/11.0.101/", to: "sdk/11.0.100/", refs: []string{"Microsoft.NETCore.App"}},
		{name: "other project", from: "/w/lib/lib.csproj", to: "/w/lib/other.csproj", refs: []string{"Microsoft.NETCore.App"}},
		{name: "other frameworks", refs: []string{"Microsoft.NETCore.App", "Microsoft.AspNetCore.App"}},
		{name: "not recorded", from: `"packagesToPrune"`, to: `"other"`, refs: []string{"Microsoft.NETCore.App"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "lib", "lib.csproj")
			data := string(assets)
			if c.from != "" {
				data = strings.ReplaceAll(data, c.from, c.to)
			}
			for name, body := range map[string]string{path: "<Project Sdk=\"Microsoft.NET.Sdk\"><PropertyGroup><TargetFrameworks>net8.0;net11.0</TargetFrameworks></PropertyGroup></Project>", filepath.Join(dir, "lib", "obj", "project.assets.json"): data} {
				if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			ev := &lockEvaluator{read: os.ReadFile, cache: msbuild.NewParseCache(), projects: map[string]*lockProject{}, dir: dir}
			p, why, err := ev.project(path)
			if err != nil || why != "" {
				t.Fatal(why, err)
			}
			prune, ok := restoredPrune(p, 0, &dotnetSDK{name: "11.0.101"}, c.refs)
			if ok != c.want {
				t.Fatalf("restoredPrune ok = %v; want %v", ok, c.want)
			}
			if ok && prune["system.buffers"].Major != 4 {
				t.Errorf("System.Buffers = %v", prune["system.buffers"])
			}
		})
	}
}
