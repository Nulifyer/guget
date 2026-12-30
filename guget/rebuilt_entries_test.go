package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Old lockfile entries that conflict with an edit are rebuilt, and add,
// update and remove say which: on stderr and in the notes of the JSON. The
// workspaces are the adapters' recorded ones, with the lockfile the tool
// wrote and the registry on localhost.

// recordedLock is a lockfile a tool wrote, from an adapter's testdata, with
// from replaced by to.
func recordedLock(t *testing.T, path, from, to string) string {
	t.Helper()
	return strings.ReplaceAll(readFile(t, filepath.Join("internal", "ecosystem", filepath.FromSlash(path))), from, to)
}

// serveFiles serves files by path; content may name the server as {{host}}.
func serveFiles(t *testing.T, files map[string]string) (url string) {
	t.Helper()
	server := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		switch {
		case r.Method == http.MethodPost:
			io.WriteString(w, `{}`)
		case !ok:
			http.NotFound(w, r)
		default:
			if strings.HasPrefix(r.URL.Path, "/simple/") {
				w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			}
			io.WriteString(w, strings.ReplaceAll(body, "{{host}}", "http://"+r.Host))
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// serveNpmReleases points npm at a registry with releases, each "name
// version" and the rest of its manifest, oldest first.
func serveNpmReleases(t *testing.T, releases ...[2]string) (url string) {
	t.Helper()
	files, versions, latest := map[string]string{}, map[string][]string{}, map[string]string{}
	for _, r := range releases {
		name, version, _ := strings.Cut(r[0], " ")
		manifest := fmt.Sprintf(`{"name":%q,"version":%q,"dist":{"tarball":"{{host}}/%s/-/%s-%s.tgz","integrity":"sha512-%s"}%s}`, name, version, name, name, version, version, r[1])
		files["/"+name+"/"+version] = manifest
		versions[name], latest[name] = append(versions[name], fmt.Sprintf("%q:%s", version, manifest)), version
	}
	for name, list := range versions {
		files["/"+name] = fmt.Sprintf(`{"name":%q,"dist-tags":{"latest":%q},"versions":{%s}}`, name, latest[name], strings.Join(list, ","))
	}
	url = serveFiles(t, files)
	t.Setenv("npm_config_registry", url+"/")
	return url
}

func staleNpm(t *testing.T, root string, _ bool) {
	url := serveNpmReleases(t,
		[2]string{"lint 8.0.0"}, [2]string{"lint 10.0.0"},
		[2]string{"a-plugin 6.0.0", `,"dependencies":{"utils":"^6.0.0"},"peerDependencies":{"lint":"^8.0.0","a-parser":"^6.0.0"}`},
		[2]string{"a-plugin 8.0.0", `,"dependencies":{"utils":"^8.0.0"},"peerDependencies":{"lint":"^8.5.0 || ^10.0.0","a-parser":"^8.0.0"}`},
		[2]string{"a-parser 6.0.0", `,"peerDependencies":{"lint":"^8.0.0"}`}, [2]string{"a-parser 8.0.0", `,"peerDependencies":{"lint":"^8.5.0 || ^10.0.0"}`},
		[2]string{"hooks 4.0.0", `,"peerDependencies":{"lint":"^8.0.0"}`}, [2]string{"hooks 7.0.0", `,"peerDependencies":{"lint":"^8.0.0 || ^10.0.0"}`},
		[2]string{"utils 6.0.0", `,"peerDependencies":{"lint":"^8.0.0"}`}, [2]string{"utils 8.0.0", `,"peerDependencies":{"lint":"^8.5.0 || ^10.0.0"}`},
		[2]string{"http 1.0.0"}, [2]string{"http 1.1.0"})
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"app","version":"1.0.0","dependencies":{"http":"^1.0.0"},"devDependencies":{"a-parser":"^6.0.0","a-plugin":"^6.0.0","hooks":"^4.0.0","lint":"^8.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "package-lock.json"), recordedLock(t, "npm/arbor/testdata/reinstall-peers-that-move-together/lock0.json", "http://registry.test", url))
}

func stalePnpm(t *testing.T, root string, _ bool) {
	url := serveNpmReleases(t,
		[2]string{"h 1.0.0", `,"dependencies":{"d":"^1.0.0"}`}, [2]string{"h 2.0.0", `,"dependencies":{"d":"^1.0.0","e":"^1.0.0"}`},
		[2]string{"d 1.0.0"}, [2]string{"d 1.1.0"}, [2]string{"e 1.0.0"},
		[2]string{"pq 1.0.0", `,"peerDependencies":{"h":"^1.0.0"}`}, [2]string{"pq 1.1.0", `,"peerDependencies":{"h":"^1.0.0 || ^2.0.0"}`},
		[2]string{"pq 2.0.0", `,"peerDependencies":{"h":"^2.0.0"}`})
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"app","version":"1.0.0","packageManager":"pnpm@11.29.1","dependencies":{"pq":"^1.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, ".npmrc"), "registry="+url+"/\n") // pnpm 11 reads no npm_config_registry
	mustWriteFile(t, filepath.Join(root, "pnpm-lock.yaml"), recordedLock(t, "npm/pnpmlock/testdata/scenarios/stale-missing-peer-moves/lock0.11.yaml", "", ""))
}

func staleDeno(t *testing.T, root string, _ bool) {
	url := serveNpmReleases(t,
		[2]string{"a 1.0.0", `,"dependencies":{"t":"^1.0.0"}`}, [2]string{"a 2.0.0", `,"dependencies":{"t":"~1.0.0"}`},
		[2]string{"o 1.0.0", `,"dependencies":{"t":"^1.0.0"}`}, [2]string{"o 2.0.0", `,"dependencies":{"t":"^1.0.0"}`},
		[2]string{"t 1.0.0"}, [2]string{"t 1.5.0"})
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"app","version":"1.0.0","private":true,"dependencies":{"a":"^1.0.0","o":"^1.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "deno.lock"), recordedLock(t, "npm/testdata/locks/deno/locked-above-what-the-update-allows/lock0", "http://registry.test", url))
}

func staleCargo(t *testing.T, root string, _ bool) {
	files := map[string]string{"/config.json": `{"dl":"{{host}}/dl","api":"{{host}}"}`}
	// d, which nothing declares, needs the c that a 1.1.0 and b 1.1.0 need.
	for _, c := range []string{"a 1.0.0 c =1.0.0", "a 1.1.0 c =1.1.0", "a 2.0.0 c =1.1.0", "b 1.0.0 c =1.0.0", "b 1.1.0 c =1.1.0", "c 1.0.0", "c 1.1.0", "d 1.0.0 c =1.1.0", "g 1.0.0"} {
		f, deps := strings.Fields(c), ""
		if len(f) > 2 {
			deps = fmt.Sprintf(`{"name":%q,"req":%q,"features":[],"optional":false,"default_features":true,"target":null,"kind":"normal"}`, f[2], f[3])
		}
		files["/"+sparsePath(f[0])] += fmt.Sprintf(`{"name":%q,"vers":%q,"deps":[%s],"cksum":"%064d","features":{},"yanked":false}`+"\n", f[0], f[1], deps, 0)
	}
	mustWriteFile(t, filepath.Join(root, ".cargo", "config.toml"), "[source.crates-io]\nreplace-with = \"fake\"\n\n[source.fake]\nregistry = \"sparse+"+serveFiles(t, files)+"/\"\n")
	mustWriteFile(t, filepath.Join(root, "Cargo.toml"), "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\na = \"1\"\nb = \"1\"\n")
	lock := recordedLock(t, "cargo/testdata/lockfiles/stale-companion-moves/lock0", "", "")
	mustWriteFile(t, filepath.Join(root, "Cargo.lock"), regexp.MustCompile(`checksum = "\w+"`).ReplaceAllString(lock, fmt.Sprintf(`checksum = "%064d"`, 0)))
}

// staleNuGet has Acme.A and Acme.B locked at 1.0.0. With stale, the project
// file was edited by hand since: Acme.B is at 1.1.0.
func staleNuGet(t *testing.T, root string, stale bool) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	files := map[string]string{"/v3/index.json": `{"version":"3.0.0","resources":[{"@id":"{{host}}/registration/","@type":"RegistrationsBaseUrl/3.6.0"},{"@id":"{{host}}/flat/","@type":"PackageBaseAddress/3.0.0"}]}`}
	var locked []string
	for _, id := range []string{"Acme.A", "Acme.B"} {
		low, items := strings.ToLower(id), []string{}
		for _, v := range []string{"1.0.0", "1.1.0"} {
			nuspec := `<?xml version="1.0" encoding="utf-8"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata><id>` + id + `</id><version>` + v + `</version><authors>acme</authors><description>a</description></metadata></package>`
			var nupkg bytes.Buffer
			w := zip.NewWriter(&nupkg)
			f, _ := w.Create(id + ".nuspec")
			io.WriteString(f, nuspec)
			w.Close()
			files["/flat/"+low+"/"+v+"/"+low+".nuspec"], files["/flat/"+low+"/"+v+"/"+low+"."+v+".nupkg"] = nuspec, nupkg.String()
			items = append(items, fmt.Sprintf(`{"catalogEntry":{"id":%q,"version":%q,"listed":true}}`, id, v))
			if v == "1.0.0" {
				sum := sha512.Sum512(nupkg.Bytes())
				locked = append(locked, fmt.Sprintf("      %q: {\n        \"type\": \"Direct\",\n        \"requested\": \"[1.0.0, )\",\n        \"resolved\": \"1.0.0\",\n        \"contentHash\": %q\n      }", id, base64.StdEncoding.EncodeToString(sum[:])))
			}
		}
		files["/flat/"+low+"/index.json"] = `{"versions":["1.0.0","1.1.0"]}`
		files["/registration/"+low+"/index.json"] = `{"count":1,"items":[{"count":2,"lower":"1.0.0","upper":"1.1.0","items":[` + strings.Join(items, ",") + `]}]}`
	}
	b := map[bool]string{false: "1.0.0", true: "1.1.0"}[stale]
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+serveFiles(t, files)+`/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`)
	mustWriteFile(t, filepath.Join(root, "App.csproj"), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile></PropertyGroup><ItemGroup><PackageReference Include="Acme.A" Version="1.0.0"/><PackageReference Include="Acme.B" Version="`+b+`"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "packages.lock.json"), restoreNewlines("{\n  \"version\": 1,\n  \"dependencies\": {\n    \"net8.0\": {\n"+strings.Join(locked, ",\n")+"\n    }\n  }\n}"))
}

// staleGradle locks alpha, the beta it needs, and gamma at 1.0. With stale,
// the script was edited by hand since: alpha is at 1.1.
func staleGradle(t *testing.T, root string, stale bool) {
	files := map[string]string{}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		versions := []string{"1.0", "1.1"}
		if name == "beta" {
			versions = append(versions, "1.2")
		}
		files["/com/ex/"+name+"/maven-metadata.xml"] = "<metadata><versioning><versions><version>" + strings.Join(versions, "</version><version>") + "</version></versions></versioning></metadata>"
		for _, v := range versions {
			deps := ""
			if name == "alpha" {
				deps = "<dependencies><dependency><groupId>com.ex</groupId><artifactId>beta</artifactId><version>" + v + "</version></dependency></dependencies>"
			}
			files["/com/ex/"+name+"/"+v+"/"+name+"-"+v+".pom"] = "<project><modelVersion>4.0.0</modelVersion><groupId>com.ex</groupId><artifactId>" + name + "</artifactId><version>" + v + "</version>" + deps + "</project>"
		}
	}
	alpha := map[bool]string{false: "1.0", true: "1.1"}[stale]
	mustWriteFile(t, filepath.Join(root, "settings.gradle"), "rootProject.name = 'demo'\n")
	mustWriteFile(t, filepath.Join(root, "gradle", "wrapper", "gradle-wrapper.properties"), "distributionUrl=https\\://services.gradle.org/distributions/gradle-9.9.4-bin.zip\n")
	mustWriteFile(t, filepath.Join(root, "build.gradle"), "plugins {\n    id 'java'\n}\n\nrepositories {\n    maven {\n        url '"+serveFiles(t, files)+"/'\n        allowInsecureProtocol = true\n    }\n}\n\ndependencyLocking {\n    lockAllConfigurations()\n}\n\ndependencies {\n    implementation 'com.ex:alpha:"+alpha+"'\n    implementation 'com.ex:gamma:1.0'\n}\n")
	mustWriteFile(t, filepath.Join(root, "gradle.lockfile"), recordedLock(t, "maven/testdata/gradlelock/behind-bumped-by-hand/9.9.4/lock0", "", ""))
}

func stalePipTools(t *testing.T, root string, _ bool) {
	files, lists, versions := map[string]string{}, map[string][]map[string]any{}, map[string][]string{}
	for _, r := range []string{"left 1.0 compa>=1", "left 2.0 compa>=2", "right 1.0 compb>=1", "right 2.0 compb>=2", "compa 1.0 compb<2", "compa 2.0 compb>=2", "compb 1.0 compa<2", "compb 2.0 compa>=2", "other 1.0"} {
		f := strings.Fields(r)
		name, version, wheel := f[0], f[1], f[0]+"-"+f[1]+"-py3-none-any.whl"
		metadata := "Metadata-Version: 2.1\nName: " + name + "\nVersion: " + version + "\n"
		if len(f) > 2 {
			metadata += "Requires-Dist: " + f[2] + "\n"
		}
		files["/files/"+wheel+".metadata"] = metadata
		versions[name] = append(versions[name], version)
		lists[name] = append(lists[name], map[string]any{"filename": wheel, "url": "{{host}}/files/" + wheel, "hashes": map[string]string{"sha256": strings.Repeat("0", 64)}, "core-metadata": true, "upload-time": "2024-01-01T00:00:00.000000Z"})
	}
	for name, list := range lists {
		page, _ := json.Marshal(map[string]any{"meta": map[string]string{"api-version": "1.1"}, "name": name, "files": list, "versions": versions[name]})
		files["/simple/"+name+"/"] = string(page)
	}
	url := serveFiles(t, files)
	t.Setenv("PIP_INDEX_URL", url+"/simple/")
	mustWriteFile(t, filepath.Join(root, "requirements.in"), "--index-url "+url+"/simple/\nleft>=1\nright>=1\n")
	lock := recordedLock(t, "pypi/testdata/lockwrite/pip-tools/pip-compile-stale-companions-of-one-edit/lock0", "", "")
	_, rest, _ := strings.Cut(lock, "--index-url ")
	recorded, _, _ := strings.Cut(rest, "\n")
	mustWriteFile(t, filepath.Join(root, "requirements.txt"), strings.Replace(lock, recorded, url+"/simple/", 1))
}

func TestCLINamesTheRebuiltLockEntries(t *testing.T) {
	for _, tc := range []struct {
		name, lockfile string
		setup          func(t *testing.T, root string, stale bool)
		stale          string // the command that rebuilds entries
		rebuilt        string
		ordinary       string // the one that rebuilds none
	}{
		{"npm update of all", "package-lock.json", staleNpm, "update --all", "a-parser, a-plugin, hooks, lint", "update http"},
		{"pnpm", "pnpm-lock.yaml", stalePnpm, "update pq --version 2.0.0", "h", "update pq --version 1.1.0"},
		{"deno", "deno.lock", staleDeno, "update a", "t", "update o"},
		{"cargo", "Cargo.lock", staleCargo, "update a --version 2.0.0", "b, c", "add g --version 1.0.0"},
		{"cargo add", "Cargo.lock", staleCargo, "add d --version 1.0.0", "a, b, c", "remove b"},
		{"nuget", "packages.lock.json", staleNuGet, "update Acme.A", "Acme.B", "update Acme.A"},
		{"gradle", "gradle.lockfile", staleGradle, "update com.ex:gamma", "com.ex:alpha, com.ex:beta", "update com.ex:gamma"},
		{"gradle remove", "gradle.lockfile", staleGradle, "remove com.ex:gamma", "com.ex:alpha, com.ex:beta", "remove com.ex:gamma"},
		{"gradle transitive", "gradle.lockfile", staleGradle, "update com.ex:beta --version 1.2", "com.ex:alpha", "update com.ex:beta --version 1.2"},
		{"pip-tools", "requirements.txt", stalePipTools, "update left --file requirements.in --version 2.0", "compa, compb", "add other --file requirements.in --version 1.0"},
	} {
		for _, stale := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/stale=%t", tc.name, stale), func(t *testing.T) {
				isolateEcosystemHome(t)
				resetEcosystemsAfter(t)
				root := t.TempDir()
				tc.setup(t, root, stale)
				command, note := tc.ordinary, ""
				if stale {
					command, note = tc.stale, tc.lockfile+": old entries removed to resolve: "+tc.rebuilt
				}
				lockfile := filepath.Join(root, tc.lockfile)
				before := readFile(t, lockfile)
				for _, dry := range []bool{true, false} {
					args := append(strings.Fields(command), "--project", root, "--format", "json")
					if dry {
						args = append(args, "--dry-run")
					}
					code, stdout, stderr := runHermetic(t, args...)
					if code != ExitSuccess {
						t.Fatalf("dry run %t: code %d: %s", dry, code, stderr)
					}
					var said, notes []string
					for _, line := range strings.Split(stderr, "\n") {
						if strings.Contains(line, "old entries") {
							said = append(said, line)
						}
					}
					for _, n := range decodePlan(t, stdout).Notes {
						if strings.Contains(n, "old entries") {
							notes = append(notes, n)
						}
					}
					var wantSaid, wantNotes []string
					if stale {
						wantSaid, wantNotes = []string{"guget: " + note}, []string{note}
					}
					if !slices.Equal(said, wantSaid) || !slices.Equal(notes, wantNotes) {
						t.Errorf("dry run %t: stderr says %q, notes %q; want %q\n%s", dry, said, notes, note, stderr)
					}
					if wrote := readFile(t, lockfile) != before; wrote == dry {
						t.Errorf("dry run %t: lockfile written: %t\n%s", dry, wrote, stderr)
					}
				}
			})
		}
	}
}

