package main

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// u, U and v are given the same workspace as update PACKAGE, and should ask
// about the same packages and leave every declaration at the same version.

// singleCase is a workspace in which both paths update one package. Its
// moves are what u writes once the question is answered with yes.
type singleCase struct {
	bulkCase
	// pkg is the package, and all presses U instead of u.
	pkg string
	all bool
	// version is picked with v, and written with --version.
	version string
	// named are the manifests the command names with --file, for a row of
	// several projects; without them it names file, or none.
	named []string
	// pinned: the question names a pin or a hold, which update moves only
	// with --include-pinned.
	pinned bool
	// flagged are the moves of update PACKAGE --include-pinned where a hold is
	// in scope that nothing asks about: without it the flag changes nothing.
	flagged []string
	// failed: a source did not answer, which the key asks about. The command
	// does too on a terminal; here it writes, warns and exits 7.
	failed bool
	// asks are the other declarations the question lists, sorted, as "name
	// version".
	asks []string
	// says is in what both say.
	says string
}

// singleOutcome is what one of the two did.
type singleOutcome struct {
	moves, asks    []string
	pinned, failed bool
	said           string
}

// pressed is what u, U or v does in tc's workspace.
func (tc singleCase) pressed(t *testing.T) singleOutcome {
	t.Helper()
	root := tc.write(t)
	before := declaredIn(t, root)
	g := newGoldenAppWith(t, root, 200, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true, UpdateTarget: tc.policy})
	captureAppLog(t, g)
	if tc.file == "" {
		g.selectProject("All Projects")
	} else {
		selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(tc.file)))
	}
	g.m.focus = focusPackages
	g.selectPackage(tc.pkg)
	scope, key := scopeSelected, 'u'
	if tc.all {
		scope, key = scopeAll, 'U'
	}
	if tc.version != "" {
		g.run(g.m.applyEcoVersion(selectedRow(g.m), tc.version, scope))
	} else {
		g.handle(ui.KeyPress(ui.Key{Code: key, Text: string(key)}))
	}
	g.settle()
	var out singleOutcome
	if g.m.confirmUpdate.active && g.m.confirmUpdate.question != "" {
		out.failed = true
		g.handle(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
		g.settle()
	}
	if g.m.confirmUpdate.active {
		for _, pin := range g.m.confirmUpdate.pins {
			out.pinned = out.pinned || !pin.loose
			if pin.needed != "" {
				out.asks = append(out.asks, pin.needed+" "+strings.TrimLeft(pin.to, "~=^"))
			}
		}
		g.handle(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
		g.settle()
		if g.m.confirmUpdate.active {
			t.Errorf("a second question: %+v", g.m.confirmUpdate.pins)
		}
	}
	var waiting []string
	for _, move := range g.m.eco.moves {
		waiting = append(waiting, move.name+" "+move.version)
	}
	slices.Sort(out.asks)
	out.asks = slices.Compact(out.asks)
	out.moves = movedIn(t, root, before, waiting)
	out.said = strings.ReplaceAll(g.m.ctx.StatusLine+"\n"+g.logged(), root, "")
	return out
}

// commanded is what update PACKAGE does in tc's workspace. Without the flags
// that answer its question it lists the same packages and pins and writes
// nothing, its dry run plans what the run writes, and --include-pinned, where
// nothing is asked about a pin and no hold is in scope, changes nothing.
func (tc singleCase) commanded(t *testing.T) singleOutcome {
	t.Helper()
	root := tc.write(t)
	before := declaredIn(t, root)
	args := []string{"update", tc.pkg, "--project", root, "--format", "json"}
	named := tc.named
	if len(named) == 0 && tc.file != "" && !tc.all {
		named = []string{tc.file}
	}
	for _, file := range named {
		args = append(args, "--file", file)
	}
	if len(named) == 0 {
		args = append(args, "--all")
	}
	if tc.policy != "" {
		args = append(args, "--update-target", tc.policy)
	}
	if tc.version != "" {
		args = append(args, "--version", tc.version)
	}
	var out singleOutcome
	code, refused, _ := runHermetic(t, args...)
	if doc := decodePlan(t, refused); len(doc.AlsoUpdates) > 0 {
		for _, row := range doc.AlsoUpdates {
			out.pinned = out.pinned || row.Pinned
			if row.Package != tc.pkg {
				out.asks = append(out.asks, row.Package+" "+row.To)
			}
		}
		if code != ExitRefused || doc.Error == nil {
			t.Fatalf("exit %d with the question open", code)
		}
		if moved := movedIn(t, root, before, nil); len(moved) > 0 {
			t.Errorf("the question's refusal wrote %q", moved)
		}
		for _, flag := range []string{"--include-needed", "--include-pinned"} {
			if strings.Contains(*doc.Error, flag) {
				args = append(args, flag)
			}
		}
	} else {
		root = tc.write(t)
		args[slices.Index(args, "--project")+1] = root
	}
	_, planned, _ := runHermetic(t, append(slices.Clone(args), "--dry-run")...)
	if tc.flagged != nil {
		past := tc.write(t)
		with := append(slices.Clone(args), "--include-pinned", "--include-needed")
		with[slices.Index(with, "--project")+1] = past
		_, _, stderr := runHermetic(t, with...)
		if got := movedIn(t, past, before, nil); !slices.Equal(got, tc.flagged) {
			t.Errorf("--include-pinned moved %q, want %q\n%s", got, tc.flagged, stderr)
		}
	} else if !slices.Contains(args, "--include-pinned") {
		_, answered, _ := runHermetic(t, append(slices.Clone(args), "--dry-run", "--include-pinned")...)
		if plan, flagged := decodePlan(t, planned), decodePlan(t, answered); planSummary(plan) != planSummary(flagged) {
			t.Errorf("--include-pinned plans %s, without it %s", planSummary(flagged), planSummary(plan))
		}
	}
	code, written, stderr := runHermetic(t, args...)
	out.failed = code == ExitPartial
	doc := decodePlan(t, written)
	if plan := decodePlan(t, planned); planSummary(plan) != planSummary(doc) {
		t.Errorf("the dry run planned %s, the run wrote %s", planSummary(plan), planSummary(doc))
	}
	var waiting []string
	for _, row := range doc.LockfilesBehind {
		for _, move := range row.PendingMoves {
			waiting = append(waiting, move.Package+" "+move.Version)
		}
	}
	slices.Sort(out.asks)
	out.asks = slices.Compact(out.asks)
	out.moves = movedIn(t, root, before, waiting)
	out.said = stderr
	if doc.Error != nil {
		out.said += *doc.Error
	}
	out.said = strings.ReplaceAll(out.said, root, "")
	return out
}

const cargoOfTwo = "[workspace]\nmembers = [\"one\", \"two\"]\n\n[workspace.dependencies]\na = \"1.0.0\"\n"

var (
	sharedInOne = map[string]string{"one/pom.xml": pom("<shared>1.0.0</shared>", "a ${shared}", "b ${shared}")}
	sharedInTwo = map[string]string{"pom.xml": parentPOM, "one/pom.xml": childPOM("one", "a ${shared}"), "two/pom.xml": childPOM("two", "b ${shared}")}
	sameInTwo   = map[string]string{"pom.xml": parentPOM, "one/pom.xml": childPOM("one", "a ${shared}"), "two/pom.xml": childPOM("two", "a ${shared}")}
	lackNewest  = map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.1.0", "1.0.0"), "g:b": listing("1.3.0", "1.1.0", "1.0.0")}
	noneShared  = map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0"), "g:b": listing("1.3.0", "1.0.0")}
	twoIsOlder  = map[string]ecosystem.Assessment{"one g:a": listing("1.2.0", "1.1.0", "1.0.0"), "two g:a": listing("1.2.0!", "1.1.0", "1.0.0")}
	crateOlder  = map[string]ecosystem.Assessment{"two a": listing("3.0.0!", "2.0.0", "1.0.0"), "a": listing("3.0.0", "2.0.0", "1.0.0")}

	cargoWorkspace = map[string]string{"Cargo.toml": cargoOfTwo, "one/Cargo.toml": crate("one", `a = { workspace = true }`), "two/Cargo.toml": crate("two", `a = { workspace = true }`)}
	cargoTwo       = map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)}

	cargoWorkspaceB = map[string]string{"Cargo.toml": cargoOfTwo, "one/Cargo.toml": crate("one", `a = { workspace = true }`, `b = "1.0.0"`), "two/Cargo.toml": crate("two", `a = { workspace = true }`)}
	twoFails        = map[string]ecosystem.Assessment{"two a": {Err: "a: connection refused"}, "a": listing("2.0.0", "1.0.0"), "b": listing("2.0.0", "1.0.0")}

	goneCatalog = map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  x: ^1.0.0\n",
		"a/package.json": packageJSON("a", `"dependencies":{"x":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"x":"catalog:","gone":"^1.0.0"}`)}
	goneVersions = peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}}}

	nodeCatalog = map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  x: ^1.0.0\n",
		"a/package.json": packageJSON("a", `"dependencies":{"x":"catalog:"}`), "b/package.json": packageJSON("b", node18+`"dependencies":{"x":"catalog:"}`)}
	nodeVersions = peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}, {"3.0.0", needsNode22}}}
	hostCatalog  = map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  host: ^1.0.0\n",
		"a/package.json": packageJSON("a", `"dependencies":{"host":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"host":"catalog:","plugin":"^1.0.0"}`)}
	hostCapped     = peerDocs{"host": {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}}}
	hostInWeb      = map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`)}
	hostHeldCapped = peerDocs{"host": {{"1.0.0", ""}, {"1.0.3", ""}, {"1.0.5", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"<1.0.5"`}}}
	pluginCatalog  = map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  plugin: ^1.0.0\n",
		"a/package.json": packageJSON("a", `"dependencies":{"plugin":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"plugin":"catalog:","host":"^1.0.0"}`)}
	pluginNeeds = peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", ""}, {"1.5.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}}
	peers       = peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}}
	peersHeld   = peerDocs{"host": {{"1.0.0", ""}, {"1.0.5", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}}

	pinInOne       = cratesOf("=1.0.0", "1.0.0")
	oneSourceFails = map[string]ecosystem.Assessment{"a": unanswered(listing("2.0.0", "1.0.0"))}

	includedFile = map[string]string{"one/requirements.txt": "-r ../base/requirements.txt\nb==1.0\n", "two/requirements.txt": "-r ../base/requirements.txt\n", "base/requirements.txt": "a==1.0\n"}
)

