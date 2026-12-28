//go:build integration

package cargo

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

func pickManifest(dep, req string) string {
	return "[package]\nname = \"probe\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\n" + dep + " = \"" + req + "\"\n"
}

// assessOne loads the package in dir and assesses its one dependency:
// the version guget offers for its requirement (chosen) and the latest.
func assessOne(t *testing.T, a *Adapter, dir string) (wanted, latest string) {
	t.Helper()
	projects := loadAll(t, a, dir)
	result := ecosystem.AssessAll(context.Background(), a, projects)
	r := result[0][0]
	if r.Err != "" {
		t.Fatalf("assess: %s", r.Err)
	}
	o := chosen(projects[0].Dependencies[0].EffectiveSpec, r)
	return o.Candidate, o.Latest
}

// chosen is what updates.Choose offers a requirement from scratch over an
// assessment's Versions, under the default policy: the version a new
// lockfile should lock. The floor is the requirement's own, and it is not
// treated as a pin, since cargo's resolver honours "=" too.
func chosen(spec string, r ecosystem.Assessment) updates.Offer {
	return updates.Choose(updates.Input{
		V:           Versioning{},
		Versions:    r.Versions,
		Floors:      []updates.Floor{{Spec: spec}},
		Recommended: r.Recommended,
	}, updates.CompatibleStable)
}

// TestOracleRequirements checks that the version updates.Choose picks from
// guget's assessment is the one cargo's resolver locks for the same
// requirement, for caret, tilde, wildcard, comparison, and prerelease
// requirements, with a yanked version in the way.
func TestOracleRequirements(t *testing.T) {
	o := newOracle(t, "")
	t.Logf("%s", cargoVersion(t))
	a := o.adapter()
	reqs := []string{
		"1", "^1.2", "~1.2", "1.2.*", "1.*", "*", ">=1.2, <1.3", "=1.2.0", "0.1", "0.2.1", "~0", "0",
		"<1", ">1.2", "^1.3.0-beta.1", "=2.0.0-alpha.1", ">=2.0.0-alpha.1", "1.3.0-beta.1", "~1.3.0-beta",
		"0.0.3", "^0.0", ">=1.0.0, <2.0.0-0", "1.4", "^2.0.0-alpha", ">=1.3.0-beta.1, <1.3.0", "<=1.2.5", "~1",
		"1.2.5", ">=0.2, <=1.0.0", "2.0.0-alpha.1", "3",
	}
	for _, req := range reqs {
		t.Run(req, func(t *testing.T) {
			dir := o.tree(map[string]string{"Cargo.toml": pickManifest("pick", req)})
			want := ""
			if _, err := o.cargo(dir, "generate-lockfile"); err == nil {
				want = lockedVersion(t, dir, "pick")
			}
			wanted, _ := assessOne(t, a, dir)
			if wanted != want {
				t.Errorf("pick = %q: guget wants %q, cargo locks %q", req, wanted, want)
			}
			// Matches must agree with the resolver: the newest version it
			// accepts, yanked ones aside, is the one cargo locks.
			if best := newestMatch(t, req, "pick"); best != want {
				t.Errorf("pick = %q: the newest version Matches accepts is %q, cargo locks %q", req, best, want)
			}
		})
	}
}

// TestOracleMatches checks Versioning.Matches one version at a time: cargo
// resolves "req, =V" exactly when V meets req. Only stable versions are
// asked, because "=V" with a prerelease V would itself let prereleases of
// that release in; TestOracleRequirements covers prereleases.
func TestOracleMatches(t *testing.T) {
	o := newOracle(t, "")
	v := Versioning{}
	reqs := []string{
		"1", "^1.2", "~1.2", "1.2.*", "1.*", ">=1.2, <1.3", "=1.2.0", "0.1", "0.2.1", "~0", "0",
		"<1", ">1.2", "^1.3.0-beta.1", ">=2.0.0-alpha.1", "~1.3.0-beta", "0.0.3", "^0.0", "1.2",
		"<=1.2.5", "~1", "1.2.5", ">=0.2, <=1.0.0", "^0.1.5", "~0.2.0",
	}
	checks := 0
	for _, req := range reqs {
		for _, c := range universe {
			if c.name != "pick" || c.yanked || v.Prerelease(c.version) {
				continue
			}
			want, ok := v.Matches(req, c.version)
			if !ok {
				t.Fatalf("Matches(%q, %q) cannot judge", req, c.version)
			}
			dir := o.tree(map[string]string{"Cargo.toml": pickManifest("pick", req+", ="+c.version)})
			_, err := o.cargo(dir, "generate-lockfile")
			checks++
			if (err == nil) != want {
				t.Errorf("Matches(%q, %q) = %v, but cargo resolves %q: %v", req, c.version, want, req+", ="+c.version, err == nil)
			}
		}
	}
	t.Logf("%d requirements, %d checks", len(reqs), checks)
}

