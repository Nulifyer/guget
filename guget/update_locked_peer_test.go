package main

import (
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// lockedPeerProject is a project whose box brings in inner, which allows
// react up to 18: declared by the project too, or in the lockfile alone.
func lockedPeerProject(declared bool, npmrc string) (string, map[string]string) {
	inner := ""
	if declared {
		inner = `"inner":"1.0.0",`
	}
	deps := `"dependencies":{"box":"1.0.0",` + inner + `"react":"^17.0.0"}`
	return `{"name":"web",` + deps + `}`, map[string]string{
		".npmrc": npmrc,
		"package-lock.json": `{"name":"web","lockfileVersion":3,"requires":true,"packages":{"":{"name":"web",` + deps + `},` +
			`"node_modules/box":{"version":"1.0.0","dependencies":{"inner":"1.0.0"},"peerDependencies":{"react":">=17"}},` +
			`"node_modules/inner":{"version":"1.0.0","peerDependencies":{"react":"^17.0.0 || ^18.0.0"}},` +
			`"node_modules/react":{"version":"17.0.0"}}}`,
	}
}

func lockedPeerVersions(react ...string) peerDocs {
	docs := peerDocs{
		"box":   {{"1.0.0", `"react":">=17"},"dependencies":{"inner":"1.0.0"`}},
		"inner": {{"1.0.0", `"react":"^17.0.0 || ^18.0.0"`}},
	}
	for _, version := range react {
		docs["react"] = append(docs["react"], [2]string{version, ""})
	}
	return docs
}

const strictPeerDeps = "strict-peer-deps=true\n"

// The peer range of a package only the lockfile has holds an update as that
// of a declared package does: every command answers the same, in text and as
// JSON.
func TestALockedPackageHoldsAsADeclaredOneDoes(t *testing.T) {
	const limit = "inner 1.0.0 allows react ^17.0.0 || ^18.0.0 only"
	for _, tc := range []struct {
		name  string
		react []string
		args  []string
		code  ExitCode
		wrote string
		says  string
	}{
		{"bulk", []string{"17.0.0", "18.0.0", "19.0.0"}, []string{"update"}, ExitSuccess, "^18.0.0", "react (npm) stops at 18.0.0 in web, not 19.0.0: " + limit},
		{"bulk past pins", []string{"17.0.0", "18.0.0", "19.0.0"}, []string{"update", "--include-pinned"}, ExitSuccess, "^18.0.0", limit},
		{"one", []string{"17.0.0", "18.0.0", "19.0.0"}, []string{"update", "react"}, ExitSuccess, "^18.0.0", limit},
		{"bulk with no version that fits", []string{"17.0.0", "19.0.0"}, []string{"update"}, ExitSuccess, "^17.0.0", "react (npm) left unchanged in web: " + limit},
		{"one with no version that fits", []string{"17.0.0", "19.0.0"}, []string{"update", "react"}, ExitRefused, "^17.0.0", limit},
		{"a version named", []string{"17.0.0", "18.0.0", "19.0.0"}, []string{"update", "react", "--version", "19.0.0"}, ExitSuccess, "^19.0.0", limit},
		{"listed", []string{"17.0.0", "18.0.0", "19.0.0"}, []string{"outdated"}, ExitSuccess, "^17.0.0", ""},
	} {
		for _, format := range []string{"text", "json"} {
			t.Run(tc.name+" "+format, func(t *testing.T) {
				npmRegistryWith(t, lockedPeerVersions(tc.react...))
				run := func(declared bool) string {
					root := filepath.Join(t.TempDir(), "web")
					manifest, more := lockedPeerProject(declared, strictPeerDeps)
					mustWriteFile(t, filepath.Join(root, "package.json"), manifest)
					for name, content := range more {
						mustWriteFile(t, filepath.Join(root, name), content)
					}
					args := append(tc.args, "--project", root)
					if format == "json" {
						args = append(args, "--format", "json")
					}
					code, stdout, stderr := runHermetic(t, args...)
					if code != tc.code || !strings.Contains(stdout+stderr, tc.says) {
						t.Errorf("declared %v: code %d, want %d and %q in:\n%s\n%s", declared, code, tc.code, tc.says, stdout, stderr)
					}
					if got := readFile(t, filepath.Join(root, "package.json")); !strings.Contains(got, `"react":"`+tc.wrote+`"`) {
						t.Errorf("declared %v: package.json %s, want react %s", declared, got, tc.wrote)
					}
					return strings.ReplaceAll(stdout+stderr, root, "ROOT")
				}
				locked, declared := run(false), run(true)
				if tc.name != "listed" && locked != declared {
					t.Errorf("a locked package:\n%s\na declared one:\n%s", locked, declared)
				}
			})
		}
	}
}

// Without the setting npm installs the tree, so nothing holds the update.
func TestALockedPackageHoldsNothingWhereNpmOnlyWarns(t *testing.T) {
	npmRegistryWith(t, lockedPeerVersions("17.0.0", "18.0.0", "19.0.0"))
	root := t.TempDir()
	manifest, more := lockedPeerProject(false, "")
	mustWriteFile(t, filepath.Join(root, "package.json"), manifest)
	mustWriteFile(t, filepath.Join(root, "package-lock.json"), more["package-lock.json"])
	code, _, stderr := runHermetic(t, "update", "--project", root)
	if got := readFile(t, filepath.Join(root, "package.json")); code != ExitSuccess || !strings.Contains(got, `"react":"^19.0.0"`) || strings.Contains(stderr, "stops at") {
		t.Errorf("code %d, %s\n%s", code, got, stderr)
	}
}

// u and Ctrl+U stop where the CLI does, and the row says what holds it.
func TestULeavesAPackageWhereALockedOneHoldsIt(t *testing.T) {
	for _, press := range []string{"u", "ctrl+u"} {
		t.Run(press, bubble(func(t *testing.T) {
			manifestText, more := lockedPeerProject(false, strictPeerDeps)
			m, manifest := newPeerAppWith(t, manifestText, lockedPeerVersions("17.0.0", "18.0.0", "19.0.0"), more)
			row := m.packages.rows[rowNamed(t, m, "react")]
			if detail := strings.Join(strings.Fields(text.Strip(m.renderEcoDetail(row))), " "); !strings.Contains(detail, "stops at 18.0.0 in web, not 19.0.0: inner 1.0.0 allows react ^17.0.0 || ^18.0.0 only") {
				t.Errorf("detail lacks what holds react:\n%s", detail)
			}
			if press == "u" {
				executeActionCmd(t, m, pressUOn(t, m, "react"))
			} else {
				afterSettle(m, m.HandleEvent(ctrl('u')))
				executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
			}
			if got := readFile(t, manifest); !strings.Contains(got, `"react":"^18.0.0"`) {
				t.Errorf("package.json %s\nstatus %q", got, m.ctx.StatusLine)
			}
		}))
	}
}

// A package that moves lifts the limit of one it brings in, and leaves that of
// another: the update stops where that one does, and says it is that one, not
// that react and react-dom wait for each other.
func TestAnUpdateSaysWhatHoldsItOnceAnotherPackageMoved(t *testing.T) {
	npmRegistryWith(t, peerDocs{
		"react":     {{"17.0.0", ""}, {"18.0.0", ""}, {"19.0.0", ""}},
		"react-dom": {{"17.0.0", `"react":"17.0.0"`}, {"18.0.0", `"react":"^18.0.0"`}, {"19.0.0", `"react":"^19.0.0"`}},
		"box": {{"1.0.0", `"react":">=17"},"dependencies":{"older":"1.0.0"`},
			{"2.0.0", `"react":">=17"},"dependencies":{"newer":"1.0.0"`}},
		"older": {{"1.0.0", `"react":"^17.0.0"`}},
		"newer": {{"1.0.0", `"react":"^17.0.0 || ^18.0.0"`}},
	})
	root := filepath.Join(t.TempDir(), "web")
	const deps = `"dependencies":{"box":"1.0.0","react":"^17.0.0","react-dom":"^17.0.0"}`
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"web",`+deps+`}`)
	mustWriteFile(t, filepath.Join(root, ".npmrc"), strictPeerDeps)
	mustWriteFile(t, filepath.Join(root, "package-lock.json"), `{"name":"web","lockfileVersion":3,"requires":true,"packages":{"":{"name":"web",`+deps+`},`+
		`"node_modules/box":{"version":"1.0.0","dependencies":{"older":"1.0.0"},"peerDependencies":{"react":">=17"}},`+
		`"node_modules/older":{"version":"1.0.0","peerDependencies":{"react":"^17.0.0"}},`+
		`"node_modules/react":{"version":"17.0.0"},"node_modules/react-dom":{"version":"17.0.0","peerDependencies":{"react":"17.0.0"}}}}`)
	code, _, stderr := runHermetic(t, "update", "--project", root)
	if got, want := readFile(t, filepath.Join(root, "package.json")), `{"name":"web","dependencies":{"box":"2.0.0","react":"^18.0.0","react-dom":"^18.0.0"}}`; code != ExitSuccess || got != want {
		t.Errorf("code %d, %s\nwant %s", code, got, want)
	}
	if want := "react (npm) stops at 18.0.0 in web, not 19.0.0: newer 1.0.0 allows react ^17.0.0 || ^18.0.0 only"; !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
}