// Lockfiles of one name are told apart by their paths, whichever command
// writes them.
func TestCLINamesTheRebuiltLockfileByItsPath(t *testing.T) {
	for _, tc := range []struct {
		command, lockfile, rebuilt string
		setup                      func(t *testing.T, root string, stale bool)
		stale                      []string // of the projects one and two
	}{
		{"update Acme.A --all", "packages.lock.json", "Acme.B", staleNuGet, []string{"one", "two"}},
		{"update Acme.A --all", "packages.lock.json", "Acme.B", staleNuGet, []string{"two"}},
		{"update --all", "packages.lock.json", "Acme.B", staleNuGet, []string{"one", "two"}},
		{"remove Acme.A --all", "packages.lock.json", "Acme.B", staleNuGet, []string{"one", "two"}},
		{"update com.ex:beta --version 1.2 --all", "gradle.lockfile", "com.ex:alpha", staleGradle, []string{"one", "two"}},
	} {
		t.Run(tc.command+" "+strings.Join(tc.stale, " "), func(t *testing.T) {
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			root := t.TempDir()
			for _, project := range []string{"one", "two"} {
				tc.setup(t, filepath.Join(root, project), slices.Contains(tc.stale, project))
			}
			code, stdout, stderr := runHermetic(t, append(strings.Fields(tc.command), "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			var said, notes, want []string
			for _, line := range strings.Split(stderr, "\n") {
				if strings.Contains(line, "old entries") {
					said = append(said, strings.TrimPrefix(line, "guget: "))
				}
			}
			for _, n := range decodePlan(t, stdout).Notes {
				if strings.Contains(n, "old entries") {
					notes = append(notes, n)
				}
			}
			for _, project := range tc.stale {
				want = append(want, project+"/"+tc.lockfile+": old entries removed to resolve: "+tc.rebuilt)
			}
			slices.Sort(said)
			slices.Sort(notes)
			if !slices.Equal(said, want) || !slices.Equal(notes, want) {
				t.Errorf("stderr says %q, notes %q; want %q\n%s", said, notes, want, stderr)
			}
		})
	}
}

// The log has the line once at info level, for u and for the run of Ctrl+U,
// whose history entry lists the other notes about lockfiles.
func TestTUILogsTheRebuiltLockEntriesOnce(t *testing.T) {
	for _, tc := range []struct {
		key, project, pkg, lockfile, rebuilt string
		setup                                func(t *testing.T, root string, stale bool)
	}{
		{"u", "app", "a", "Cargo.lock", "b, c", staleCargo},
		{"ctrl+u", "All Projects", "", "package-lock.json", "a-parser, a-plugin, hooks, lint", staleNpm},
	} {
		t.Run(tc.key, func(t *testing.T) {
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			root := filepath.Join(t.TempDir(), "app")
			tc.setup(t, root, true)
			g := newGoldenApp(t, root, 160, 40)
			captureAppLog(t, g)
			g.selectProject(tc.project)
			if tc.pkg != "" {
				g.selectPackage(tc.pkg)
			}
			lockfile := filepath.Join(root, tc.lockfile)
			before := readFile(t, lockfile)
			g.press(tc.key)
			if g.m.confirmShown.active {
				g.press("y")
			}
			g.pumpUntil("the write", hangLimit, func() bool { return readFile(t, lockfile) != before && g.m.shown == nil })
			g.settle()
			line := tc.lockfile + ": old entries removed to resolve: " + tc.rebuilt
			if n := strings.Count(g.logged(), line); n != 1 || !strings.HasPrefix(firstLineWith(g.logged(), line), "[INFO] ") {
				t.Errorf("the log has %q %d times:\n%s", line, n, g.logged())
			}
		})
	}
}