// newestMatch is the newest version of crate in the oracle universe, yanked
// ones left out, that Versioning.Matches accepts for req.
func newestMatch(t *testing.T, req, crate string) string {
	t.Helper()
	v := Versioning{}
	best := ""
	for _, c := range universe {
		if c.name != crate || c.yanked {
			continue
		}
		match, ok := v.Matches(req, c.version)
		if !ok {
			t.Fatalf("Matches(%q, %q) cannot judge", req, c.version)
		}
		if match && (best == "" || Newer(c.version, best)) {
			best = c.version
		}
	}
	return best
}

// TestOracleOrdering checks guget's version order against cargo's: for each
// version, cargo's resolver picks the highest version below it, which must
// be the one guget's Compare puts just before it.
func TestOracleOrdering(t *testing.T) {
	o := newOracle(t, "")
	var versions []string
	for _, c := range universe {
		if c.name == "pre" {
			versions = append(versions, c.version)
		}
	}
	v := Versioning{}
	sort.Slice(versions, func(i, j int) bool {
		c, ok := v.Compare(versions[i], versions[j])
		if !ok {
			t.Fatalf("cannot compare %s and %s", versions[i], versions[j])
		}
		return c < 0
	})
	t.Logf("guget order: %v", versions)
	for i := 1; i < len(versions); i++ {
		req := ">=" + versions[0] + ", <" + versions[i]
		dir := o.tree(map[string]string{"Cargo.toml": pickManifest("pre", req)})
		o.mustCargo(t, dir, "generate-lockfile")
		if got := lockedVersion(t, dir, "pre"); got != versions[i-1] {
			t.Errorf("pre = %q: cargo locks %s, guget orders %s just below %s", req, got, versions[i-1], versions[i])
		}
	}
}

var addedVersion = regexp.MustCompile(`(?m)^(\S+) = "([^"]+)"$`)

// TestOracleLatest checks the version guget reports as Latest, and the one
// Search offers, against the version cargo add picks for a new dependency.
func TestOracleLatest(t *testing.T) {
	o := newOracle(t, "")
	a := o.adapter()
	for _, name := range []string{"pick", "serde", "onlypre", "yankedtop", "pre"} {
		t.Run(name, func(t *testing.T) {
			dir := o.tree(map[string]string{"Cargo.toml": "[package]\nname = \"probe\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"})
			o.mustCargo(t, dir, "add", name)
			data, _ := os.ReadFile(filepath.Join(dir, "Cargo.toml"))
			want := ""
			for _, m := range addedVersion.FindAllStringSubmatch(string(data), -1) {
				if m[1] == name {
					want = m[2]
				}
			}
			if want == "" {
				t.Fatalf("cargo add wrote:\n%s", data)
			}
			_, latest := assessOne(t, a, dir)
			if latest != want {
				t.Errorf("guget Latest = %s, cargo add picks %s", latest, want)
			}
			projects := loadAll(t, a, dir)
			reg := a.registryFor(projects[0].Dependencies[0].Source)
			versions, err := a.crate(context.Background(), reg, name)
			if err != nil {
				t.Fatal(err)
			}
			if got := latestOf(versions); got != want {
				t.Errorf("exact-name search offers %s, cargo add picks %s", got, want)
			}
			pkg, err := a.Package(context.Background(), projects[0], name)
			if err != nil {
				t.Fatal(err)
			}
			if top := newestStable(pkg.Versions); top != want {
				t.Errorf("Package's newest stable version is %s, cargo add picks %s", top, want)
			}
			info := pkg
			for _, pv := range info.Versions {
				for _, c := range universe {
					if c.name == name && c.version == pv.Version && c.yanked {
						t.Errorf("Package lists yanked %s", pv.Version)
					}
				}
			}
		})
	}
}