var singleCases = []singleCase{
	// Sections of one project.
	{pkg: "a", flagged: []string{"one a ^2.0.0", "one a ~2.0.0"}, bulkCase: bulkCase{name: "npm package in two sections, one held", file: "one/package.json",
		files: map[string]string{"one/package.json": packageJSON("one", `"dependencies":{"a":"^1.0.0"},"devDependencies":{"a":"~1.0.0"}`)},
		npm:   peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"one a ^2.0.0"}}},
	{pkg: "a", version: "2.0.0", pinned: true, bulkCase: bulkCase{name: "v on an npm package in two sections, one held", file: "one/package.json",
		files: map[string]string{"one/package.json": packageJSON("one", `"dependencies":{"a":"^1.0.0"},"devDependencies":{"a":"~1.0.0"}`)},
		npm:   peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"one a ^2.0.0", "one a ~2.0.0"}}},
	{pkg: "a", flagged: []string{"one a 2.0.0", "one a ^2.0.0"}, bulkCase: bulkCase{name: "npm package that is a peer and a dev dependency", file: "one/package.json",
		files: map[string]string{"one/package.json": packageJSON("one", `"devDependencies":{"a":"1.0.0"},"peerDependencies":{"a":"^1.0.0"}`)},
		npm:   peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"one a 2.0.0"}}},
	// Definitions packages share.
	{pkg: "g:a", asks: []string{"g:b 1.1.0"},
		bulkCase: bulkCase{name: "Maven property, one lacks the newest", files: sharedInOne, answers: lackNewest,
			moves: []string{"one g:a 1.1.0", "one g:b 1.1.0"}}},
	{pkg: "g:a", says: "g:b",
		bulkCase: bulkCase{name: "Maven property, nothing newer in common", files: sharedInOne, answers: noneShared}},
	{pkg: "g:a", says: "g:b",
		bulkCase: bulkCase{name: "Maven property, one without an answer", files: sharedInOne, answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0")}}},
	{pkg: "g:a", asks: []string{"g:b 1.1.0"},
		bulkCase: bulkCase{name: "Maven property of another project, all projects", files: sharedInTwo, answers: lackNewest,
			moves: []string{"one g:a 1.1.0", "two g:b 1.1.0"}}},
	{pkg: "g:a", asks: []string{"g:b 1.1.0"},
		bulkCase: bulkCase{name: "Maven property in one project, the package alone in another", answers: lackNewest,
			files: map[string]string{"one/pom.xml": sharedInOne["one/pom.xml"], "two/pom.xml": pom("", "a 1.0.0")},
			moves: []string{"one g:a 1.1.0", "one g:b 1.1.0", "two g:a 1.2.0"}}},
	{pkg: "g:a", says: "g:b",
		bulkCase: bulkCase{name: "Maven property with nothing newer in one project, the package alone in another", answers: noneShared,
			files: map[string]string{"one/pom.xml": sharedInOne["one/pom.xml"], "two/pom.xml": pom("", "a 1.0.0")},
			moves: []string{"two g:a 1.2.0"}}},
	{pkg: "g:a", version: "1.2.0", says: "g:b has no 1.2.0",
		bulkCase: bulkCase{name: "v on a Maven property one package lacks", files: sharedInOne, answers: lackNewest,
			moves: []string{"one g:a 1.2.0", "one g:b 1.2.0"}}},
	{pkg: "g:a", version: "1.1.0",
		bulkCase: bulkCase{name: "v on a Maven property all have", files: sharedInOne, answers: lackNewest,
			moves: []string{"one g:a 1.1.0", "one g:b 1.1.0"}}},

	// Entries several projects use.
	{pkg: "g:a",
		bulkCase: bulkCase{name: "Maven property two projects use, all projects", files: sameInTwo, answers: twoIsOlder,
			moves: []string{"one g:a 1.1.0", "two g:a 1.1.0"}}},
	{pkg: "g:a", says: "stops at 1.1.0 in one, not 1.2.0: it shares its version with two",
		bulkCase: bulkCase{name: "Maven property two projects use, one project", files: sameInTwo, answers: twoIsOlder, file: "one/pom.xml",
			moves: []string{"one g:a 1.1.0", "two g:a 1.1.0"}}},
	{pkg: "x",
		bulkCase: bulkCase{name: "pnpm catalog, one project on an older Node.js", files: nodeCatalog, npm: nodeVersions,
			moves: []string{"a x ^2.0.0", "b x ^2.0.0"}}},
	{pkg: "x", says: "stops at 2.0.0 in a, not 3.0.0: it shares its version with b",
		bulkCase: bulkCase{name: "pnpm catalog, one project on an older Node.js, the other alone", files: nodeCatalog, npm: nodeVersions, file: "a/package.json",
			moves: []string{"a x ^2.0.0", "b x ^2.0.0"}}},
	{pkg: "x", all: true,
		bulkCase: bulkCase{name: "U on a pnpm catalog from one project", files: nodeCatalog, npm: nodeVersions, file: "a/package.json",
			moves: []string{"a x ^2.0.0", "b x ^2.0.0"}}},
	{pkg: "x", version: "3.0.0",
		bulkCase: bulkCase{name: "v on a pnpm catalog from one project", files: nodeCatalog, npm: nodeVersions, file: "a/package.json",
			moves: []string{"a x ^3.0.0", "b x ^3.0.0"}}},
	{pkg: "host", says: "stops at 1.5.0 in a, not 2.0.0: plugin ^1.0.0 allows host ^1.0.0 only in b",
		bulkCase: bulkCase{name: "pnpm catalog, a peer beside it caps it, all projects", files: hostCatalog, npm: hostCapped,
			moves: []string{"a host ^1.5.0", "b host ^1.5.0"}}},
	{pkg: "host", says: "plugin",
		bulkCase: bulkCase{name: "pnpm catalog, a peer beside it caps it, its project alone", files: hostCatalog, npm: hostCapped, file: "b/package.json",
			moves: []string{"a host ^1.5.0", "b host ^1.5.0"}}},
	{pkg: "host", says: "plugin", all: true,
		bulkCase: bulkCase{name: "U on a pnpm catalog a peer caps", files: hostCatalog, npm: hostCapped, file: "b/package.json",
			moves: []string{"a host ^1.5.0", "b host ^1.5.0"}}},
	{pkg: "host", says: "plugin ^1.0.0 allows host ^1.0.0 only in b",
		bulkCase: bulkCase{name: "pnpm catalog, a peer beside it that allows nothing newer", files: hostCatalog,
			npm: peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": hostCapped["plugin"]}}},
	{pkg: "host", says: "plugin",
		bulkCase: bulkCase{policy: "stable", name: "pnpm catalog, a peer beside it caps it, under stable", files: hostCatalog, npm: hostCapped}},
	{pkg: "x", says: "gone, beside it in b",
		bulkCase: bulkCase{name: "pnpm catalog, a package that cannot be read beside it", files: goneCatalog, npm: goneVersions}},
	{pkg: "x", says: "gone, beside it in b",
		bulkCase: bulkCase{name: "pnpm catalog, a package that cannot be read beside it in the project left out", files: goneCatalog, npm: goneVersions, file: "a/package.json"}},
	{pkg: "a", says: "refused (a in two)",
		bulkCase: bulkCase{name: "Cargo workspace dependency, no answer for the crate left out", files: cargoWorkspaceB, answers: twoFails, file: "one/Cargo.toml"}},
	{pkg: "g:a", says: "refused (g:b in app)",
		bulkCase: bulkCase{name: "Maven property, no answer for one package, the other alone in another project",
			files:   map[string]string{"one/pom.xml": sharedInOne["one/pom.xml"], "two/pom.xml": pom("", "a 1.0.0")},
			answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0"), "g:b": {Err: "g:b: connection refused"}}}},
	{pkg: "a", says: "refused",
		bulkCase: bulkCase{name: "Cargo workspace dependency, no answer for one crate", files: cargoWorkspaceB, answers: twoFails}},
	{pkg: "host", says: "stops at 1.5.0 in a, not 2.0.0: it shares its version with b",
		bulkCase: bulkCase{name: "pnpm catalog, a peer beside it in the project left out caps it", files: hostCatalog, npm: hostCapped, file: "a/package.json",
			moves: []string{"a host ^1.5.0", "b host ^1.5.0"}}},
	{pkg: "plugin", asks: []string{"host 2.0.0"},
		bulkCase: bulkCase{name: "pnpm catalog, a peer it needs, all projects", files: pluginCatalog, npm: pluginNeeds,
			moves: []string{"a plugin ^2.0.0", "b host ^2.0.0", "b plugin ^2.0.0"}}},
	{pkg: "plugin", says: "stops at 1.5.0 in a, not 2.0.0: it shares its version with b",
		bulkCase: bulkCase{name: "pnpm catalog, a peer it needs in the project left out", files: pluginCatalog, npm: pluginNeeds, file: "a/package.json",
			moves: []string{"a plugin ^1.5.0", "b plugin ^1.5.0"}}},
	{pkg: "a",
		bulkCase: bulkCase{name: "Cargo workspace dependency, one crate on an older Rust", files: cargoWorkspace, answers: crateOlder,
			moves: []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}}},
	{pkg: "a", says: "stops at 2.0.0 in one, not 3.0.0: it shares its version with two",
		bulkCase: bulkCase{name: "Cargo workspace dependency, one crate alone", files: cargoWorkspace, answers: crateOlder, file: "one/Cargo.toml",
			moves: []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}}},
	{pkg: "a", says: "not 3.0.0: it shares its version with two",
		bulkCase: bulkCase{name: "Cargo workspace dependency, the workspace alone", files: cargoWorkspace, answers: crateOlder, file: "Cargo.toml",
			moves: []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}}},
	{pkg: "a",
		bulkCase: bulkCase{name: "requirements file two others include, one of them alone", files: includedFile, file: "one/requirements.txt",
			answers: map[string]ecosystem.Assessment{"a": listing("2.0", "1.0"), "b": listing("2.0", "1.0")},
			moves:   []string{"base a ==2.0", "one a ==2.0", "two a ==2.0"}}},

	// Projects.
	{pkg: "a",
		bulkCase: bulkCase{name: "each project its own platform", files: cargoTwo,
			answers: map[string]ecosystem.Assessment{"one a": listing("3.0.0", "2.0.0", "1.0.0"), "two a": listing("3.0.0!", "2.0.0", "1.0.0")},
			moves:   []string{"one a 3.0.0", "two a 2.0.0"}}},
	{pkg: "a", all: true,
		bulkCase: bulkCase{name: "U from one project", files: cargoTwo, file: "one/Cargo.toml",
			answers: map[string]ecosystem.Assessment{"one a": listing("3.0.0", "2.0.0", "1.0.0"), "two a": listing("3.0.0!", "2.0.0", "1.0.0")},
			moves:   []string{"one a 3.0.0", "two a 2.0.0"}}},
	{pkg: "a",
		bulkCase: bulkCase{name: "one project", files: cargoTwo, file: "one/Cargo.toml", answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
			moves: []string{"one a 2.0.0"}}},
	{pkg: "a",
		bulkCase: bulkCase{name: "linked projects", files: cargoTwo, references: map[string][]string{"one": {"two"}},
			answers: map[string]ecosystem.Assessment{"one a": listing("3.0.0!", "2.0.0", "1.0.0"), "two a": listing("3.0.0", "2.0.0", "1.0.0")},
			moves:   []string{"one a 2.0.0", "two a 2.0.0"}}},
	{pkg: "a", says: "linked and stays at 1.0.0",
		bulkCase: bulkCase{name: "linked projects, one of them only", files: cargoTwo, references: map[string][]string{"one": {"two"}}, file: "two/Cargo.toml",
			answers: map[string]ecosystem.Assessment{"one a": listing("3.0.0!", "2.0.0", "1.0.0"), "two a": listing("3.0.0", "2.0.0", "1.0.0")},
			moves:   []string{"two a 3.0.0"}}},
	{pkg: "a", says: "not found",
		bulkCase: bulkCase{name: "no answer for the second project", files: cargoTwo,
			answers: map[string]ecosystem.Assessment{"two a": {Err: "a: not found"}, "a": listing("2.0.0", "1.0.0")}}},
	{pkg: "a", all: true, says: "not found",
		bulkCase: bulkCase{name: "U with no answer for the second project", files: cargoTwo, file: "one/Cargo.toml",
			answers: map[string]ecosystem.Assessment{"two a": {Err: "a: not found"}, "a": listing("2.0.0", "1.0.0")}}},

	// Pins and holds.
	{pkg: "a", pinned: true,
		bulkCase: bulkCase{name: "exact pin", files: map[string]string{"one/Cargo.toml": crate("one", `a = "=1.0.0"`)},
			answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
			moves:   []string{"one a =2.0.0"}}},
	{pkg: "a", pinned: true,
		bulkCase: bulkCase{name: "linked projects, one pinned", files: map[string]string{"one/Cargo.toml": crate("one", `a = "=1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
			answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")}, references: map[string][]string{"one": {"two"}},
			moves: []string{"one a =2.0.0", "two a 2.0.0"}}},
	{pkg: "a",
		flagged: []string{"one a ~2.0.0"}, bulkCase: bulkCase{name: "hold with a newer version inside", files: map[string]string{"one/Cargo.toml": crate("one", `a = "~1.0.0"`)},
			answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.4", "1.0.0")},
			moves:   []string{"one a ~1.0.4"}}},
	{pkg: "a", pinned: true,
		bulkCase: bulkCase{name: "hold with nothing newer inside", files: map[string]string{"one/Cargo.toml": crate("one", `a = "~1.0.0"`)},
			answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
			moves:   []string{"one a ~2.0.0"}}},
	{pkg: "a", version: "2.0.0", pinned: true,
		bulkCase: bulkCase{name: "v past a hold", files: map[string]string{"one/Cargo.toml": crate("one", `a = "~1.0.0"`)},
			answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.4", "1.0.0")},
			moves:   []string{"one a ~2.0.0"}}},
	{pkg: "a", pinned: true,
		bulkCase: bulkCase{name: "a pin in one of two projects", files: pinInOne, answers: newMajor,
			moves: []string{"one a =2.0.0", "two a 2.0.0"}}},
	{pkg: "a", all: true, pinned: true,
		bulkCase: bulkCase{name: "U with a pin in the other project", files: pinInOne, answers: newMajor, file: "two/Cargo.toml",
			moves: []string{"one a =2.0.0", "two a 2.0.0"}}},
	{pkg: "a", version: "2.0.0", pinned: true,
		bulkCase: bulkCase{name: "v with a pin in one of two projects", files: pinInOne, answers: newMajor,
			moves: []string{"one a =2.0.0", "two a 2.0.0"}}},
	{pkg: "a",
		flagged: []string{"one a ~2.0.0", "two a ~2.0.0"}, bulkCase: bulkCase{name: "holds in two projects with a newer version inside", files: cratesOf("~1.0.0", "~1.0.0"), answers: insideTilde,
			moves: []string{"one a ~1.0.4", "two a ~1.0.4"}}},
	{pkg: "a", all: true,
		bulkCase: bulkCase{name: "U with a bounded range in the other project", files: boundedInOne, answers: newMajor, file: "two/Cargo.toml",
			moves: []string{"two a ^2.0.0"}}},
	{pkg: "a", all: true,
		bulkCase: bulkCase{name: "U from the project with the bounded range", files: boundedInOne, answers: newMajor, file: "one/Cargo.toml",
			moves: []string{"two a ^2.0.0"}}},
	{pkg: "a", all: true,
		flagged: []string{"one a ~2.0.0", "two a ^2.0.0"}, bulkCase: bulkCase{name: "U with a hold in the other project", files: cratesOf("~1.0.0", "^1.0.0"), answers: newMajor, file: "two/Cargo.toml",
			moves: []string{"two a ^2.0.0"}}},
	{pkg: "a", all: true,
		flagged: []string{"one a ~2.0.0", "two a ^2.0.0"}, bulkCase: bulkCase{name: "U from the project with the hold", files: cratesOf("~1.0.0", "^1.0.0"), answers: newMajor, file: "one/Cargo.toml",
			moves: []string{"two a ^2.0.0"}}},
	{pkg: "a", all: true, pinned: true,
		bulkCase: bulkCase{name: "U with nothing newer inside any hold", files: cratesOf("~1.0.0", "~1.0.0"), answers: newMajor, file: "one/Cargo.toml",
			moves: []string{"one a ~2.0.0", "two a ~2.0.0"}}},
	{pkg: "a",
		bulkCase: bulkCase{name: "a bounded range in one of two projects", files: boundedInOne, answers: newMajor,
			moves: []string{"two a ^2.0.0"}}},
	{pkg: "a", named: []string{"one/Cargo.toml", "two/Cargo.toml"},
		flagged: []string{"one a ~2.0.0", "two a ~2.0.0"}, bulkCase: bulkCase{name: "holds, one at the newest inside", files: cratesOf("~1.0.4", "~1.0.0"), answers: insideTilde,
			moves: []string{"two a ~1.0.4"}}},
	{pkg: "a", version: "2.0.0", says: "by hand",
		bulkCase: bulkCase{name: "v past a bounded range in one of two projects", files: boundedInOne, answers: newMajor}},
	{pkg: "a", failed: true,
		bulkCase: bulkCase{name: "one source of the package failed", files: cratesOf("1.0.0"), answers: oneSourceFails,
			moves: []string{"one a 2.0.0"}}},
	{pkg: "a", failed: true, pinned: true,
		bulkCase: bulkCase{name: "one source of a pinned package failed", files: cratesOf("=1.0.0"), answers: oneSourceFails,
			moves: []string{"one a =2.0.0"}}},
	{pkg: "a", version: "1.0.0",
		bulkCase: bulkCase{name: "v to an older version", files: map[string]string{"one/Cargo.toml": crate("one", `a = "2.0.0"`)},
			answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
			moves:   []string{"one a 1.0.0"}}},

	// Other packages that must move.
	{pkg: "host", asks: []string{"plugin 2.0.0"},
		bulkCase: bulkCase{name: "npm peer", files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`)}, npm: peers,
			moves: []string{"web host ^2.0.0", "web plugin ^2.0.0"}}},
	{pkg: "plugin", asks: []string{"host 2.0.0"}, pinned: true,
		bulkCase: bulkCase{name: "npm peer that is held", files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`)}, npm: peersHeld,
			moves: []string{"web host ~2.0.0", "web plugin ^2.0.0"}}},
	{pkg: "host",
		flagged: []string{"web host ~2.0.0", "web plugin ^2.0.0"}, bulkCase: bulkCase{name: "npm peer that is held, itself", files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`)}, npm: peersHeld,
			moves: []string{"web host ~1.0.5"}}},
	{pkg: "host", asks: []string{"plugin 2.0.0"},
		bulkCase: bulkCase{name: "npm peer in one project of two", files: map[string]string{"one/package.json": packageJSON("one", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`), "two/package.json": packageJSON("two", `"devDependencies":{"host":"^1.0.0"}`)}, npm: peers,
			moves: []string{"one host ^2.0.0", "one plugin ^2.0.0", "two host ^2.0.0"}}},
	{pkg: "host", says: "stops at 1.5.0 in web, not 2.0.0: plugin ^1.0.0 allows host ^1.0.0 only (package.json)",
		bulkCase: bulkCase{name: "npm peer that caps", files: hostInWeb, npm: hostCapped, moves: []string{"web host ^1.5.0"}}},
	{pkg: "host", all: true, says: "stops at 1.5.0 in web",
		bulkCase: bulkCase{name: "U with an npm peer that caps", files: hostInWeb, npm: hostCapped, file: "web/package.json", moves: []string{"web host ^1.5.0"}}},
	{pkg: "host", says: "plugin",
		bulkCase: bulkCase{name: "npm peer that caps, under stable", files: hostInWeb, npm: hostCapped, policy: "stable"}},
	{pkg: "host", says: "stops at 1.0.3 in web, not 1.0.5",
		flagged: []string{"web host ~1.0.3"}, bulkCase: bulkCase{name: "npm peer that caps inside a hold", npm: hostHeldCapped,
			files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`)}, moves: []string{"web host ~1.0.3"}}},
	{pkg: "host", says: "plugin",
		flagged: []string{"web host ~1.5.0"}, bulkCase: bulkCase{name: "npm peer that caps past a hold", npm: hostCapped,
			files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`)}}},
	{pkg: "plugin", version: "2.0.0",
		bulkCase: bulkCase{name: "v with a peer behind", files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`)}, npm: peers,
			moves: []string{"web plugin ^2.0.0"}}},
	{pkg: "example.com/a",
		bulkCase: bulkCase{name: "Go module that raises another", files: map[string]string{"one/go.mod": "module example.com/one\n\ngo 1.21\n\nrequire (\n\texample.com/a v1.0.0\n\texample.com/b v1.0.0\n)\n"},
			goMods: map[string]string{"a@v1.0.0": "module example.com/a\n", "a@v1.1.0": "module example.com/a\n\nrequire example.com/b v1.1.0\n",
				"b@v1.0.0": "module example.com/b\n", "b@v1.1.0": "module example.com/b\n", "b@v1.2.0": "module example.com/b\n"},
			goLatest: map[string]string{"a": "v1.1.0", "b": "v1.2.0"},
			moves:    []string{"one example.com/a v1.1.0", "one example.com/b v1.1.0"}}},
}

