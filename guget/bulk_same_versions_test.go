package main

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// Ctrl+U and update without PACKAGE are given the same workspace, and should
// leave every declaration of it at the same version.

// answeringAdapter is a real adapter with the test's answers in place of a
// registry's: versions by package name, or by "folder package" where one
// project gets an answer of its own, or by "folder package role" where one of
// its sections does.
type answeringAdapter struct {
	ecosystem.Adapter
	answers map[string]ecosystem.Assessment
	// readOnly are the declarations, "folder package", guget cannot edit, and
	// references the folders each folder's project builds against.
	readOnly   []string
	references map[string][]string
}

func (a *answeringAdapter) Load(root string, files []string) ([]ecosystem.Project, []string) {
	projects, warnings := a.Adapter.Load(root, files)
	for i := range projects {
		p := &projects[i]
		dir := filepath.Base(filepath.Dir(p.Manifest))
		for j := range p.Dependencies {
			if slices.Contains(a.readOnly, dir+" "+p.Dependencies[j].Name) {
				p.Dependencies[j].Edit = ecosystem.EditSupport{Reason: "a script sets it"}
			}
		}
		for _, other := range projects {
			if slices.Contains(a.references[dir], filepath.Base(filepath.Dir(other.Manifest))) {
				p.References = append(p.References, other.Manifest)
			}
		}
	}
	return projects, warnings
}

func (a *answeringAdapter) Assess(_ context.Context, projects []ecosystem.Project, emit func(project, dep int, a ecosystem.Assessment)) {
	for i, project := range projects {
		for j, d := range project.Dependencies {
			dir := filepath.Base(filepath.Dir(project.Manifest))
			answer, ok := a.answers[dir+" "+d.Name+" "+string(d.Role)]
			if !ok {
				answer, ok = a.answers[dir+" "+d.Name]
			}
			if !ok {
				answer, ok = a.answers[d.Name]
			}
			if !ok {
				answer.Err = d.Name + ": not found"
			}
			emit(i, j, answer)
		}
	}
}

// listing is a registry's answer of versions, newest first; one ending in
// "!" is not for the project's platform.
func listing(versions ...string) ecosystem.Assessment {
	var a ecosystem.Assessment
	for _, v := range versions {
		name, unusable := strings.CutSuffix(v, "!")
		pv := ecosystem.PublishedVersion{Version: name, Prerelease: strings.Contains(name, "-")}
		if unusable {
			pv.Compat = ecosystem.Incompatible
		}
		a.Versions = append(a.Versions, pv)
	}
	return a
}

func unanswered(a ecosystem.Assessment) ecosystem.Assessment {
	a.Unanswered = []ecosystem.SourceProblem{{Source: "https://corp.example/", Err: "connection refused"}}
	return a
}

// bulkCase is a workspace both paths update.
type bulkCase struct {
	name  string
	files map[string]string
	// npm serves the npm packages, and goMods and goLatest the Go modules;
	// answers are the other ecosystems' packages.
	npm              peerDocs
	goMods, goLatest map[string]string
	answers          map[string]ecosystem.Assessment
	readOnly         []string
	references       map[string][]string
	// file is the one project to update; empty updates all of them. only is the
	// one ecosystem the list shows (e) and --ecosystem names.
	file   string
	only   ecosystem.ID
	policy string
	// feeds are the .NET packages by feed, whose URL "FEED:" and its name
	// stand for in files.
	feeds map[string][]goldenFeedPackage
	// said are texts both say.
	said []string
	// moves are the declarations Ctrl+U leaves at another version, sorted,
	// as "folder package spec". update leaves the same ones there.
	moves []string
}

func (tc bulkCase) write(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	for name, content := range tc.files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	return root
}

func (tc *bulkCase) serve(t *testing.T) {
	t.Helper()
	isolateNuGetUser(t)
	if tc.feeds != nil {
		files := map[string]string{"NuGet.Config": nugetConfig}
		maps.Copy(files, tc.files)
		urls := map[string]string{}
		for name, packages := range tc.feeds {
			urls["FEED:"+name] = newGoldenFeed(t, packages, false).indexURL()
		}
		for name, content := range files {
			files[name] = nugetSource.ReplaceAllStringFunc(content, func(at string) string { return urls[at] })
		}
		tc.files = files
	}
	isolateEcosystemHome(t)
	t.Setenv("GRADLE_USER_HOME", t.TempDir())
	t.Setenv("MAVEN_HOME", "")
	t.Setenv("M2_HOME", "")
	resetEcosystemsAfter(t)
	npmRegistryWith(t, tc.npm)
	serveGoModules(t, tc.goMods, tc.goLatest)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		switch a.ID() {
		case ecosystem.Maven, ecosystem.Cargo, ecosystem.PyPI, ecosystem.LibMan:
			return &answeringAdapter{Adapter: a, answers: tc.answers, readOnly: tc.readOnly, references: tc.references}
		}
		return a
	})
}

// nugetVersion is a version written in an MSBuild file: of a package, or of a
// property whose name ends in V.
var nugetVersion = regexp.MustCompile(`(?:Include|Update)="([^"]+)" Version(?:Override)?="([^"$]+)"|<(\w*V)>([^<]+)<`)

// declaredIn are the declarations of the workspace at root, sorted, as
// "folder package spec". For .NET it is "file package spec", and the file's
// properties.
func declaredIn(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, file := range files {
		if ext := filepath.Ext(file); ext == ".csproj" || ext == ".props" {
			for _, m := range nugetVersion.FindAllStringSubmatch(readFile(t, file), -1) {
				out = append(out, filepath.Base(file)+" "+m[1]+m[3]+" "+m[2]+m[4])
			}
		}
	}
	adapters := cliEcosystemAdapters()
	load := loadEcosystemProjects(root, adapters, files, nil, false)
	for i := range adapters {
		for _, p := range load.projects[i] {
			for _, d := range p.Dependencies {
				out = append(out, filepath.Base(filepath.Dir(p.Manifest))+" "+d.Name+" "+cmp.Or(d.EffectiveSpec, d.Spec))
			}
		}
	}
	slices.Sort(out)
	return out
}

// movedIn are the declarations of root that are not in before, and the moves
// that wait for a restore, given as "package version".
func movedIn(t *testing.T, root string, before []string, waiting []string) []string {
	t.Helper()
	out := slices.DeleteFunc(declaredIn(t, root), func(d string) bool { return slices.Contains(before, d) })
	for _, move := range waiting {
		out = append(out, "waits "+move)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ctrlUMoves is what Ctrl+U changes in tc's workspace.
func (tc bulkCase) ctrlUMoves(t *testing.T) (moves []string, said string) {
	t.Helper()
	root := tc.write(t)
	before := declaredIn(t, root)
	g := newGoldenAppWith(t, root, 160, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true, UpdateTarget: tc.policy})
	captureAppLog(t, g)
	if tc.file == "" {
		g.selectProject("All Projects")
	} else {
		selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(tc.file)))
	}
	for range ecosystemOrder {
		if g.m.eco.filter != tc.only {
			g.m.cycleEcosystemFilter(1)
		}
	}
	if g.m.eco.filter != tc.only {
		t.Fatalf("the list shows %q, not %q", g.m.eco.filter, tc.only)
	}
	g.m.focus = focusPackages
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	g.settle()
	said = g.m.ctx.StatusLine
	if g.m.confirmShown.active {
		g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
		g.pumpUntil("the run", hangLimit, func() bool { return g.m.shown == nil })
		g.settle()
		said = g.m.ctx.StatusLine
	}
	var waiting []string
	for _, move := range g.m.eco.moves {
		waiting = append(waiting, move.name+" "+move.version)
	}
	return movedIn(t, root, before, waiting), said + "\n" + g.logged()
}