// newestStable is the first stable version of a newest-first list, or the
// first version when every one is a prerelease.
func newestStable(versions []ecosystem.PublishedVersion) string {
	for _, v := range versions {
		if !v.Prerelease {
			return v.Version
		}
	}
	if len(versions) > 0 {
		return versions[0].Version
	}
	return ""
}

var searchLine = regexp.MustCompile(`^(\S+) = "([^"]+)"`)

// TestOracleSearch compares guget's search with cargo search against the
// same registry, which names its web API in config.json: the same crates,
// in the same order, at the same versions.
func TestOracleSearch(t *testing.T) {
	o := newOracle(t, "")
	a := o.adapter()
	dir := o.tree(map[string]string{"Cargo.toml": pkgHeader})
	project := loadAll(t, a, dir)[0]
	for _, q := range []string{"ra", "pre", "log", "nothing-matches"} {
		t.Run(q, func(t *testing.T) {
			// cargo search refuses a replaced crates.io, so name the
			// replacement registry; guget searches it on its own.
			out, err := o.cargo(dir, "search", "--registry", "fake", q, "--limit", "3")
			if err != nil {
				t.Fatalf("cargo search: %v\n%s", err, out)
			}
			var want []string
			for _, line := range splitLines(out) {
				if m := searchLine.FindStringSubmatch(line); m != nil {
					want = append(want, m[1]+"@"+m[2])
				}
			}
			if len(want) == 0 && q != "nothing-matches" {
				t.Fatalf("cargo search found nothing:\n%s", out)
			}
			results, err := a.Search(context.Background(), project, q, 3)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range results {
				got = append(got, r.Name+"@"+r.Latest)
			}
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("guget found %v, cargo search %v", got, want)
			}
		})
	}
}