// check reports how got differs from what tc expects.
func (tc singleCase) check(who string, got singleOutcome) []string {
	var wrong []string
	if !slices.Equal(got.moves, tc.moves) {
		wrong = append(wrong, who+" moved "+strings.Join(got.moves, ", ")+"; want "+strings.Join(tc.moves, ", "))
	}
	if !slices.Equal(got.asks, tc.asks) {
		wrong = append(wrong, who+" asked about "+strings.Join(got.asks, ", ")+"; want "+strings.Join(tc.asks, ", "))
	}
	if got.pinned != tc.pinned {
		wrong = append(wrong, fmt.Sprintf("%s asked about a pin: %t; want %t", who, got.pinned, tc.pinned))
	}
	if got.failed != tc.failed {
		wrong = append(wrong, fmt.Sprintf("%s told of a failed source: %t; want %t", who, got.failed, tc.failed))
	}
	if !strings.Contains(got.said, tc.says) {
		wrong = append(wrong, who+" does not say "+tc.says)
	}
	return wrong
}

// nugetSource is where nugetCases put the URL of a feed: "FEED:" and its name.
var nugetSource = regexp.MustCompile(`FEED:\w+`)

const (
	nugetConfig = `<configuration><packageSources><clear/><add key="feed" value="FEED:feed" allowInsecureConnections="true"/></packageSources></configuration>`
	// mappedConfig gives a project A from the first feed it names alone.
	mappedConfig = `<configuration><packageSources><clear/><add key="feed" value="FEED:feed" allowInsecureConnections="true"/><add key="old" value="FEED:old" allowInsecureConnections="true"/></packageSources>` +
		`<packageSourceMapping><packageSource key="%s"><package pattern="A"/></packageSource><packageSource key="%s"><package pattern="B"/></packageSource></packageSourceMapping></configuration>`
	nugetCentral = `<Project>` + testCPMOn + `<ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`
)

