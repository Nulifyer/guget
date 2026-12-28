package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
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
	// pinned: the question names a pin or a hold, which update moves only
	// with --include-pinned.
	pinned bool
	// asks are the other declarations the question lists, sorted, as "name
	// version".
	asks []string
	// says is in what both say.
	says string
}

// singleOutcome is what one of the two did.
type singleOutcome struct {
	moves, asks []string
	said        string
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
	if g.m.confirmUpdate.active {
		for _, pin := range g.m.confirmUpdate.pins {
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

// commanded is what update PACKAGE does in tc's workspace. Without the flag
// that answers its question it lists the same packages and writes nothing,
// and its dry run plans what the run writes.
func (tc singleCase) commanded(t *testing.T) singleOutcome {
	t.Helper()
	root := tc.write(t)
	before := declaredIn(t, root)
	args := []string{"update", tc.pkg, "--project", root, "--format", "json"}
	if tc.file != "" && !tc.all {
		args = append(args, "--file", filepath.Join(root, filepath.FromSlash(tc.file)))
	} else {
		args = append(args, "--all")
	}
	if tc.policy != "" {
		args = append(args, "--update-target", tc.policy)
	}
	if tc.version != "" {
		args = append(args, "--version", tc.version)
	}
	if tc.pinned {
		args = append(args, "--include-pinned")
	}
	var out singleOutcome
	code, refused, _ := runHermetic(t, args...)
	if doc := decodePlan(t, refused); len(doc.AlsoUpdates) > 0 {
		for _, row := range doc.AlsoUpdates {
			out.asks = append(out.asks, row.Package+" "+row.To)
		}
		if code != ExitRefused {
			t.Errorf("exit %d with the question open", code)
		}
		if moved := movedIn(t, root, before, nil); len(moved) > 0 {
			t.Errorf("the question's refusal wrote %q", moved)
		}
		if tc.version == "" {
			args = append(args, "--include-needed")
		}
	} else {
		root = tc.write(t)
		args[slices.Index(args, "--project")+1] = root
		if at := slices.Index(args, "--file"); at > 0 {
			args[at+1] = filepath.Join(root, filepath.FromSlash(tc.file))
		}
	}
	_, planned, _ := runHermetic(t, append(slices.Clone(args), "--dry-run")...)
	_, written, stderr := runHermetic(t, args...)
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

	nodeCatalog = map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  x: ^1.0.0\n",
		"a/package.json": packageJSON("a", `"dependencies":{"x":"catalog:"}`), "b/package.json": packageJSON("b", node18+`"dependencies":{"x":"catalog:"}`)}
	nodeVersions = peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}, {"3.0.0", needsNode22}}}
	hostCatalog  = map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  host: ^1.0.0\n",
		"a/package.json": packageJSON("a", `"dependencies":{"host":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"host":"catalog:","plugin":"^1.0.0"}`)}
	hostCapped    = peerDocs{"host": {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}}}
	pluginCatalog = map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  plugin: ^1.0.0\n",
		"a/package.json": packageJSON("a", `"dependencies":{"plugin":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"plugin":"catalog:","host":"^1.0.0"}`)}
	pluginNeeds = peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", ""}, {"1.5.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}}
	peers       = peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}}
	peersHeld   = peerDocs{"host": {{"1.0.0", ""}, {"1.0.5", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}}

	includedFile = map[string]string{"one/requirements.txt": "-r ../base/requirements.txt\nb==1.0\n", "two/requirements.txt": "-r ../base/requirements.txt\n", "base/requirements.txt": "a==1.0\n"}
)