// TestOracleUpdateTarget moves requirements to u's target, which with no
// rust-version in the way is the latest stable version updates.Choose
// offers, past the requirement if need be; refreshes Cargo.lock with
// refreshCommands; and checks cargo then accepts the lockfile in --locked
// mode with that version locked.
func TestOracleUpdateTarget(t *testing.T) {
	o := newOracle(t, "")
	a := o.adapter()
	for _, req := range []string{"0.1", "~1.2", "=1.0.0", ">=0.2", "^0.0.3"} {
		t.Run(req, func(t *testing.T) {
			dir := o.tree(map[string]string{"Cargo.toml": pickManifest("pick", req) + "log = \"0.4\"\n"})
			o.mustCargo(t, dir, "generate-lockfile")
			projects := loadAll(t, a, dir)
			result := ecosystem.AssessAll(context.Background(), a, projects)
			inRange := chosen(projects[0].Dependencies[0].EffectiveSpec, result[0][0])
			latest := inRange.Latest
			dep := projects[0].Dependencies[0]
			u := updates.Choose(updates.Input{V: Versioning{}, Versions: result[0][0].Versions, Floors: []updates.Floor{{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned, Held: dep.Held}},
				PastSpec: a.Info().UpdatePastSpec}, updates.CompatibleStable)
			// A requirement narrowed on purpose ("~1.2") holds u inside it,
			// where cargo update moves; the latest stable version is past it.
			want := latest
			if dep.Held {
				want = inRange.Candidate
			}
			if dep.Held != (req == "~1.2") || u.Candidate != want {
				t.Fatalf("held %v: u's target %q, want %q (a's %q)", dep.Held, u.Candidate, want, latest)
			}
			update, err := a.UpdateVersion(context.Background(), nil, projects[0], 0, latest)
			if err != nil {
				t.Fatal(err)
			}
			logBefore := lockedVersion(t, dir, "log")
			if len(update.Commands) > 0 {
				// Inside the requirement: cargo's own move, in the lockfile.
				runMove(t, o, dir, update)
			} else {
				change, err := manifestChange(update, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(change.Path, change.After, 0o644); err != nil {
					t.Fatal(err)
				}
				runRefresh(t, o, a, dir, filepath.Join(dir, "Cargo.toml"))
			}
			if got := lockedVersion(t, dir, "pick"); got != latest {
				t.Errorf("after refresh pick is locked at %s, want %s", got, latest)
			}
			if got := lockedVersion(t, dir, "log"); got != logBefore {
				t.Errorf("refresh moved log from %s to %s", logBefore, got)
			}
		})
	}
}

// A version inside the requirement is cargo update --precise's move: the
// lockfile reaches exactly that version, below the newest the requirement
// allows, the manifest keeps every byte, and no other crate moves.
func TestOracleLockfileMove(t *testing.T) {
	o := newOracle(t, "")
	a := o.adapter()
	dir := o.tree(map[string]string{"Cargo.toml": pickManifest("pick", "1.2") + "log = \"0.4\"\n"})
	o.mustCargo(t, dir, "generate-lockfile")
	o.mustCargo(t, dir, "update", "-p", "pick", "--precise", "1.2.0")
	o.mustCargo(t, dir, "update", "-p", "log", "--precise", "0.4.20")
	manifest := filepath.Join(dir, "Cargo.toml")
	before, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	projects := loadAll(t, a, dir)
	update, err := a.UpdateVersion(context.Background(), nil, projects[0], 0, "1.2.5")
	if err != nil {
		t.Fatal(err)
	}
	if len(update.Changes) != 0 || len(update.Commands) == 0 {
		t.Fatalf("update = %d edits, %v; want cargo's lockfile move", len(update.Changes), update.Commands)
	}
	runMove(t, o, dir, update)
	if got := lockedVersion(t, dir, "pick"); got != "1.2.5" {
		t.Errorf("pick is locked at %s, want 1.2.5 (1.3.0 is newer and allowed)", got)
	}
	if got := lockedVersion(t, dir, "log"); got != "0.4.20" {
		t.Errorf("the move took log from 0.4.20 to %s", got)
	}
	if after, _ := os.ReadFile(manifest); string(after) != string(before) {
		t.Errorf("the move changed Cargo.toml:\n%s", after)
	}

	// Past the requirement it is a manifest edit.
	update, err = a.UpdateVersion(context.Background(), nil, loadAll(t, a, dir)[0], 0, "2.0.0-alpha.2")
	if err != nil {
		t.Fatal(err)
	}
	if len(update.Commands) != 0 || len(update.Changes) != 1 {
		t.Errorf("past the requirement: %d edits, %v; want one edit", len(update.Changes), update.Commands)
	}
}

// runMove runs an update's lockfile commands with the oracle's cargo, then
// checks cargo accepts the lockfile with --locked.
func runMove(t *testing.T, o *oracle, dir string, update ecosystem.Update) {
	t.Helper()
	for _, c := range update.Commands {
		if c.Argv[0] != "cargo" {
			t.Fatalf("command %v is not cargo's", c.Argv)
		}
		o.mustCargo(t, c.Dir, c.Argv[1:]...)
	}
	o.mustCargo(t, dir, "metadata", "--locked", "--format-version", "1")
}

// runRefresh runs the adapter's refreshCommands for the project at
// manifest, then checks cargo accepts the lockfile with --locked.
func runRefresh(t *testing.T, o *oracle, a *Adapter, dir, manifest string) {
	t.Helper()
	project := projectAt(t, loadAll(t, a, dir), manifest)
	commands, ok := a.refreshCommands(project, nil)
	if !ok {
		t.Fatal("no refresh commands")
	}
	for _, c := range commands {
		o.mustCargoEnv(t, append(append([]string(nil), c.Env...), c.ShownEnv...), c.Dir, c.Argv[1:]...)
	}
	o.mustCargo(t, filepath.Dir(project.Lockfile), "metadata", "--locked", "--format-version", "1")
}