// updateMoves is what update without PACKAGE changes in tc's workspace; its
// dry run lists the same changes.
func (tc bulkCase) updateMoves(t *testing.T) (moves []string, said string) {
	t.Helper()
	root := tc.write(t)
	before := declaredIn(t, root)
	args := []string{"update", "--project", root, "--format", "json"}
	if tc.file != "" {
		args = append(args, "--file", filepath.Join(root, filepath.FromSlash(tc.file)))
	}
	if tc.only != "" {
		args = append(args, "--ecosystem", string(tc.only))
	}
	if tc.policy != "" {
		args = append(args, "--update-target", tc.policy)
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
	return movedIn(t, root, before, waiting), stderr
}

func pom(properties string, dependencies ...string) string {
	s := "<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>\n<properties>" + properties + "</properties>\n<dependencies>\n"
	for _, d := range dependencies {
		name, version, _ := strings.Cut(d, " ")
		s += "  <dependency><groupId>g</groupId><artifactId>" + name + "</artifactId><version>" + version + "</version></dependency>\n"
	}
	return s + "</dependencies></project>\n"
}

func crate(name string, dependencies ...string) string {
	return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\n\n[dependencies]\n" + strings.Join(dependencies, "\n") + "\n"
}

func packageJSON(name, rest string) string { return `{"name":"` + name + `",` + rest + `}` }

const (
	catalogOfTwo = "packages:\n  - a\n  - b\ncatalog:\n"
	node18       = `"engines":{"node":">=18"},`
	needsNode22  = `},"engines":{"node":">=22"`
	parentPOM    = "<project><groupId>g</groupId><artifactId>parent</artifactId><version>1</version><packaging>pom</packaging>\n<properties><shared>1.0.0</shared></properties>\n<modules><module>one</module><module>two</module></modules></project>\n"
)

func childPOM(name string, dependencies ...string) string {
	return strings.Replace(pom("", dependencies...), "<groupId>g</groupId><artifactId>app</artifactId><version>1</version>",
		"<parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent><artifactId>"+name+"</artifactId>", 1)
}

var bulkCases = []bulkCase{
	{name: "npm ranges and exact versions",
		files: map[string]string{"web/package.json": packageJSON("web", `"dependencies":{"a":"^1.0.0","b":"1.0.0","c":"^2.0.0","held":"~1.0.0","stuck":"~1.0.0"}`)},
		npm: peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}, "b": {{"1.0.0", ""}, {"1.3.0", ""}}, "c": {{"2.0.0", ""}},
			"held": {{"1.0.0", ""}, {"1.0.5", ""}, {"3.0.0", ""}}, "stuck": {{"1.0.0", ""}, {"3.0.0", ""}}},
		moves: []string{"web a ^2.0.0", "web b 1.3.0", "web held ~1.0.5"}},
	{name: "npm package in two sections, one held",
		files: map[string]string{"web/package.json": packageJSON("web", `"dependencies":{"a":"~1.0.0"},"devDependencies":{"a":"^1.0.0"}`)},
		npm:   peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"web a ^2.0.0"}},
	{name: "npm package held back by one that comes down in the same run",
		files: map[string]string{"web/package.json": packageJSON("web", node18+`"dependencies":{"next":"13.0.0","react":"17.0.2"}`)},
		npm:   nextAndReact,
		moves: []string{"web next 13.5.0", "web react 18.3.0"}, said: []string{"stops at 18.3.0 in web, not 19.0.0"}},
	{name: "npm packages that need each other and a third below its newest",
		files: map[string]string{"web/package.json": packageJSON("web", `"dependencies":{"a":"1.0.0","b":"1.0.0","c":"1.0.0"}`)},
		npm: peerDocs{
			"a": {{"1.0.0", `"b":"^1.0.0"`}, {"2.0.0", ""}, {"3.0.0", ""}, {"4.0.0", `"c":"^3.0.0"`}},
			"b": {{"1.0.0", `"a":"^1.0.0"`}, {"2.0.0", `"c":"1.0.0 - 2.0.0"`}, {"3.0.0", `"c":"^4.0.0"`}, {"4.0.0", ""}, {"5.0.0", ""}},
			"c": {{"1.0.0", `"a":"1.0.0 - 2.0.0","b":"^1.0.0"`}, {"2.0.0", `"b":">=3.0.0"`}, {"3.0.0", ""}, {"4.0.0", `"a":"^2.0.0","b":"2.0.0 - 3.0.0"`}}},
		moves: []string{"web a 4.0.0", "web b 5.0.0", "web c 3.0.0"}, said: []string{"stops at 3.0.0 in web, not 4.0.0"}},
	{name: "Cargo pins and holds",
		files: map[string]string{"one/Cargo.toml": crate("one", `a = "=1.0.0"`, `b = "~1.0.0"`, `c = "~1.0.0"`, `d = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"a": listing("1.2.0", "1.0.0"), "b": listing("2.0.0", "1.0.0"), "c": listing("2.0.0", "1.0.4", "1.0.0"),
			"d": listing("2.0.0", "1.0.0")},
		moves: []string{"one c ~1.0.4", "one d 2.0.0"}},
	{name: "pinned in one project, not in the other",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "=1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
		moves:   []string{"two a 2.0.0"}},
	{name: "read-only in the first project",
		files:    map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`, `b = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers:  map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0"), "b": listing("2.0.0", "1.0.0")},
		readOnly: []string{"one a"},
		moves:    []string{"one b 2.0.0", "two a 2.0.0"}},
	{name: "read-only in the second project",
		files:    map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers:  map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
		readOnly: []string{"two a"},
		moves:    []string{"one a 2.0.0"}},
	{name: "each project its own platform",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"one a": listing("3.0.0", "2.0.0", "1.0.0"), "two a": listing("3.0.0!", "2.0.0", "1.0.0")},
		moves:   []string{"one a 3.0.0", "two a 2.0.0"}},
	{name: "prerelease line",
		files: map[string]string{"one/Cargo.toml": crate("one", `a = "2.0.0-rc.1"`, `b = "2.0.0-rc.1"`, `c = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0.0-rc.3", "2.0.0-rc.1", "1.0.0"), "b": listing("3.0.0-rc.1", "2.0.0", "2.0.0-rc.1"),
			"c": listing("2.0.0-rc.1", "1.1.0", "1.0.0")},
		moves: []string{"one a 2.0.0-rc.3", "one b 2.0.0", "one c 1.1.0"}},
	{name: "no answer",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`, `b = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"b": listing("2.0.0", "1.0.0")},
		moves:   []string{"one b 2.0.0"}},
	{name: "no answer for the first project",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"one a": {Err: "a: not found"}, "a": listing("2.0.0", "1.0.0")}},
	{name: "no answer for the second project",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"two a": {Err: "a: not found"}, "a": listing("2.0.0", "1.0.0")}},
	{name: "one source of one project did not answer",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`, `b = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"two a": unanswered(listing("2.0.0", "1.0.0")), "a": listing("2.0.0", "1.0.0"), "b": listing("2.0.0", "1.0.0")},
		moves:   []string{"one b 2.0.0"}},
	{name: "Maven property, one lacks the newest",
		files:   map[string]string{"one/pom.xml": pom("<shared>1.0.0</shared>", "a ${shared}", "b ${shared}")},
		answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.1.0", "1.0.0"), "g:b": listing("1.3.0", "1.1.0", "1.0.0")},
		moves:   []string{"one g:a 1.1.0", "one g:b 1.1.0"}},
	{name: "Maven property, nothing newer in common",
		files:   map[string]string{"one/pom.xml": pom("<shared>1.0.0</shared>", "a ${shared}", "b ${shared}")},
		answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0"), "g:b": listing("1.3.0", "1.0.0")}},
	{name: "Maven property, one read-only",
		files:    map[string]string{"one/pom.xml": pom("<shared>1.0.0</shared>", "a ${shared}", "b ${shared}")},
		answers:  map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0"), "g:b": listing("1.2.0", "1.0.0")},
		readOnly: []string{"one g:b"},
		moves:    []string{"one g:a 1.2.0", "one g:b 1.2.0"}},
	{name: "Maven property, one without an answer",
		files:   map[string]string{"one/pom.xml": pom("<shared>1.0.0</shared>", "a ${shared}", "b ${shared}")},
		answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0")}},
	{name: "Maven property of another project, one project",
		files: map[string]string{"pom.xml": parentPOM, "one/pom.xml": childPOM("one", "a ${shared}"), "two/pom.xml": childPOM("two", "b ${shared}")},
		file:  "one/pom.xml", answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.1.0", "1.0.0"), "g:b": listing("1.1.0", "1.0.0")},
		moves: []string{"one g:a 1.1.0", "two g:b 1.1.0"}},
	{name: "Maven property, one version each project can use",
		files: map[string]string{"pom.xml": parentPOM, "one/pom.xml": childPOM("one", "a ${shared}"), "two/pom.xml": childPOM("two", "a ${shared}")},
		answers: map[string]ecosystem.Assessment{"one g:a": listing("1.2.0", "1.1.0", "1.0.0"),
			"two g:a": listing("1.2.0!", "1.1.0", "1.0.0")},
		moves: []string{"one g:a 1.1.0", "two g:a 1.1.0"}},
	{name: "linked projects",
		files:      map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers:    map[string]ecosystem.Assessment{"one a": listing("3.0.0!", "2.0.0", "1.0.0"), "two a": listing("3.0.0", "2.0.0", "1.0.0")},
		references: map[string][]string{"one": {"two"}},
		moves:      []string{"one a 2.0.0", "two a 2.0.0"}},
	{name: "linked projects, one pinned",
		files:      map[string]string{"one/Cargo.toml": crate("one", `a = "=1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers:    map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
		references: map[string][]string{"one": {"two"}}},
	{name: "linked projects, one held",
		files:      map[string]string{"one/Cargo.toml": crate("one", `a = "~1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers:    map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.5", "1.0.0")},
		references: map[string][]string{"one": {"two"}},
		moves:      []string{"one a ~1.0.5", "two a 1.0.5"}},
	{name: "linked projects, one read-only",
		files:      map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers:    map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
		references: map[string][]string{"one": {"two"}}, readOnly: []string{"one a"}},
	{name: "linked projects, one of them only",
		files: map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		file:  "two/Cargo.toml", answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
		references: map[string][]string{"one": {"two"}},
		moves:      []string{"two a 2.0.0"}},
	{name: "npm peer that moves far enough",
		files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`)},
		npm:   peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}},
		moves: []string{"web host ^2.0.0", "web plugin ^2.0.0"}},
	{name: "npm peer that does not move far enough",
		files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`)},
		npm:   peerDocs{"host": {{"1.0.0", ""}, {"1.0.5", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}},
		moves: []string{"web host ~1.0.5"}},
	{name: "npm peer that caps",
		files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`)},
		npm:   hostCapped, moves: []string{"web host ^1.5.0"}},
	{name: "npm peer that caps inside a hold",
		files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`)},
		npm:   hostHeldCapped, moves: []string{"web host ~1.0.3"}},
	{name: "npm peer it needs that is held",
		files: map[string]string{"web/package.json": packageJSON("web", `"dependencies":{"plugin":"^1.0.0","host":"~1.0.0"}`)},
		npm:   pluginNeeds, moves: []string{"web plugin ^1.5.0"}},
	{name: "npm peer that caps, under stable", policy: "stable",
		files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`)},
		npm:   peerDocs{"host": {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}}}},
	{name: "npm peers that clash",
		files: map[string]string{"web/package.json": packageJSON("web", `"devDependencies":{"typescript":"^5.3.0","eslint":"^7.0.0"}`)},
		npm:   peerDocs{"typescript": {{"5.3.0", ""}, {"7.1.0", ""}}, "eslint": {{"7.0.0", ""}, {"8.7.0", `"typescript":"<6.1.0"`}}},
		moves: []string{"web eslint ^8.7.0"}},
	{name: "npm peer in one project of two",
		files: map[string]string{"one/package.json": packageJSON("one", `"devDependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`), "two/package.json": packageJSON("two", `"devDependencies":{"host":"^1.0.0","plugin":"^1.0.0"}`)},
		npm:   peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}},
		moves: []string{"two host ^2.0.0", "two plugin ^2.0.0"}},
	{name: "pnpm catalog, one project on an older Node.js",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  x: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"x":"catalog:"}`), "b/package.json": packageJSON("b", node18+`"dependencies":{"x":"catalog:"}`)},
		npm:   peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}, {"3.0.0", needsNode22}}},
		moves: []string{"a x ^2.0.0", "b x ^2.0.0"}},
	{name: "pnpm catalog, one project on an older Node.js, the other alone", file: "a/package.json",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  x: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"x":"catalog:"}`), "b/package.json": packageJSON("b", node18+`"dependencies":{"x":"catalog:"}`)},
		npm:   peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}, {"3.0.0", needsNode22}}},
		moves: []string{"a x ^2.0.0", "b x ^2.0.0"}},
	{name: "pnpm catalog, a peer beside it in the other project",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  host: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"host":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"host":"catalog:","plugin":"^1.0.0"}`)},
		npm:   peerDocs{"host": {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}}},
		moves: []string{"a host ^1.5.0", "b host ^1.5.0"}},
	{name: "pnpm catalog, a peer beside it in the first project",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  host: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"host":"catalog:","plugin":"^1.0.0"}`), "b/package.json": packageJSON("b", `"dependencies":{"host":"catalog:"}`)},
		npm: hostCapped, moves: []string{"a host ^1.5.0", "b host ^1.5.0"}},
	{name: "pnpm catalog, a peer beside it that allows nothing newer", files: hostCatalog,
		npm: peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": hostCapped["plugin"]}},
	{name: "pnpm catalog, a peer beside it, under stable", files: hostCatalog, npm: hostCapped, policy: "stable"},
	{name: "pnpm catalog, a peer it needs that is held",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  plugin: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"plugin":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"plugin":"catalog:","host":"~1.0.0"}`)},
		npm: pluginNeeds, moves: []string{"a plugin ^1.5.0", "b plugin ^1.5.0"}},
	{name: "pnpm catalog, a peer it needs that moves", files: pluginCatalog, npm: pluginNeeds,
		moves: []string{"a plugin ^2.0.0", "b host ^2.0.0", "b plugin ^2.0.0"}},
	{name: "pnpm catalog, a peer beside it in the project left out", file: "a/package.json",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  host: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"host":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"host":"catalog:","plugin":"^1.0.0"}`)},
		npm:   peerDocs{"host": {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}}},
		moves: []string{"a host ^1.5.0", "b host ^1.5.0"}},
	{name: "pnpm catalog, a peer beside it in the project left out, under stable", file: "a/package.json", policy: "stable",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  host: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"host":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"host":"catalog:","plugin":"^1.0.0"}`)},
		npm: peerDocs{"host": {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}}}},
	{name: "pnpm catalog, a peer it needs in the project left out", file: "a/package.json",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  plugin: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"plugin":"catalog:"}`), "b/package.json": packageJSON("b", `"dependencies":{"plugin":"catalog:","host":"^1.0.0"}`)},
		npm:   peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", ""}, {"1.5.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}},
		moves: []string{"a plugin ^1.5.0", "b plugin ^1.5.0"}},
	{name: "Go modules, one listed for another",
		files:    map[string]string{"one/go.mod": "module example.com/one\n\ngo 1.21\n\nrequire example.com/a v1.0.0\n\nrequire example.com/b v1.0.0 // indirect\n"},
		goMods:   map[string]string{"a@v1.0.0": "module example.com/a\n", "a@v1.1.0": "module example.com/a\n", "b@v1.0.0": "module example.com/b\n", "b@v1.1.0": "module example.com/b\n"},
		goLatest: map[string]string{"a": "v1.1.0", "b": "v1.1.0"},
		moves:    []string{"one example.com/a v1.1.0", "one example.com/b v1.1.0"}},
	{name: "Go module direct in one project and indirect in another",
		files: map[string]string{"one/go.mod": "module example.com/one\n\ngo 1.21\n\nrequire example.com/b v1.0.0\n",
			"two/go.mod": "module example.com/two\n\ngo 1.21\n\nrequire example.com/b v1.0.0 // indirect\n"},
		goMods:   map[string]string{"b@v1.0.0": "module example.com/b\n", "b@v1.1.0": "module example.com/b\n"},
		goLatest: map[string]string{"b": "v1.1.0"},
		moves:    []string{"one example.com/b v1.1.0", "two example.com/b v1.1.0"}},
	{name: "Maven property held in one project, the package alone in another",
		files:   map[string]string{"one/pom.xml": pom("<shared>1.0.0</shared>", "a ${shared}", "b ${shared}"), "two/pom.xml": pom("", "a 1.0.0")},
		answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0"), "g:b": listing("1.3.0", "1.0.0")},
		moves:   []string{"two g:a 1.2.0"}},
	{name: "Maven property lowered in one project, the package alone in another",
		files:   map[string]string{"one/pom.xml": pom("<shared>1.0.0</shared>", "a ${shared}", "b ${shared}"), "two/pom.xml": pom("", "a 1.0.0")},
		answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.1.0", "1.0.0"), "g:b": listing("1.3.0", "1.1.0", "1.0.0")},
		moves:   []string{"one g:a 1.1.0", "one g:b 1.1.0", "two g:a 1.2.0"}},
	{name: "Maven property, no answer for one in the other project, one project",
		files: map[string]string{"pom.xml": parentPOM, "one/pom.xml": childPOM("one", "a ${shared}"), "two/pom.xml": childPOM("two", "b ${shared}")},
		file:  "one/pom.xml", answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.1.0", "1.0.0")}},
	{name: "Maven property, one version each project can use, one project",
		files: map[string]string{"pom.xml": parentPOM, "one/pom.xml": childPOM("one", "a ${shared}"), "two/pom.xml": childPOM("two", "a ${shared}")},
		file:  "one/pom.xml", answers: map[string]ecosystem.Assessment{"one g:a": listing("1.2.0", "1.1.0", "1.0.0"),
			"two g:a": listing("1.2.0!", "1.1.0", "1.0.0")},
		moves: []string{"one g:a 1.1.0", "two g:a 1.1.0"}},
	{name: "registries with no version in common",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "4.0.0"`)},
		answers: map[string]ecosystem.Assessment{"one a": listing("2.0.0", "1.0.0"), "two a": listing("5.0.0", "4.0.0")},
		moves:   []string{"one a 2.0.0", "two a 5.0.0"}},
	{name: "from a path in the first project",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = { path = "../a" }`), "two/Cargo.toml": crate("two", `a = "1.0.0"`), "a/Cargo.toml": crate("a")},
		answers: map[string]ecosystem.Assessment{"one a": {}, "a": listing("2.0.0", "1.0.0")},
		moves:   []string{"two a 2.0.0"}},
	{name: "from the workspace in the first npm project",
		files: map[string]string{"one/package.json": packageJSON("one", `"dependencies":{"x":"file:../x"}`), "two/package.json": packageJSON("two", `"dependencies":{"x":"^1.0.0"}`), "x/package.json": `{"name":"x","version":"1.0.0"}`},
		npm:   peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"two x ^2.0.0"}},
	{name: "Cargo workspace dependency, one crate on an older Rust",
		files: map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"one\", \"two\"]\n\n[workspace.dependencies]\na = \"1.0.0\"\n",
			"one/Cargo.toml": crate("one", `a = { workspace = true }`), "two/Cargo.toml": crate("two", `a = { workspace = true }`)},
		answers: map[string]ecosystem.Assessment{"two a": listing("3.0.0!", "2.0.0", "1.0.0"), "a": listing("3.0.0", "2.0.0", "1.0.0")},
		moves:   []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}},
	{name: "Cargo workspace dependency, one crate on an older Rust, the other alone", file: "one/Cargo.toml",
		files: map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"one\", \"two\"]\n\n[workspace.dependencies]\na = \"1.0.0\"\n",
			"one/Cargo.toml": crate("one", `a = { workspace = true }`), "two/Cargo.toml": crate("two", `a = { workspace = true }`)},
		answers: map[string]ecosystem.Assessment{"two a": listing("3.0.0!", "2.0.0", "1.0.0"), "a": listing("3.0.0", "2.0.0", "1.0.0")},
		moves:   []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}},
	{name: "from a path in the second project",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "two/Cargo.toml": crate("two", `a = { path = "../a" }`), "a/Cargo.toml": crate("a")},
		answers: map[string]ecosystem.Assessment{"two a": {}, "a": listing("2.0.0", "1.0.0")},
		moves:   []string{"one a 2.0.0"}},
	{name: "from the workspace in the second npm project",
		files: map[string]string{"one/package.json": packageJSON("one", `"dependencies":{"x":"^1.0.0"}`), "two/package.json": packageJSON("two", `"dependencies":{"x":"file:../x"}`), "x/package.json": `{"name":"x","version":"1.0.0"}`},
		npm:   peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"one x ^2.0.0"}},
	{name: "one source of the first project did not answer",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`, `b = "1.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"one a": unanswered(listing("2.0.0", "1.0.0")), "a": listing("2.0.0", "1.0.0"), "b": listing("2.0.0", "1.0.0")},
		moves:   []string{"one b 2.0.0"}},
	{name: "pnpm catalog, a package that cannot be read beside it in the project left out", file: "a/package.json",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  x: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"x":"catalog:","y":"^1.0.0"}`), "b/package.json": packageJSON("b", `"dependencies":{"x":"catalog:","gone":"^1.0.0"}`)},
		npm:   peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}}, "y": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"a y ^2.0.0"}},
	{name: "pnpm catalog, a package that cannot be read beside it",
		files: map[string]string{"package.json": `{"name":"root"}`, "pnpm-workspace.yaml": catalogOfTwo + "  x: ^1.0.0\n",
			"a/package.json": packageJSON("a", `"dependencies":{"x":"catalog:","y":"^1.0.0"}`), "b/package.json": packageJSON("b", `"dependencies":{"x":"catalog:","gone":"^1.0.0"}`)},
		npm:   peerDocs{"x": {{"1.0.0", ""}, {"2.0.0", ""}}, "y": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"a y ^2.0.0"}},
	{name: "Cargo workspace dependency, no answer for the crate left out", file: "one/Cargo.toml", files: cargoWorkspaceB, answers: twoFails,
		moves: []string{"one b 2.0.0"}},
	{name: "Cargo workspace dependency, no answer for one crate", files: cargoWorkspaceB, answers: twoFails, moves: []string{"one b 2.0.0"}},
	{name: "Cargo workspace dependency, one source did not answer for the crate left out", file: "one/Cargo.toml", files: cargoWorkspaceB,
		answers: map[string]ecosystem.Assessment{"two a": unanswered(listing("2.0.0", "1.0.0")), "a": listing("2.0.0", "1.0.0"), "b": listing("2.0.0", "1.0.0")},
		moves:   []string{"one b 2.0.0"}},
	{name: "Maven property, one source did not answer for the package beside it", files: sharedInTwo, file: "one/pom.xml",
		answers: map[string]ecosystem.Assessment{"g:a": listing("1.2.0", "1.0.0"), "g:b": unanswered(listing("1.2.0", "1.0.0"))}},
	{name: "Cargo workspace dependency, the workspace alone", file: "Cargo.toml",
		files: map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"one\", \"two\"]\n\n[workspace.dependencies]\na = \"1.0.0\"\n",
			"one/Cargo.toml": crate("one", `a = { workspace = true }`), "two/Cargo.toml": crate("two", `a = { workspace = true }`)},
		answers: map[string]ecosystem.Assessment{"two a": listing("3.0.0!", "2.0.0", "1.0.0"), "a": listing("3.0.0", "2.0.0", "1.0.0")},
		moves:   []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}},
	{name: "Cargo workspace dependency in the workspace's own crate",
		files: map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"two\"]\n\n[workspace.dependencies]\na = \"1.0.0\"\n\n" + crate("root", `a = { workspace = true }`),
			"two/Cargo.toml": crate("two", `a = { workspace = true }`)},
		answers: map[string]ecosystem.Assessment{"two a": listing("3.0.0!", "2.0.0", "1.0.0"), "a": listing("3.0.0", "2.0.0", "1.0.0")},
		moves:   []string{"root a 2.0.0", "two a 2.0.0"}},
	{name: "requirements file two others include",
		files:   map[string]string{"one/requirements.txt": "-r ../base/requirements.txt\nb==1.0\n", "two/requirements.txt": "-r ../base/requirements.txt\nb===1.0\n", "base/requirements.txt": "a==1.0\n"},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0", "1.0"), "b": listing("2.0", "1.0")},
		moves:   []string{"base a ==2.0", "one a ==2.0", "one b ==2.0", "two a ==2.0"}},
	// Which declarations each side has in scope, by role.
	{name: "npm sections",
		files: map[string]string{"web/package.json": packageJSON("web", `"dependencies":{"a":"^1.0.0"},"devDependencies":{"b":"^1.0.0"},"peerDependencies":{"c":"^1.0.0"},"optionalDependencies":{"d":"^1.0.0"}`)},
		npm:   peerDocs{"a": npmTwoMajors, "b": npmTwoMajors, "c": npmTwoMajors, "d": npmTwoMajors},
		moves: []string{"web a ^2.0.0", "web b ^2.0.0", "web d ^2.0.0"}},
	{name: "Cargo sections",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`, `b = { version = "1.0.0", optional = true }`) + "\n[dev-dependencies]\nc = \"1.0.0\"\n\n[build-dependencies]\nd = \"1.0.0\"\n"},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0"), "b": listing("2.0.0", "1.0.0"), "c": listing("2.0.0", "1.0.0"), "d": listing("2.0.0", "1.0.0")},
		moves:   []string{"one a 2.0.0", "one b 2.0.0", "one c 2.0.0", "one d 2.0.0"}},
	{name: "Python sections",
		files:   map[string]string{"one/pyproject.toml": "[build-system]\nrequires = [\"d==1.0\"]\n\n[project]\nname = \"one\"\nversion = \"1\"\ndependencies = [\"a==1.0\"]\n\n[project.optional-dependencies]\nx = [\"b==1.0\"]\n\n[dependency-groups]\ndev = [\"c==1.0\"]\n"},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0", "1.0"), "b": listing("2.0", "1.0"), "c": listing("2.0", "1.0"), "d": listing("2.0", "1.0")},
		moves:   []string{"one a ==2.0", "one b ==2.0", "one c ==2.0", "one d ==2.0"}},
	{name: "Maven parent, managed, BOM, provided, test and plugin",
		files:   map[string]string{"one/pom.xml": mavenRoles},
		answers: map[string]ecosystem.Assessment{"g:up": listing("2.0.0", "1.0.0"), "g:managed": listing("2.0.0", "1.0.0"), "g:bom": listing("2.0.0", "1.0.0"), "g:provided": listing("2.0.0", "1.0.0"), "g:test": listing("2.0.0", "1.0.0"), "g:plugin": listing("2.0.0", "1.0.0")},
		moves:   []string{"one g:bom 2.0.0", "one g:managed 2.0.0", "one g:plugin 2.0.0", "one g:provided 2.0.0", "one g:test 2.0.0", "one g:up 2.0.0"}},
	{name: "LibMan library and a vendored copy", only: ecosystem.LibMan,
		files: map[string]string{"one/libman.json": `{"version":"1.0","defaultProvider":"cdnjs","libraries":[{"library":"jquery@3.6.0","destination":"wwwroot/lib/jq"}]}`,
			"two/two.csproj":                           `<Project Sdk="Microsoft.NET.Sdk.Web"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
			"two/wwwroot/lib/jquery/dist/jquery.js":    "/*! jQuery v3.5.0 */\n",
			"two/wwwroot/lib/jquery/dist/package.json": "{}\n"},
		answers: map[string]ecosystem.Assessment{"jquery": listing("3.7.0", "3.6.0", "3.5.0")},
		moves:   []string{"one jquery 3.7.0"}},
	{name: "one ecosystem of two", only: ecosystem.Cargo,
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`), "web/package.json": packageJSON("web", `"dependencies":{"a":"^1.0.0"}`)},
		npm:     peerDocs{"a": npmTwoMajors},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
		moves:   []string{"one a 2.0.0"}},
	{name: "pinned, held and read-only in one project", file: "one/Cargo.toml", readOnly: []string{"one d"},
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "=1.0.0"`, `b = "~1.0.0"`, `c = "1.0.0"`, `d = "1.0.0"`), "two/Cargo.toml": crate("two", `c = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0"), "b": listing("2.0.0", "1.0.0"), "c": listing("2.0.0", "1.0.0"), "d": listing("2.0.0", "1.0.0")},
		moves:   []string{"one c 2.0.0"}},
	{name: "one of two sections pinned, one project", file: "one/Cargo.toml",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "=1.0.0"`) + "\n[dev-dependencies]\na = \"1.0.0\"\n"},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
		moves:   []string{"one a 2.0.0"}},
	{name: "no answer for one of two sections", files: twoSections, answers: devFails},
	{name: "no answer for one of two sections, one project", file: "one/Cargo.toml", files: twoSections, answers: devFails},
	{name: "Go module only listed for another, one project", file: "two/go.mod",
		files: map[string]string{"one/go.mod": "module example.com/one\n\ngo 1.21\n\nrequire example.com/b v1.0.0\n",
			"two/go.mod": "module example.com/two\n\ngo 1.21\n\nrequire example.com/b v1.0.0 // indirect\n"},
		goMods:   map[string]string{"b@v1.0.0": "module example.com/b\n", "b@v1.1.0": "module example.com/b\n"},
		goLatest: map[string]string{"b": "v1.1.0"},
		moves:    []string{"two example.com/b v1.1.0"}},
	{name: "Go modules, no answer for one listed for another",
		files:    map[string]string{"one/go.mod": "module example.com/one\n\ngo 1.21\n\nrequire example.com/a v1.0.0\n\nrequire example.com/gone v1.0.0 // indirect\n"},
		goMods:   map[string]string{"a@v1.0.0": "module example.com/a\n", "a@v1.1.0": "module example.com/a\n"},
		goLatest: map[string]string{"a": "v1.1.0"},
		moves:    []string{"one example.com/a v1.1.0"}},
	{name: "Go workspace replacement",
		files: map[string]string{"go.work": "go 1.21\n\nuse ./one\n\nreplace example.com/b => example.com/b v1.0.0\n",
			"one/go.mod": "module example.com/one\n\ngo 1.21\n\nrequire example.com/b v1.0.0 // indirect\n"},
		goMods:   map[string]string{"b@v1.0.0": "module example.com/b\n", "b@v1.1.0": "module example.com/b\n"},
		goLatest: map[string]string{"b": "v1.1.0"},
		moves:    []string{"root example.com/b v1.1.0"}},
}

var (
	npmTwoMajors = [][2]string{{"1.0.0", ""}, {"2.0.0", ""}}
	// nextAndReact: the newest react needs a next that is not for Node.js 18.
	nextAndReact = peerDocs{"react": {{"17.0.2", ""}, {"18.2.0", ""}, {"18.3.0", ""}, {"19.0.0", ""}},
		"next": {{"13.0.0", `"react":"^18.2.0"`}, {"13.4.0", `"react":"^18.2.0"`}, {"13.5.0", `"react":"^18.2.0"`}, {"15.0.0", `"react":"^18.2.0 || ^19.0.0"` + needsNode22}}}
	twoSections = map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`) + "\n[dev-dependencies]\na = \"1.0.0\"\n"}
	devFails    = map[string]ecosystem.Assessment{"one a dev": {Err: "a: not found"}, "a": listing("2.0.0", "1.0.0")}
)