// nugetCases are for .NET. The feed has A and B at 1.0.0, 1.5.0 and 2.0.0, and
// the feed "old" has no 2.0.0.
var nugetCases = []singleCase{
	{pkg: "A", all: true, bulkCase: bulkCase{name: "PackageReference",
		files: map[string]string{"one/one.csproj": netProject("A", "1.0.0"), "two/two.csproj": netProject("A", "1.5.0")},
		moves: []string{"one.csproj A 2.0.0", "two.csproj A 2.0.0"}}},
	{pkg: "A", bulkCase: bulkCase{name: "PackageReference of one project", file: "one/one.csproj",
		files: map[string]string{"one/one.csproj": netProject("A", "1.0.0"), "two/two.csproj": netProject("A", "1.5.0")},
		moves: []string{"one.csproj A 2.0.0"}}},
	{pkg: "A", version: "1.5.0", bulkCase: bulkCase{name: "v in one project", file: "one/one.csproj",
		files: map[string]string{"one/one.csproj": netProject("A", "1.0.0")},
		moves: []string{"one.csproj A 1.5.0"}}},
	{pkg: "A", all: true, bulkCase: bulkCase{name: "central version",
		files: map[string]string{"Directory.Packages.props": nugetCentral, "one/one.csproj": shapeProject(shapeCentralReference), "two/two.csproj": shapeProject(shapeCentralReference)},
		moves: []string{"Directory.Packages.props A 2.0.0"}}},
	{pkg: "A", asks: []string{"B 2.0.0"}, bulkCase: bulkCase{name: "version from a property two packages share", file: "one/one.csproj",
		files: map[string]string{"Directory.Build.props": `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup></Project>`,
			"one/one.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" Version="$(V)"/><PackageReference Include="B" Version="$(V)"/></ItemGroup>`)},
		moves: []string{"Directory.Build.props V 2.0.0"}}},
	{pkg: "A", bulkCase: bulkCase{name: "reference in an imported file", file: "one/one.csproj",
		files: map[string]string{"Shared.props": `<Project>` + shapeReference + `</Project>`,
			"one/one.csproj": shapeProject(`<Import Project="../Shared.props"/>`), "two/two.csproj": shapeProject(`<Import Project="../Shared.props"/>`)},
		moves: []string{"Shared.props A 2.0.0"}}},
	{pkg: "A", bulkCase: bulkCase{name: "VersionOverride", file: "one/one.csproj",
		files: map[string]string{"Directory.Packages.props": nugetCentral, "two/two.csproj": shapeProject(shapeCentralReference),
			"one/one.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup>`)},
		moves: []string{"one.csproj A 2.0.0"}}},
	{pkg: "A", pinned: true, bulkCase: bulkCase{name: "exact pin", file: "one/one.csproj",
		files: map[string]string{"one/one.csproj": netProject("A", "[1.0.0]")},
		moves: []string{"one.csproj A [2.0.0]"}}},
	{pkg: "A", all: true, pinned: true, bulkCase: bulkCase{name: "exact pin beside a plain version",
		files: map[string]string{"one/one.csproj": netProject("A", "[1.0.0]"), "two/two.csproj": netProject("A", "1.0.0")},
		moves: []string{"one.csproj A [2.0.0]", "two.csproj A 2.0.0"}}},
	{pkg: "A", pinned: true, bulkCase: bulkCase{name: "float", file: "one/one.csproj",
		files: map[string]string{"one/one.csproj": netProject("A", "1.*")},
		moves: []string{"one.csproj A 2.*"}}},
	{pkg: "A", bulkCase: bulkCase{name: "bounded range with a version inside", file: "one/one.csproj",
		files: map[string]string{"one/one.csproj": netProject("A", "[1.0.0,2.0.0)")},
		moves: []string{"one.csproj A [1.5.0,2.0.0)"}}},
	{pkg: "A", all: true, bulkCase: bulkCase{name: "linked projects", files: linkedPair,
		moves: []string{"app.csproj A 2.0.0", "lib.csproj A 2.0.0"}}},
	{pkg: "A", says: "app.csproj", bulkCase: bulkCase{name: "one of the linked projects", file: "lib/lib.csproj", files: linkedPair,
		moves: []string{"lib.csproj A 2.0.0"}}},
	{pkg: "A", all: true, bulkCase: bulkCase{name: "sources mapped to other versions",
		files: map[string]string{"one/NuGet.Config": fmt.Sprintf(mappedConfig, "feed", "old"), "two/NuGet.Config": fmt.Sprintf(mappedConfig, "old", "feed"),
			"one/one.csproj": netProject("A", "1.0.0"), "two/two.csproj": netProject("A", "1.0.0")},
		moves: []string{"one.csproj A 2.0.0", "two.csproj A 1.5.0"}}},
	{pkg: "A", all: true, bulkCase: bulkCase{name: "a central version for sources mapped to other versions",
		files: map[string]string{"one/NuGet.Config": fmt.Sprintf(mappedConfig, "feed", "old"), "two/NuGet.Config": fmt.Sprintf(mappedConfig, "old", "feed"),
			"Directory.Packages.props": nugetCentral, "one/one.csproj": shapeProject(shapeCentralReference), "two/two.csproj": shapeProject(shapeCentralReference)},
		moves: []string{"Directory.Packages.props A 1.5.0"}}},
}