var singleCases = []singleCase{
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
	{pkg: "g:a", asks: []string{"g:a 1.1.0"},
		bulkCase: bulkCase{name: "Maven property two projects use, one project", files: sameInTwo, answers: twoIsOlder, file: "one/pom.xml",
			moves: []string{"one g:a 1.1.0", "two g:a 1.1.0"}}},
	{pkg: "x",
		bulkCase: bulkCase{name: "pnpm catalog, one project on an older Node.js", files: nodeCatalog, npm: nodeVersions,
			moves: []string{"a x ^2.0.0", "b x ^2.0.0"}}},
	{pkg: "x", asks: []string{"x 2.0.0"},
		bulkCase: bulkCase{name: "pnpm catalog, one project on an older Node.js, the other alone", files: nodeCatalog, npm: nodeVersions, file: "a/package.json",
			moves: []string{"a x ^2.0.0", "b x ^2.0.0"}}},
	{pkg: "x", all: true,
		bulkCase: bulkCase{name: "U on a pnpm catalog from one project", files: nodeCatalog, npm: nodeVersions, file: "a/package.json",
			moves: []string{"a x ^2.0.0", "b x ^2.0.0"}}},
	{pkg: "x", version: "3.0.0",
		bulkCase: bulkCase{name: "v on a pnpm catalog from one project", files: nodeCatalog, npm: nodeVersions, file: "a/package.json",
			moves: []string{"a x ^3.0.0", "b x ^3.0.0"}}},
	{pkg: "host", says: "plugin",
		bulkCase: bulkCase{name: "pnpm catalog, a peer beside it caps it, all projects", files: hostCatalog, npm: hostCapped}},
	{pkg: "host", asks: []string{"host 1.5.0"},
		bulkCase: bulkCase{name: "pnpm catalog, a peer beside it in the project left out caps it", files: hostCatalog, npm: hostCapped, file: "a/package.json",
			moves: []string{"a host ^1.5.0", "b host ^1.5.0"}}},
	{pkg: "plugin", asks: []string{"host 2.0.0"},
		bulkCase: bulkCase{name: "pnpm catalog, a peer it needs, all projects", files: pluginCatalog, npm: pluginNeeds,
			moves: []string{"a plugin ^2.0.0", "b host ^2.0.0", "b plugin ^2.0.0"}}},
	{pkg: "plugin", asks: []string{"plugin 1.5.0"},
		bulkCase: bulkCase{name: "pnpm catalog, a peer it needs in the project left out", files: pluginCatalog, npm: pluginNeeds, file: "a/package.json",
			moves: []string{"a plugin ^1.5.0", "b plugin ^1.5.0"}}},
	{pkg: "a",
		bulkCase: bulkCase{name: "Cargo workspace dependency, one crate on an older Rust", files: cargoWorkspace, answers: crateOlder,
			moves: []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}}},
	{pkg: "a", asks: []string{"a 2.0.0"},
		bulkCase: bulkCase{name: "Cargo workspace dependency, one crate alone", files: cargoWorkspace, answers: crateOlder, file: "one/Cargo.toml",
			moves: []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}}},
	{pkg: "a", asks: []string{"a 2.0.0"},
		bulkCase: bulkCase{name: "Cargo workspace dependency, the workspace alone", files: cargoWorkspace, answers: crateOlder, file: "Cargo.toml",
			moves: []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}}},
	{pkg: "a", asks: []string{"a 2.0"},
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
		bulkCase: bulkCase{name: "hold with a newer version inside", files: map[string]string{"one/Cargo.toml": crate("one", `a = "~1.0.0"`)},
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
		bulkCase: bulkCase{name: "npm peer that is held, itself", files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`)}, npm: peersHeld,
			moves: []string{"web host ~1.0.5"}}},
	{pkg: "host", asks: []string{"plugin 2.0.0"},
		bulkCase: bulkCase{name: "npm peer in one project of two", files: map[string]string{"one/package.json": packageJSON("one", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`), "two/package.json": packageJSON("two", `"devDependencies":{"host":"^1.0.0"}`)}, npm: peers,
			moves: []string{"one host ^2.0.0", "one plugin ^2.0.0", "two host ^2.0.0"}}},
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
	if !strings.Contains(got.said, tc.says) {
		wrong = append(wrong, who+" does not say "+tc.says)
	}
	return wrong
}

func TestSingleUpdatesWriteTheSameVersions(t *testing.T) {
	for _, tc := range singleCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			pressed, commanded := tc.pressed(t), tc.commanded(t)
			wrong := append(tc.check("the key", pressed), tc.check("the command", commanded)...)
			if len(wrong) > 0 {
				t.Errorf("%s\nthe key said: %s\nthe command said: %s", strings.Join(wrong, "\n"), pressed.said, commanded.said)
			}
		})
	}
}

