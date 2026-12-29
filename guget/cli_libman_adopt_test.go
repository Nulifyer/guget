package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/libman"
)

// adoptCDN serves jquery 3.7.1 from jsDelivr only, with hashes, and counts
// the requests that reach it.
func adoptCDN(t *testing.T, files map[string]string) (func(ecosystem.Adapter) ecosystem.Adapter, func() int) {
	t.Helper()
	var mu sync.Mutex
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked++
		mu.Unlock()
		if r.URL.Path != "/jsdelivr/v1/package/npm/jquery@3.7.1/flat" {
			http.NotFound(w, r)
			return
		}
		var list []map[string]string
		for name, content := range files {
			sum := sha256.Sum256([]byte(content))
			list = append(list, map[string]string{"name": "/" + name, "hash": base64.StdEncoding.EncodeToString(sum[:])})
		}
		json.NewEncoder(w).Encode(map[string]any{"files": list})
	}))
	t.Cleanup(srv.Close)
	wrap := func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.LibMan {
			return a
		}
		return libman.New(libman.Options{HTTP: srv.Client(), CdnjsAPI: srv.URL + "/cdnjs/", CdnjsCDN: srv.URL + "/cdnjs-cdn/",
			JsDelivrAPI: srv.URL + "/jsdelivr/", JsDelivrCDN: srv.URL + "/jsdelivr-cdn/", UnpkgURL: srv.URL + "/unpkg/"})
	}
	return wrap, func() int { mu.Lock(); defer mu.Unlock(); return asked }
}

// add naming a library copied into wwwroot/lib adds it to libman.json as
// it is, creating the file, instead of downloading it; --dry-run writes
// nothing, and a --version the files are not is refused.
func TestAddAdoptsACopiedLibrary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	resetEcosystemsAfter(t)
	cdn := map[string]string{"dist/jquery.js": "/*! jQuery v3.7.1 */\n", "LICENSE.txt": "MIT", "package.json": "{}"}
	wrap, asked := adoptCDN(t, cdn)
	useFakeManagers(t, wrap)
	root := t.TempDir()
	web := filepath.Join(root, "Web")
	for name, content := range map[string]string{
		"Web.csproj":                        `<Project Sdk="Microsoft.NET.Sdk.Web"/>`,
		"wwwroot/lib/jquery/dist/jquery.js": cdn["dist/jquery.js"],
		"wwwroot/lib/jquery/LICENSE.txt":    cdn["LICENSE.txt"],
	} {
		path := filepath.Join(web, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(content), 0o644)
	}
	manifest := filepath.Join(web, "libman.json")
	add := func(extra ...string) (ExitCode, string, string) {
		return runHermetic(t, append([]string{"add", "jquery", "--project", root, "--ecosystem", "libman", "--file", "Web/libman.json"}, extra...)...)
	}

	if code, _, stderr := add("--version", "3.6.0", "--dry-run"); code != ExitRefused || !strings.Contains(stderr, "no provider has jquery 3.6.0") {
		t.Fatalf("other version: code %d: %s", code, stderr)
	}
	if code, stdout, stderr := add("--dry-run"); code != ExitSuccess || !strings.Contains(stdout, "jquery") {
		t.Fatalf("dry run: code %d: %s %s", code, stdout, stderr)
	}
	if _, err := os.Stat(manifest); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote libman.json: %v", err)
	}
	if code, _, stderr := add(); code != ExitSuccess {
		t.Fatalf("add: code %d: %s", code, stderr)
	}
	data, _ := os.ReadFile(manifest)
	for _, want := range []string{`"defaultProvider": "jsdelivr"`, `"library": "jquery@3.7.1"`, `"destination": "wwwroot/lib/jquery"`, `"LICENSE.txt",`, `"dist/jquery.js"`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("libman.json lacks %s:\n%s", want, data)
		}
	}
	// Listing the project afterwards asks no CDN: the library is an
	// ordinary one now, and nothing vendored is left.
	before := asked()
	if code, stdout, stderr := runHermetic(t, "list", "--project", root, "--ecosystem", "libman"); code != ExitSuccess || strings.Contains(stdout, "vendored") {
		t.Fatalf("list: code %d: %s %s", code, stdout, stderr)
	}
	if asked() != before {
		t.Fatal("listing asked the CDN")
	}
}

// update of a copied library, which it cannot change, says in one line how to
// add it to libman.json, in the words of u's question. The command it names
// does that.
func TestUpdateOfACopiedLibrarySaysHowToAddIt(t *testing.T) {
	isolateNuGetUser(t)
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	cdn := map[string]string{"dist/jquery.js": "/*! jQuery v3.7.1 */\n", "package.json": "{}"}
	wrap, _ := adoptCDN(t, cdn)
	useFakeManagers(t, wrap)
	for _, tc := range []struct {
		name, content, version string
		copies                 []string
		says                   string
	}{
		{"a version shown", cdn["dist/jquery.js"], "3.7.1", []string{"Web"},
			"guget add jquery --ecosystem libman --file Web/libman.json adds jquery 3.7.1 to libman.json, and the files stay as they are"},
		{"no version shown", "unmarked", "", []string{"Web"},
			"guget add jquery --version VERSION --ecosystem libman --file Web/libman.json adds jquery to libman.json, and the files stay as they are"},
		{"two copies", cdn["dist/jquery.js"], "3.7.1", []string{"Api", "Web"},
			"guget add jquery --ecosystem libman --file Api/libman.json adds jquery 3.7.1 to libman.json, and the files stay as they are (one of 2 copies)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range tc.copies {
				mustWriteFile(t, filepath.Join(root, dir, dir+".csproj"), `<Project Sdk="Microsoft.NET.Sdk.Web"/>`)
				mustWriteFile(t, filepath.Join(root, dir, "wwwroot", "lib", "jquery", "dist", "jquery.js"), tc.content)
			}
			// Copies are listed beside another ecosystem's project.
			mustWriteFile(t, filepath.Join(root, "tool", "package.json"), packageJSON("tool", `"dependencies":{}`))
			code, _, stderr := runHermetic(t, "update", "jquery", "--project", root)
			if code != ExitRefused || !strings.Contains(stderr, tc.says) || strings.Count(strings.TrimSpace(stderr), "\n") > 0 {
				t.Fatalf("code %d, want %q: %s", code, tc.says, stderr)
			}
			if len(tc.copies) > 1 || tc.version == "" {
				return
			}
			if g := newGoldenAppWith(t, root, 200, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true}); true {
				g.m.focus = focusPackages
				g.selectPackage("jquery")
				g.press("u")
				g.settle()
				if question := g.m.confirmUpdate.question; !strings.Contains(question, "dd jquery 3.7.1 to libman.json") || !strings.Contains(question, "files stay as they are") {
					t.Errorf("u asks %q", question)
				}
			}
			_, command, _ := strings.Cut(stderr, "guget add ")
			command, _, _ = strings.Cut(command, " adds ")
			if code, _, stderr := runHermetic(t, append([]string{"add", "--project", root}, strings.Fields(command)...)...); code != ExitSuccess {
				t.Fatalf("%q: code %d: %s", command, code, stderr)
			}
			if got := readFile(t, filepath.Join(root, "Web", "libman.json")); !strings.Contains(got, "jquery@3.7.1") {
				t.Errorf("libman.json:\n%s", got)
			}
		})
	}
}