var linkedPair = map[string]string{
	"lib/lib.csproj": netProject("A", "1.0.0"),
	"app/app.csproj": shapeProject(`<ItemGroup><ProjectReference Include="../lib/lib.csproj"/><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`),
}

// serveNuGet starts tc's feeds and writes their URLs into its NuGet.Config
// files.
func (tc *singleCase) serveNuGet(t *testing.T) {
	feeds := newTestFeeds(t)
	for _, id := range []string{"A", "B"} {
		for _, version := range []string{"1.0.0", "1.5.0", "2.0.0"} {
			feeds.add("feed", id, testLeaf{Version: version})
			if version != "2.0.0" {
				feeds.add("old", id, testLeaf{Version: version})
			}
		}
	}
	files := map[string]string{"NuGet.Config": nugetConfig}
	maps.Copy(files, tc.files)
	for name, content := range files {
		files[name] = nugetSource.ReplaceAllStringFunc(content, func(at string) string { return feeds.url(strings.TrimPrefix(at, "FEED:")) })
	}
	tc.files = files
}

func TestSingleNuGetUpdatesWriteTheSameVersions(t *testing.T) {
	testSingleCases(t, nugetCases, (*singleCase).serveNuGet)
}

func TestSingleUpdatesWriteTheSameVersions(t *testing.T) {
	testSingleCases(t, singleCases, nil)
}