// u gives packages that share a version definition the newest version all of
// them have, after a question that names the others; with none it writes
// nothing and says which package is in the way. update PACKAGE does the same
// outside NuGet, whose command settles on its own until it goes through the
// adapter.
func TestSingleUpdateGivesPackagesSharingAVersionOneTheyAllHave(t *testing.T) {
	for _, path := range []string{"u", "update"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range sharedVersionCases {
				if path == "update" && tc.nuget {
					continue
				}
				for _, v := range sharedVersionRuns {
					t.Run(tc.name+"/"+v.name, func(t *testing.T) {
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
					})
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
			cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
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

// The NuGet command passes the same limit without a word: it settles on its
// own (cli_linked.go), which this test records until it goes through the
// adapter.
func TestNuGetUpdateFilePassesALinkedProjectsLimitUnwarned(t *testing.T) {
	for _, layout := range []string{"T1", "T2"} {
		t.Run(layout, func(t *testing.T) {
			root := linkedCLIRoot(t, limitRefFiles(layout), limitFeed(true, true))
			sub := map[string]string{"T1": "T", "T2": "L"}[layout]
			_, _, stderr := runHermetic(t, "update", "Sub", "--project", root, "--file", filepath.Join(root, sub, sub+".csproj"))
			if got := limitRefVersionsIn(t, root); !strings.Contains(got, sub+" Sub 2.0.0") || strings.Contains(stderr, "Auto") {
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

// The question about what shares a version counts the packages, or for one
// package the projects, and update --file says which project each is in.
func TestTheQuestionNamesWhatSharesTheVersion(t *testing.T) {
	for _, tc := range []struct {
		bulkCase
		pkg         string
		shows, says []string
		project     string
	}{
		{bulkCase: bulkCase{files: sharedInTwo, answers: lackNewest, file: "one/pom.xml"}, pkg: "g:a",
			shows: []string{"Update 1 more package?", "g:a 1.1.0 also updates", "g:b  1.0.0 → 1.1.0  two"}, says: []string{"g:a 1.1.0 needs 1 more update", "g:b 1.0.0 -> 1.1.0 in two", "--include-needed"}, project: "two/pom.xml"},
		{bulkCase: bulkCase{files: nodeCatalog, npm: nodeVersions, file: "a/package.json"}, pkg: "x",
			shows: []string{"Update 1 more project?", "x 2.0.0 also updates", "x  1.0.0 → 2.0.0  b"}, says: []string{"x 1.0.0 -> 2.0.0 in b"}, project: "b/package.json"},
	} {
		t.Run(tc.pkg, func(t *testing.T) {
			tc.serve(t)
			root := tc.write(t)
			g := newGoldenApp(t, root, 200, 40)
			selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(tc.file)))
			g.m.focus = focusPackages
			g.selectPackage(tc.pkg)
			g.press("u")
			if !g.m.confirmUpdate.active {
				t.Fatalf("asked nothing: %s", g.m.ctx.StatusLine)
			}
			box := text.Strip(g.m.confirmUpdate.Render())
			for _, want := range tc.shows {
				if !strings.Contains(box, want) {
					t.Errorf("the question lacks %q:\n%s", want, box)
				}
			}
			code, stdout, _ := runHermetic(t, "update", tc.pkg, "--project", root, "--file", filepath.Join(root, filepath.FromSlash(tc.file)), "--format", "json")
			doc := decodePlan(t, stdout)
			if code != ExitRefused || doc.Error == nil || len(doc.AlsoUpdates) != 1 {
				t.Fatalf("exit %d\n%s", code, stdout)
			}
			for _, want := range tc.says {
				if !strings.Contains(*doc.Error, want) {
					t.Errorf("the refusal lacks %q: %s", want, *doc.Error)
				}
			}
			if got := doc.AlsoUpdates[0].ProjectPath; got != filepath.Join(root, filepath.FromSlash(tc.project)) {
				t.Errorf("projectPath %q", got)
			}
		})
	}
}
