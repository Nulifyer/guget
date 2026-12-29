package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
)

// cargoInheritFiles, with itertools 0.10.0 on a loopback index, are a workspace whose members a and b, and whose root
// package when rootPackage is set, inherit itertools from
// [workspace.dependencies].
func cargoInheritFiles(t *testing.T, rootPackage bool) map[string]string {
	t.Helper()
	index := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index/config.json":
			fmt.Fprintf(w, `{"dl":"http://%s/dl","api":"http://%s"}`, r.Host, r.Host)
		case "/index/" + sparsePath("itertools"):
			fmt.Fprintf(w, `{"name":"itertools","vers":"0.10.0","deps":[],"cksum":"%064d","features":{},"yanked":false}`+"\n", 0)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(index.Close)
	member := func(name string) string {
		return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nitertools = { workspace = true }\n"
	}
	root := "[workspace]\nmembers = [\"a\", \"b\"]\n\n[workspace.dependencies]\nitertools = \"0.10.0\"\n"
	packages := []string{cargoTestPkg("a", "0.1.0", "itertools"), cargoTestPkg("b", "0.1.0", "itertools")}
	if rootPackage {
		root = member("top") + "\n" + root
	}
	packages = append(packages, cargoTestRegistryPkg("itertools", "0.10.0"))
	if rootPackage {
		packages = append(packages, cargoTestPkg("top", "0.1.0", "itertools"))
	}
	return map[string]string{".cargo/config.toml": "[source.crates-io]\nreplace-with = \"fake\"\n\n[source.fake]\nregistry = \"sparse+" + index.URL + "/index/\"\n",
		"Cargo.toml": root, "a/Cargo.toml": member("a"), "b/Cargo.toml": member("b"), "Cargo.lock": cargoTestLock(packages...)}
}

// Removing a crate from every project of a workspace takes it out of the
// members before [workspace.dependencies], which they inherit it from, so
// nothing is refused.
func TestCargoRemoveFromAWholeWorkspace(t *testing.T) {
	gone := func(t *testing.T, root string) {
		t.Helper()
		for _, file := range []string{"Cargo.toml", "a/Cargo.toml", "b/Cargo.toml", "Cargo.lock"} {
			if text := readFile(t, filepath.Join(root, filepath.FromSlash(file))); strings.Contains(text, "itertools") {
				t.Errorf("%s still has itertools:\n%s", file, text)
			}
		}
	}
	for name, rootPackage := range map[string]bool{"virtual": false, "root package": true} {
		t.Run(name, func(t *testing.T) {
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			root := writeWorkspace(t, cargoInheritFiles(t, rootPackage))
			code, stdout, stderr := runHermetic(t, "remove", "itertools", "--all", "--project", root, "--format", "json")
			doc := decodePlan(t, stdout)
			if code != ExitSuccess || doc.Status != "changed" || len(doc.Warnings) != 0 || len(doc.LockfilesBehind) != 0 {
				t.Errorf("code %d, status %q, warnings %q, lockfilesBehind %+v: %s", code, doc.Status, doc.Warnings, doc.LockfilesBehind, stderr)
			}
			gone(t, root)
		})
		t.Run(name+" d", func(t *testing.T) {
			isolateEcosystemHome(t)
			root := writeWorkspace(t, cargoInheritFiles(t, rootPackage))
			m, _, _ := newActionTestApp(t, "")
			loadShared(t, m, root)
			result := actionWriteResult(t, m.removeEcoPackage("itertools", refsNamed(m, "itertools"))())
			if result.err != nil || !strings.HasPrefix(result.summary, "✓ Removed itertools") || strings.Contains(result.summary, "not removed") {
				t.Errorf("err %v, summary %q", result.err, result.summary)
			}
			gone(t, root)
		})
	}
}

// The workspace's entry alone stays while members inherit it, and is never
// listed as removed.
func TestCargoRemoveKeepsAnEntryMembersInherit(t *testing.T) {
	const inherited = "workspace members still inherit itertools: "
	for _, c := range []struct {
		files []string
		code  ExitCode
		left  string
	}{
		{[]string{"Cargo.toml"}, ExitRefused, "a, b"},
		{[]string{"Cargo.toml", "a/Cargo.toml"}, ExitPartial, "b"},
	} {
		t.Run(strings.Join(c.files, " "), func(t *testing.T) {
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			root := writeWorkspace(t, cargoInheritFiles(t, false))
			args := []string{"remove", "itertools", "--project", root, "--format", "json"}
			for _, file := range c.files {
				args = append(args, "--file", file)
			}
			code, stdout, stderr := runHermetic(t, args...)
			if code != c.code || !strings.Contains(stderr, inherited+c.left+";") {
				t.Errorf("code %d: %s", code, stderr)
			}
			manifest := filepath.Join(root, "Cargo.toml")
			if slices.ContainsFunc(decodePlan(t, stdout).Changes, func(row nuget.PlanRow) bool { return row.Path == manifest }) {
				t.Errorf("the entry it kept is among the changes: %s", stdout)
			}
			if !strings.Contains(readFile(t, manifest), "itertools") {
				t.Error("the entry b inherits is gone")
			}
		})
	}
}