// U goes past the only hold there is also from a project that is up to date.
func TestUFromAnUpToDateProjectGoesPastTheOthersHold(t *testing.T) {
	testSingleCases(t, []singleCase{{pkg: "a", all: true, pinned: true,
		bulkCase: bulkCase{name: "Cargo", files: cratesOf("~1.0.0", "2.0.0"), answers: newMajor, file: "two/Cargo.toml",
			moves: []string{"one a ~2.0.0"}}}}, nil)
}

// U and update PACKAGE say whose sources keep a central version.
func TestSingleUpdatesSayWhoseSourcesKeepACentralVersion(t *testing.T) {
	testSingleCases(t, []singleCase{
		{pkg: "A", all: true, says: "stays in one.csproj, not 2.0.0: it shares its version with two.csproj",
			bulkCase: bulkCase{name: "a central version with nothing newer all sources have",
				files: map[string]string{"one/NuGet.Config": fmt.Sprintf(mappedConfig, "feed", "old"), "two/NuGet.Config": fmt.Sprintf(mappedConfig, "old", "feed"),
					"Directory.Packages.props": strings.Replace(nugetCentral, "1.0.0", "1.5.0", 1), "one/one.csproj": shapeProject(shapeCentralReference), "two/two.csproj": shapeProject(shapeCentralReference)}}},
	}, (*singleCase).serveNuGet)
}

// testSingleCases runs cases through the key and the command. feeds, when set,
// starts what a case reads besides the other ecosystems' registries.
func testSingleCases(t *testing.T, cases []singleCase, feeds func(*singleCase, *testing.T)) {
	for _, tc := range cases {
		t.Run(tc.name, bubble(func(t *testing.T) {
			tc.serve(t)
			if feeds != nil {
				feeds(&tc, t)
			}
			pressed, commanded := tc.pressed(t), tc.commanded(t)
			wrong := append(tc.check("the key", pressed), tc.check("the command", commanded)...)
			if len(wrong) > 0 {
				t.Errorf("%s\nthe key said: %s\nthe command said: %s", strings.Join(wrong, "\n"), pressed.said, commanded.said)
			}
		}))
	}
}

// u gives packages that share a version definition the newest version all of
// them have, after a question that names the others; with none it writes
// nothing and says which package is in the way. update PACKAGE does the same.
func TestSingleUpdateGivesPackagesSharingAVersionOneTheyAllHave(t *testing.T) {
	for _, path := range []string{"u", "update"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range sharedVersionCases {
				for _, v := range sharedVersionRuns {
					t.Run(tc.name+"/"+v.name, bubble(func(t *testing.T) {
						root := tc.write(t, v.b...)
						a, b := "A", "B"
						if !tc.nuget {
							a, b = "com.example:a", "com.example:b"
						}
						var asked, said string
						if path == "u" {
							g := newGoldenApp(t, root, 200, 40)
							captureAppLog(t, g)
							g.selectProject("All Projects")
							g.m.focus = focusPackages
							g.selectPackage(a)
							g.press("u")
							if g.m.confirmUpdate.active {
								asked = askedNeeded(g.m)
								g.press("y")
							}
							said = g.m.ctx.StatusLine
						} else {
							_, stdout, _ := runHermetic(t, "update", a, "--all", "--project", root, "--format", "json")
							asked = neededText(decodePlan(t, stdout).AlsoUpdates)
							_, _, said = runHermetic(t, "update", a, "--all", "--project", root, "--include-needed")
						}
						got := readFile(t, filepath.Join(root, filepath.FromSlash(tc.owner)))
						ok := got == tc.want(v.want)
						if v.want == "1.0.0" {
							ok = ok && asked == "" && strings.Contains(said, "shares its version with "+b)
						} else {
							ok = ok && strings.HasPrefix(asked, b+" 1.0.0 ") && strings.HasSuffix(asked, " "+v.want)
						}
						if !ok {
							t.Errorf("want %s; asked %q, said %q\n%s", v.want, asked, said, got)
						}
					}))
				}
			}
		})
	}
}

