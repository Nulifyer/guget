package main

import (
	"path/filepath"
	"strings"
	"testing"

	text "github.com/nulifyer/guget/internal/ui/text"
)

// withUnlisted is a feed package whose newest version, and one between, are
// unlisted.
func withUnlisted(id string, versions ...string) goldenFeedPackage {
	p := testFeedPackage(id, versions...)
	for i, v := range p.versions {
		if bare, ok := strings.CutSuffix(v.version, "!"); ok {
			p.versions[i].version, p.versions[i].unlisted = bare, true
		}
	}
	return p
}

// An unlisted NuGet version is there to be named, and nothing chooses it:
// not add without --version, update, u, or the picker's default.
func TestNothingChoosesAnUnlistedVersion(t *testing.T) {
	feed := []goldenFeedPackage{withUnlisted("A", "1.0.0", "1.5.0", "2.0.0!"), withUnlisted("New", "1.0.0", "1.5.0", "2.0.0!"), withUnlisted("Pre", "1.0.0-beta", "2.0.0-beta!"), withUnlisted("Gone", "1.0.0!", "2.0.0!")}
	files := map[string]string{"app/app.csproj": netProject("A", "1.0.0")}
	for _, target := range []string{"compatible-stable", "compatible", "stable"} {
		root := linkedCLIRoot(t, files, feed)
		for _, args := range [][]string{{"add", "New"}, {"update", "A"}} {
			code, _, stderr := runHermetic(t, append(args, "--update-target", target, "--file", "app/app.csproj", "--project", root)...)
			if written := readFile(t, filepath.Join(root, "app", "app.csproj")); code != ExitSuccess || !strings.Contains(written, `"`+args[1]+`" Version="1.5.0"`) {
				t.Errorf("%v under %s: code %d: %s\n%s", args, target, code, stderr, written)
			}
		}
		if code, _, stderr := runHermetic(t, "add", "Gone", "--update-target", target, "--file", "app/app.csproj", "--project", root); code != ExitRefused {
			t.Errorf("add of a package with unlisted versions only: code %d: %s", code, stderr)
		}
	}

	m, _, _ := newActionTestAppFiles(t, files, feed)
	m.selectPackageByName("A")
	if to := selectedRow(m).eco.Update; to != "1.5.0" {
		t.Errorf("u offers %q", to)
	}
	for id, want := range map[string]string{"New": "1.5.0", "Pre": "1.0.0-beta", "Gone": ""} {
		info, _, err := packageForAdd(t.Context(), newAddRequest(id, "", m.eco.projects[:1]), m.eco.projects)
		if err != nil {
			t.Fatal(err)
		}
		picker := newEcoVersionPicker(m, info, m.eco.projects[0])
		picker.addMode = true
		got := ""
		if at := picker.defaultCursor(); at >= 0 {
			got = info.Versions[at].Version
		}
		if got != want {
			t.Errorf("the add picker starts at %q of %s, want %q", got, id, want)
		}
		picker.cursor = picker.defaultCursor()
		if want == "" && picker.choose(scopeSelected) != nil {
			t.Errorf("enter adds a version of %s", id)
		}
	}
}

// The version picker lists an unlisted version, marked as a yanked one is.
func TestPickerMarksAnUnlistedVersion(t *testing.T) {
	m, _, _ := newActionTestAppFiles(t, map[string]string{"app/app.csproj": netProject("A", "1.0.0")}, []goldenFeedPackage{withUnlisted("A", "1.0.0", "1.5.0", "2.0.0!")})
	m.selectPackageByName("A")
	info, err := packageFrom(t.Context(), m.eco.projects[0], "", "A")
	if err != nil {
		t.Fatal(err)
	}
	executeActionCmd(t, m, m.openEcoVersionPicker(selectedRow(m), info))
	if got := info.Versions[m.ecoPicker.cursor].Version; got != "1.5.0" {
		t.Errorf("the picker starts at %s", got)
	}
	marked := ""
	for _, line := range strings.Split(text.Strip(m.ecoPicker.Render()), "\n") {
		if strings.Contains(line, " ~") && strings.Contains(line, ".0") {
			marked += strings.Join(strings.Fields(strings.Trim(line, "│┃ ")), " ")
		}
	}
	if !strings.HasPrefix(marked, "2.0.0 ~") || strings.Contains(marked, "1.") {
		t.Errorf("marked %q\n%s", marked, text.Strip(m.ecoPicker.Render()))
	}
}