// nugetPackage is a .NET package's versions, oldest first: "2.0.0 net10.0" is
// for that framework alone, and "2.0.0 B=[2.0.0,)" needs B.
func nugetPackage(id string, versions ...string) goldenFeedPackage {
	p := goldenFeedPackage{id: id}
	for _, text := range versions {
		parts := strings.Fields(text)
		v := goldenFeedVersion{version: parts[0], frameworks: []string{"net8.0"}}
		for _, part := range parts[1:] {
			if name, needs, ok := strings.Cut(part, "="); ok {
				if v.deps == nil {
					v.deps = map[string]string{}
				}
				v.deps[name] = needs
			} else {
				v.frameworks = []string{part}
			}
		}
		p.versions = append(p.versions, v)
	}
	return p
}

func oneFeed(packages ...goldenFeedPackage) map[string][]goldenFeedPackage {
	return map[string][]goldenFeedPackage{"feed": packages}
}

const (
	pinnedCentral = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>` +
		`<CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled>%s</PropertyGroup><ItemGroup>%s</ItemGroup></Project>`
	centralByFramework = `<Project>` + testCPMOn + `<ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageVersion Include="A" Version="1.0.0"/></ItemGroup>` +
		`<ItemGroup Condition="'$(TargetFramework)' == 'net10.0'"><PackageVersion Include="A" Version="1.1.0"/></ItemGroup></Project>`
	twoFrameworks = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net10.0</TargetFrameworks></PropertyGroup>%s</Project>`
	propertyOfTwo = `<ItemGroup><PackageReference Include="A" Version="$(V)"/><PackageReference Include="B" Version="$(V)"/></ItemGroup>`
	propertyProps = `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup></Project>`
)