// update --file writes a property packages of other projects use only at a
// version they have.
func TestUpdateFileMindsAPropertyOtherProjectsUse(t *testing.T) {
	tc := bulkCase{files: sharedInTwo, answers: noneShared}
	tc.serve(t)
	root := tc.write(t)
	code, stdout, _ := runHermetic(t, "update", "g:a", "--project", root, "--file", filepath.Join(root, "one", "pom.xml"), "--include-needed", "--format", "json")
	doc := decodePlan(t, stdout)
	got := readFile(t, filepath.Join(root, "pom.xml"))
	if code != ExitRefused || got != parentPOM || doc.Error == nil || !strings.Contains(*doc.Error, "g:b") {
		t.Errorf("exit %d, changes %s\n%s", code, planSummary(doc), got)
	}
}

// In one project's view u leaves a linked project alone: a limit there is
// warned of, and its package is not offered.
func TestUInOneProjectWarnsOfALinkedProjectsLimit(t *testing.T) {
	for _, layout := range []string{"T1", "T2"} {
		t.Run(layout, func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, limitRefFiles(layout), limitFeed(true, true))
			sub, auto := "T", "L"
			if layout == "T2" {
				sub, auto = "L", "T"
			}
			selectProjectFile(t, m, filepath.Join(root, sub, sub+".csproj"))
			m.selectPackageByName("Sub")
			cmd := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
			asked := askedNeeded(m)
			if m.confirmUpdate.active {
				cmd = m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
			}
			executeActionCmd(t, m, cmd)
			finishActionReload(t, m, messages)
			got := limitRefVersionsIn(t, root)
			want := map[string]string{"T1": "L Auto 1.0.0, T Sub 2.0.0", "T2": "L Sub 2.0.0, T Auto 1.0.0"}[layout]
			if asked != "" || got != want || !strings.Contains(m.ctx.StatusLine, "Auto 1.0.0 in "+auto+".csproj needs >=2.0.0") {
				t.Errorf("asked %q, wrote %s, want %s; status %q", asked, got, want, m.ctx.StatusLine)
			}
		})
	}
}

// update PACKAGE --file moves the project it names past the same limit, and
// says so.
func TestNuGetUpdateFileWarnsOfALinkedProjectsLimit(t *testing.T) {
	for _, layout := range []string{"T1", "T2"} {
		t.Run(layout, func(t *testing.T) {
			root := linkedCLIRoot(t, limitRefFiles(layout), limitFeed(true, true))
			sub := map[string]string{"T1": "T", "T2": "L"}[layout]
			_, _, stderr := runHermetic(t, "update", "Sub", "--project", root, "--file", filepath.Join(root, sub, sub+".csproj"))
			if got := limitRefVersionsIn(t, root); !strings.Contains(got, sub+" Sub 2.0.0") || !strings.Contains(stderr, "Auto 1.0.0 in "+map[string]string{"T1": "L", "T2": "T"}[layout]+".csproj needs >=2.0.0") {
				t.Errorf("now %s; %s", got, stderr)
			}
		})
	}
}

// update PACKAGE lists each Go module at the version its go.mod ends with,
// also one that a module it raises raises in turn.
func TestUpdateListsRaisedGoModulesAtTheVersionWritten(t *testing.T) {
	tc := bulkCase{
		files: map[string]string{"one/go.mod": "module example.com/one\n\ngo 1.21\n\nrequire (\n\texample.com/a v1.0.0\n\texample.com/b v1.0.0\n\texample.com/c v1.0.0\n)\n"},
		goMods: map[string]string{"a@v1.0.0": "module example.com/a\n", "a@v1.1.0": "module example.com/a\n\nrequire (\n\texample.com/b v1.1.0\n\texample.com/c v1.1.0\n)\n",
			"b@v1.0.0": "module example.com/b\n", "b@v1.1.0": "module example.com/b\n\nrequire example.com/c v1.2.0\n",
			"c@v1.0.0": "module example.com/c\n", "c@v1.1.0": "module example.com/c\n", "c@v1.2.0": "module example.com/c\n"},
		goLatest: map[string]string{"a": "v1.1.0", "b": "v1.1.0", "c": "v1.2.0"},
	}
	tc.serve(t)
	root := tc.write(t)
	code, stdout, stderr := runHermetic(t, "update", "example.com/a", "--project", root, "--include-needed", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	got := readFile(t, filepath.Join(root, "one", "go.mod"))
	doc := decodePlan(t, stdout)
	if len(doc.Changes) != 3 {
		t.Errorf("changes %s", planSummary(doc))
	}
	for _, change := range doc.Changes {
		if !strings.Contains(got, change.Package+" "+change.Version+"\n") {
			t.Errorf("lists %s %s, wrote\n%s", change.Package, change.Version, got)
		}
	}
}

// pressedInOne is u on pkg with the project of tc.file selected: the box it
// opens, or "", and the app.
func (tc bulkCase) pressedInOne(t *testing.T, root, pkg string) (box string, g *goldenApp) {
	t.Helper()
	g = newGoldenApp(t, root, 200, 40)
	selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(tc.file)))
	g.m.focus = focusPackages
	g.selectPackage(pkg)
	g.press("u")
	if g.m.confirmUpdate.active {
		box = text.Strip(g.m.confirmUpdate.Render())
	}
	g.settle()
	return box, g
}

// commandedInOne is update pkg --file for the project of tc.file.
func (tc bulkCase) commandedInOne(t *testing.T, root, pkg string) (planDocument, ExitCode) {
	t.Helper()
	code, stdout, _ := runHermetic(t, "update", pkg, "--project", root, "--file", filepath.Join(root, filepath.FromSlash(tc.file)), "--format", "json")
	return decodePlan(t, stdout), code
}

// checkOtherProjectListed checks that doc asks nothing and that changes has
// the row of the entry and one for the project that moves with it.
func checkOtherProjectListed(t *testing.T, doc planDocument, code ExitCode, version, project string) {
	t.Helper()
	if code != ExitSuccess || len(doc.AlsoUpdates) != 0 {
		t.Errorf("exit %d, also updates %+v", code, doc.AlsoUpdates)
	}
	if len(doc.Changes) != 2 || doc.Changes[0].ProjectPath != "" || doc.Changes[1].ProjectPath != project || doc.Changes[1].RaisedBy != "" ||
		doc.Changes[0].Version != version || doc.Changes[1].Version != version || doc.Changes[0].Path != doc.Changes[1].Path {
		t.Errorf("changes %+v", doc.Changes)
	}
}

// Other projects that use the package's entry move with it, and nobody asks.
func TestUpdateOfAnEntryOtherProjectsUseAsksNothing(t *testing.T) {
	tc := bulkCase{files: nodeCatalog, npm: peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}}}, file: "a/package.json"}
	tc.serve(t)
	root := tc.write(t)
	box, g := tc.pressedInOne(t, root, "x")
	status := g.m.ctx.StatusLine
	if got := readFile(t, filepath.Join(root, "pnpm-workspace.yaml")); box != "" || !strings.Contains(got, "x: ^2.0.0") || !strings.HasPrefix(status, "✓") || strings.Contains(status, "stops at") {
		t.Errorf("asked %q, status %q\n%s", box, status, got)
	}
	root = tc.write(t)
	doc, code := tc.commandedInOne(t, root, "x")
	checkOtherProjectListed(t, doc, code, "2.0.0", filepath.Join(root, "b", "package.json"))
}