var (
	packageA     = nugetPackage("A", "1.0.0", "1.5.0", "2.0.0")
	packageB     = nugetPackage("B", "1.0.0", "1.5.0", "2.0.0")
	olderB       = nugetPackage("B", "1.0.0", "1.5.0")
	autoNeedsSub = oneFeed(nugetPackage("Auto", "1.0.0", "1.5.0", "2.0.0 Sub=[2.0.0,)"), nugetPackage("Sub", "1.0.0", "2.0.0"))
	mappedTwo    = map[string][]goldenFeedPackage{"feed": {packageA, packageB}, "old": {nugetPackage("A", "1.0.0", "1.5.0"), olderB}}
	oneCentral   = map[string]string{"Directory.Packages.props": nugetCentral, "one/one.csproj": shapeProject(shapeCentralReference), "two/two.csproj": shapeProject(shapeCentralReference)}
)

// nugetBulkCases are for .NET.
var nugetBulkCases = []bulkCase{
	{name: "NuGet references in two projects", feeds: oneFeed(packageA, packageB),
		files: map[string]string{"one/one.csproj": netProject("A", "1.0.0", "B", "1.0.0"), "two/two.csproj": netProject("A", "1.5.0")},
		moves: []string{"one.csproj A 2.0.0", "one.csproj B 2.0.0", "two.csproj A 2.0.0"}},
	{name: "NuGet references in two projects, one project", file: "one/one.csproj", feeds: oneFeed(packageA, packageB),
		files: map[string]string{"one/one.csproj": netProject("A", "1.0.0", "B", "1.0.0"), "two/two.csproj": netProject("A", "1.5.0")},
		moves: []string{"one.csproj A 2.0.0", "one.csproj B 2.0.0"}},
	{name: "NuGet beside another ecosystem", feeds: oneFeed(packageA),
		files:   map[string]string{"one/one.csproj": netProject("A", "1.0.0"), "two/Cargo.toml": crate("two", `a = "1.0.0"`)},
		answers: map[string]ecosystem.Assessment{"a": listing("3.0.0", "1.0.0")},
		moves:   []string{"one.csproj A 2.0.0", "two a 3.0.0"}},
	{name: "NuGet central version two projects share", feeds: oneFeed(packageA), files: oneCentral, moves: []string{"Directory.Packages.props A 2.0.0"}},
	{name: "NuGet central version two projects share, one project", file: "one/one.csproj", feeds: oneFeed(packageA), files: oneCentral,
		moves: []string{"Directory.Packages.props A 2.0.0"}},
	{name: "NuGet property two packages share, one lacks the newest", feeds: oneFeed(packageA, olderB),
		files: map[string]string{"Directory.Build.props": propertyProps, "one/one.csproj": shapeProject(propertyOfTwo)},
		moves: []string{"Directory.Build.props V 1.5.0"}, said: []string{"stops at 1.5.0 in one.csproj, not 2.0.0: it shares its version with B"}},
	{name: "NuGet property two packages share, nothing newer in common", feeds: oneFeed(packageA, nugetPackage("B", "1.0.0", "1.7.0")),
		files: map[string]string{"Directory.Build.props": propertyProps, "one/one.csproj": shapeProject(propertyOfTwo)}},
	{name: "NuGet property a package of another project shares, one project", file: "one/one.csproj", feeds: oneFeed(packageA, olderB),
		files: map[string]string{"Directory.Build.props": propertyProps,
			"one/one.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`),
			"two/two.csproj": shapeProject(`<ItemGroup><PackageReference Include="B" Version="$(V)"/></ItemGroup>`)},
		moves: []string{"Directory.Build.props V 1.5.0"}},
	{name: "NuGet property only central versions no project references use", feeds: oneFeed(packageA, olderB, nugetPackage("Root", "1.0.0")),
		files: map[string]string{"Directory.Packages.props": fmt.Sprintf(pinnedCentral, "<V>1.0.0</V>", `<PackageVersion Include="Root" Version="1.0.0"/><PackageVersion Include="A" Version="$(V)"/><PackageVersion Include="B" Version="$(V)"/>`),
			"one/one.csproj": shapeProject(`<ItemGroup><PackageReference Include="Root"/></ItemGroup>`)},
		moves: []string{"Directory.Packages.props V 1.5.0"}},
	{name: "NuGet property a reference and a central version share", feeds: oneFeed(packageA, olderB),
		files: map[string]string{"Directory.Packages.props": fmt.Sprintf(pinnedCentral, "<V>1.0.0</V>", `<PackageVersion Include="A" Version="$(V)"/><PackageVersion Include="B" Version="$(V)"/>`),
			"one/one.csproj": shapeProject(shapeCentralReference)},
		moves: []string{"Directory.Packages.props V 1.5.0"}},
	{name: "NuGet reference in an imported file", feeds: oneFeed(packageA),
		files: map[string]string{"Shared.props": `<Project>` + shapeReference + `</Project>`,
			"one/one.csproj": shapeProject(`<Import Project="../Shared.props"/>`), "two/two.csproj": shapeProject(`<Import Project="../Shared.props"/>`)},
		moves: []string{"Shared.props A 2.0.0"}},
	{name: "NuGet VersionOverride", feeds: oneFeed(packageA),
		files: map[string]string{"Directory.Packages.props": nugetCentral, "two/two.csproj": shapeProject(shapeCentralReference),
			"one/one.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" VersionOverride="1.5.0"/></ItemGroup>`)},
		moves: []string{"Directory.Packages.props A 2.0.0", "one.csproj A 2.0.0"}},
	{name: "NuGet exact pin and float beside plain versions", feeds: oneFeed(packageA, packageB, nugetPackage("C", "1.0.0", "2.0.0")),
		files: map[string]string{"one/one.csproj": netProject("A", "[1.0.0]", "B", "1.*", "C", "1.0.0"), "two/two.csproj": netProject("A", "1.0.0")},
		moves: []string{"one.csproj C 2.0.0", "two.csproj A 2.0.0"}},
	{name: "NuGet linked projects, one caps the other",
		feeds: oneFeed(nugetPackage("A", "1.0.0", "1.5.0", "2.0.0 net10.0")),
		files: map[string]string{"lib/lib.csproj": strings.Replace(netProject("A", "1.0.0"), "net8.0", "net10.0", 1),
			"app/app.csproj": linkedPair["app/app.csproj"]},
		moves: []string{"app.csproj A 1.5.0", "lib.csproj A 1.5.0"}},
	{name: "NuGet linked projects, one pinned", feeds: oneFeed(packageA),
		files: map[string]string{"lib/lib.csproj": linkedPair["lib/lib.csproj"], "app/app.csproj": strings.Replace(linkedPair["app/app.csproj"], `"1.0.0"`, `"[1.5.0]"`, 1)},
		moves: []string{"lib.csproj A 1.5.0"}, said: []string{"lib.csproj stops at 1.5.0: app.csproj pins A to [1.5.0]"}},
	{name: "NuGet linked projects, one of them only", file: "lib/lib.csproj", feeds: oneFeed(packageA), files: linkedPair,
		moves: []string{"lib.csproj A 2.0.0"}, said: []string{"app.csproj"}},
	{name: "NuGet central version no project references", feeds: oneFeed(packageA, nugetPackage("Root", "1.0.0")),
		files: map[string]string{"Directory.Packages.props": fmt.Sprintf(pinnedCentral, "", `<PackageVersion Include="Root" Version="1.0.0"/><PackageVersion Include="A" Version="1.0.0"/>`),
			"one/one.csproj": shapeProject(`<ItemGroup><PackageReference Include="Root"/></ItemGroup>`)},
		moves: []string{"Directory.Packages.props A 2.0.0"}},
	{name: "NuGet central file with a definition for each framework", feeds: oneFeed(nugetPackage("A", "1.0.0", "1.1.0", "2.0.0", "3.0.0 net10.0")),
		files: map[string]string{"Directory.Packages.props": centralByFramework,
			"one/one.csproj": fmt.Sprintf(twoFrameworks, shapeCentralReference), "two/two.csproj": fmt.Sprintf(twoFrameworks, shapeCentralReference)},
		moves: []string{"Directory.Packages.props A 2.0.0", "Directory.Packages.props A 3.0.0"}},
	{name: "NuGet sources mapped to other versions", feeds: mappedTwo,
		files: map[string]string{"one/NuGet.Config": fmt.Sprintf(mappedConfig, "feed", "old"), "two/NuGet.Config": fmt.Sprintf(mappedConfig, "old", "feed"),
			"one/one.csproj": netProject("A", "1.0.0"), "two/two.csproj": netProject("A", "1.0.0")},
		moves: []string{"one.csproj A 2.0.0", "two.csproj A 1.5.0"}},
	{name: "NuGet central version for sources mapped to other versions", feeds: mappedTwo,
		files: map[string]string{"one/NuGet.Config": fmt.Sprintf(mappedConfig, "feed", "old"), "two/NuGet.Config": fmt.Sprintf(mappedConfig, "old", "feed"),
			"Directory.Packages.props": nugetCentral, "one/one.csproj": shapeProject(shapeCentralReference), "two/two.csproj": shapeProject(shapeCentralReference)},
		moves: []string{"Directory.Packages.props A 1.5.0"}},
	{name: "NuGet package it needs that moves", feeds: autoNeedsSub,
		files: map[string]string{"one/one.csproj": netProject("Auto", "1.0.0", "Sub", "1.0.0")},
		moves: []string{"one.csproj Auto 2.0.0", "one.csproj Sub 2.0.0"}},
	{name: "NuGet package held back by one that comes down in the same run",
		feeds: oneFeed(nugetPackage("Auto", "1.0.0 Sub=[1.0.0,3.0.0)", "1.5.0 Sub=[2.0.0,3.0.0)"), nugetPackage("Sub", "1.0.0", "2.0.0", "3.0.0")),
		files: map[string]string{"one/one.csproj": netProject("Auto", "1.0.0", "Sub", "1.0.0")},
		moves: []string{"one.csproj Auto 1.5.0", "one.csproj Sub 2.0.0"}, said: []string{"stops at 2.0.0 in one.csproj, not 3.0.0"}},
	{name: "NuGet package it needs that is pinned, held back",
		feeds: oneFeed(nugetPackage("Auto", "1.0.0", "2.0.0 Sub=[2.0.0,)"), nugetPackage("Sub", "1.0.0", "2.0.0"), packageA),
		files: map[string]string{"one/one.csproj": netProject("A", "1.0.0", "Auto", "1.0.0", "Sub", "[1.0.0]")},
		moves: []string{"one.csproj A 2.0.0"}, said: []string{"Sub"}},
	{name: "NuGet package it needs that is pinned, a lower version fits", feeds: autoNeedsSub,
		files: map[string]string{"one/one.csproj": netProject("Auto", "1.0.0", "Sub", "[1.0.0]")},
		moves: []string{"one.csproj Auto 1.5.0"}, said: []string{"stops at 1.5.0 in one.csproj, not 2.0.0"}},
	{name: "NuGet package that caps another", feeds: oneFeed(nugetPackage("Auto", "1.0.0 Sub=[1.0.0,2.0.0)"), nugetPackage("Sub", "1.0.0", "1.5.0", "2.0.0")),
		files: map[string]string{"one/one.csproj": netProject("Auto", "1.0.0", "Sub", "1.0.0")},
		moves: []string{"one.csproj Sub 1.5.0"}, said: []string{"Auto 1.0.0 allows Sub < 2.0.0 only"}},
	{name: "NuGet package it needs through one no project declares",
		feeds: oneFeed(nugetPackage("Auto", "1.0.0", "2.0.0 Mid=[2.0.0,)"), nugetPackage("Mid", "2.0.0 Sub=[2.0.0,)"), nugetPackage("Sub", "1.0.0", "2.0.0")),
		files: map[string]string{"one/one.csproj": netProject("Auto", "1.0.0", "Sub", "[1.0.0]")}},
	{name: "NuGet package a linked project keeps back, one project", file: "lib/lib.csproj",
		feeds: oneFeed(nugetPackage("Auto", "1.0.0 Sub=[1.0.0,2.0.0)"), nugetPackage("Sub", "1.0.0", "1.5.0", "2.0.0")),
		files: map[string]string{"lib/lib.csproj": netProject("Sub", "1.0.0"),
			"app/app.csproj": shapeProject(`<ItemGroup><ProjectReference Include="../lib/lib.csproj"/><PackageReference Include="Auto" Version="1.0.0"/></ItemGroup>`)},
		moves: []string{"lib.csproj Sub 1.5.0"}},
}

const mavenRoles = `<project>
<parent><groupId>g</groupId><artifactId>up</artifactId><version>1.0.0</version><relativePath/></parent>
<artifactId>one</artifactId>
<dependencyManagement><dependencies>
  <dependency><groupId>g</groupId><artifactId>managed</artifactId><version>1.0.0</version></dependency>
  <dependency><groupId>g</groupId><artifactId>bom</artifactId><version>1.0.0</version><type>pom</type><scope>import</scope></dependency>
</dependencies></dependencyManagement>
<dependencies>
  <dependency><groupId>g</groupId><artifactId>provided</artifactId><version>1.0.0</version><scope>provided</scope></dependency>
  <dependency><groupId>g</groupId><artifactId>test</artifactId><version>1.0.0</version><scope>test</scope></dependency>
</dependencies>
<build><plugins>
  <plugin><groupId>g</groupId><artifactId>plugin</artifactId><version>1.0.0</version></plugin>
</plugins></build>
</project>
`

// Both take what they cover from packageListRows and settle it with
// model.Settle.
func TestCtrlUAndUpdateWriteTheSameVersions(t *testing.T) {
	for _, tc := range slices.Concat(bulkCases, nugetBulkCases) {
		t.Run(tc.name, bubble(func(t *testing.T) {
			tc.serve(t)
			shown, status := tc.ctrlUMoves(t)
			updated, stderr := tc.updateMoves(t)
			if !slices.Equal(shown, tc.moves) {
				t.Errorf("ctrl+u moved %q, want %q\n%s", shown, tc.moves, status)
			}
			if !slices.Equal(updated, tc.moves) {
				t.Errorf("update moved %q, want %q\n%s", updated, tc.moves, stderr)
			}
			for _, text := range tc.said {
				if !strings.Contains(status, text) {
					t.Errorf("ctrl+u does not say %q\n%s", text, status)
				}
				if !strings.Contains(stderr, text) {
					t.Errorf("update does not say %q\n%s", text, stderr)
				}
			}
		}))
	}
}

// One bulk update reaches what a second one would: after it, neither Ctrl+U nor
// update has anything left to write.
func TestOneBulkUpdateLeavesNothingForASecond(t *testing.T) {
	for _, tc := range slices.Concat(bulkCases, nugetBulkCases) {
		t.Run(tc.name, bubble(func(t *testing.T) {
			tc.serve(t)
			tc.files = tc.updatedFiles(t)
			if moves, said := tc.ctrlUMoves(t); len(moves) > 0 {
				t.Errorf("ctrl+u after an update moved %q\n%s", moves, said)
			}
			if moves, said := tc.updateMoves(t); len(moves) > 0 {
				t.Errorf("a second update moved %q\n%s", moves, said)
			}
		}))
	}
}

// updatedFiles are tc's files as update without PACKAGE leaves them.
func (tc bulkCase) updatedFiles(t *testing.T) map[string]string {
	t.Helper()
	root := tc.write(t)
	args := []string{"update", "--project", root}
	if tc.file != "" {
		args = append(args, "--file", filepath.Join(root, filepath.FromSlash(tc.file)))
	}
	if tc.only != "" {
		args = append(args, "--ecosystem", string(tc.only))
	}
	if tc.policy != "" {
		args = append(args, "--update-target", tc.policy)
	}
	runHermetic(t, args...)
	files := map[string]string{}
	for name := range tc.files {
		files[name] = readFile(t, filepath.Join(root, filepath.FromSlash(name)))
	}
	return files
}