// One of them that cannot use the package's own target lowers the version;
// that is written too, and the status line and a warning say why.
func TestUpdateOfAnEntryAnotherProjectCapsSaysSo(t *testing.T) {
	tc := bulkCase{files: nodeCatalog, npm: nodeVersions, file: "a/package.json"}
	tc.serve(t)
	root := tc.write(t)
	const why = "stops at 2.0.0 in a, not 3.0.0: it shares its version with b"
	box, g := tc.pressedInOne(t, root, "x")
	if got := readFile(t, filepath.Join(root, "pnpm-workspace.yaml")); box != "" || !strings.Contains(got, "x: ^2.0.0") || !strings.Contains(g.m.ctx.StatusLine, why) {
		t.Errorf("asked %q, status %q\n%s", box, g.m.ctx.StatusLine, got)
	}
	root = tc.write(t)
	doc, code := tc.commandedInOne(t, root, "x")
	checkOtherProjectListed(t, doc, code, "2.0.0", filepath.Join(root, "b", "package.json"))
	if !slices.ContainsFunc(doc.Warnings, func(w string) bool { return strings.Contains(w, "x "+why) }) {
		t.Errorf("warnings %q", doc.Warnings)
	}
}

// Another package on the definition is in the question, and the package's
// own users in other projects are not.
func TestUpdateOfADefinitionAsksAboutTheOtherPackage(t *testing.T) {
	files := map[string]string{"pom.xml": parentPOM, "one/pom.xml": childPOM("one", "a ${shared}"), "two/pom.xml": childPOM("two", "a ${shared}", "b ${shared}")}
	tc := bulkCase{files: files, answers: lackNewest, file: "one/pom.xml"}
	tc.serve(t)
	root := tc.write(t)
	box, g := tc.pressedInOne(t, root, "g:a")
	for _, want := range []string{"Update 1 more package?", "g:a 1.1.0 also updates", "g:b  1.0.0 → 1.1.0  two"} {
		if !strings.Contains(box, want) {
			t.Errorf("the question lacks %q:\n%s", want, box)
		}
	}
	if pins := g.m.confirmUpdate.pins; len(pins) != 1 {
		t.Errorf("lists %+v", pins)
	}
	doc, code := tc.commandedInOne(t, root, "g:a")
	if code != ExitRefused || doc.Error == nil || len(doc.AlsoUpdates) != 1 || doc.AlsoUpdates[0].Package != "g:b" || doc.AlsoUpdates[0].ProjectPath != filepath.Join(root, "two", "pom.xml") {
		t.Fatalf("exit %d, also updates %+v", code, doc.AlsoUpdates)
	}
	for _, want := range []string{"g:a 1.1.0 needs 1 more update", "g:b 1.0.0 -> 1.1.0 in two", "--include-needed"} {
		if !strings.Contains(*doc.Error, want) {
			t.Errorf("the refusal lacks %q: %s", want, *doc.Error)
		}
	}
	if got := readFile(t, filepath.Join(root, "pom.xml")); got != parentPOM {
		t.Errorf("written before an answer:\n%s", got)
	}
}

// update PACKAGE whose source fails for one project changes none, names that
// project, and says how to update the others.
func TestUpdateWithoutAnAnswerForOneProjectNamesIt(t *testing.T) {
	tc := bulkCase{files: cargoTwo, answers: map[string]ecosystem.Assessment{"two a": {Err: "a: not found"}, "a": listing("2.0.0", "1.0.0")}}
	tc.serve(t)
	root := tc.write(t)
	code, stdout, _ := runHermetic(t, "update", "a", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSource || doc.Error == nil || !strings.Contains(*doc.Error, "not found (two)") || !strings.Contains(*doc.Error, "--file") {
		t.Fatalf("exit %d\n%s", code, stdout)
	}
	tc.file = "one/Cargo.toml"
	if doc, code := tc.commandedInOne(t, root, "a"); code != ExitSuccess || len(doc.Changes) != 1 {
		t.Errorf("--file: exit %d, %s", code, planSummary(doc))
	}
}

// An entry with a user whose source failed stays, whether or not the update
// covers that user, and the reason names it. The rest of a bulk update moves.
func TestAnEntryWithAnUnreadUserStays(t *testing.T) {
	for _, tc := range []struct {
		bulkCase
		pkg, bulk, single string
	}{
		{bulkCase{name: "in scope", files: cargoWorkspaceB, answers: twoFails}, "a", "a left unchanged: a source failed", "connection refused (two)"},
		{bulkCase{name: "out of scope", files: cargoWorkspaceB, answers: twoFails, file: "one/Cargo.toml"}, "a", "connection refused (a in two)", "connection refused (a in two)"},
		{bulkCase{name: "beside it, in scope", files: goneCatalog, npm: goneVersions}, "x", "(gone, beside it in b)", "(gone, beside it in b)"},
		{bulkCase{name: "beside it, out of scope", files: goneCatalog, npm: goneVersions, file: "a/package.json"}, "x", "(gone, beside it in b)", "(gone, beside it in b)"},
		{bulkCase{name: "another package on the definition, out of scope", files: sharedInTwo, file: "one/pom.xml",
			answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0"), "g:b": {Err: "g:b: connection refused"}}}, "g:a", "connection refused (g:b in two)", "connection refused (g:b in two)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			root := tc.write(t)
			before := declaredIn(t, root)
			scope := []string{"--project", root}
			if tc.file != "" {
				scope = append(scope, "--file", filepath.Join(root, filepath.FromSlash(tc.file)))
			}
			code, stdout, stderr := runHermetic(t, append([]string{"update", tc.pkg, "--include-needed", "--format", "json"}, scope...)...)
			doc := decodePlan(t, stdout)
			if moved := movedIn(t, root, before, nil); code != ExitSource || len(moved) > 0 || doc.Error == nil || !strings.Contains(*doc.Error, tc.single) {
				t.Errorf("update %s: exit %d, moved %q, want exit %d and %q\n%s%s", tc.pkg, code, moved, ExitSource, tc.single, stdout, stderr)
			}
			code, _, stderr = runHermetic(t, append([]string{"update"}, scope...)...)
			for _, d := range movedIn(t, root, before, nil) {
				if strings.Contains(d, " "+tc.pkg+" ") {
					t.Errorf("update moved %s", d)
				}
			}
			if code != ExitPartial || !strings.Contains(stderr, tc.bulk) {
				t.Errorf("update: exit %d, want %d and %q\n%s", code, ExitPartial, tc.bulk, stderr)
			}
		})
	}
}

// A reason names the manifest alone when one project has it, else the project,
// and its path in the workspace when the projects have one name.
func TestReasonNamesTheProjectWhenSeveralHaveItsManifest(t *testing.T) {
	need := model.Blocker{Name: "plugin", Requested: "^1.0.0", Limit: "host ^1.0.0", Project: filepath.Join("w", "b", "package.json")}
	for _, tc := range []struct{ name, other, want string }{
		{"b", "", "(package.json)"},
		{"b", "a", "in b"},
		{"app", "app", "in " + "b/package.json"},
	} {
		projects := []*ecoProject{{project: ecosystem.Project{Name: tc.name, Manifest: need.Project}}}
		if tc.other != "" {
			projects = append(projects, &ecoProject{project: ecosystem.Project{Name: tc.other, Manifest: filepath.Join("w", "a", "package.json")}})
		}
		if got, want := conflictIn(projects, need), "plugin ^1.0.0 allows host ^1.0.0 only "+tc.want; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
