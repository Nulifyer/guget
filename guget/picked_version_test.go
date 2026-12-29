package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// linkedAt is an app at one version of A that builds against a lib at another.
func linkedAt(app, lib string) map[string]string {
	return map[string]string{
		"lib/lib.csproj": strings.Replace(netProject("A", lib), "net8.0", "netstandard2.0", 1),
		"app/app.csproj": shapeProject(`<ItemGroup><ProjectReference Include="../lib/lib.csproj"/><PackageReference Include="A" Version="` + app + `"/></ItemGroup>`),
	}
}

// linkedSharing is linkedAt with both references written as reference, and the
// version in file.
func linkedSharing(reference, file, content string) map[string]string {
	return map[string]string{
		file:             content,
		"lib/lib.csproj": strings.Replace(shapeProject(`<ItemGroup>`+reference+`</ItemGroup>`), "net8.0", "netstandard2.0", 1),
		"app/app.csproj": shapeProject(`<ItemGroup><ProjectReference Include="../lib/lib.csproj"/>` + reference + `</ItemGroup>`),
	}
}

var (
	linkedCentral  = linkedSharing(`<PackageReference Include="A"/>`, "Directory.Packages.props", strings.Replace(nugetCentral, "1.0.0", "2.0.0", 1))
	linkedProperty = linkedSharing(`<PackageReference Include="A" Version="$(V)"/>`, "Directory.Build.props", `<Project><PropertyGroup><V>2.0.0</V></PropertyGroup></Project>`)
	bothLinked     = []string{"app/app.csproj", "lib/lib.csproj"}
)

// v and --version write the version named into every declaration in scope, also
// a lower one in projects that are linked or share the version.
func TestPickedNuGetVersionIsWrittenAsNamed(t *testing.T) {
	testSingleCases(t, []singleCase{
		{pkg: "A", version: "1.5.0", bulkCase: bulkCase{name: "linked projects, lower", files: linkedAt("2.0.0", "2.0.0"),
			moves: []string{"app.csproj A 1.5.0", "lib.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", named: bothLinked, bulkCase: bulkCase{name: "linked projects named with --file, lower", files: linkedAt("2.0.0", "2.0.0"),
			moves: []string{"app.csproj A 1.5.0", "lib.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", all: true, bulkCase: bulkCase{name: "linked projects, U in the picker of one", file: "lib/lib.csproj", files: linkedAt("2.0.0", "2.0.0"),
			moves: []string{"app.csproj A 1.5.0", "lib.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", bulkCase: bulkCase{name: "linked projects, lower for one and higher for the other", files: linkedAt("2.0.0", "1.0.0"),
			moves: []string{"app.csproj A 1.5.0", "lib.csproj A 1.5.0"}}},
		{pkg: "A", version: "2.0.0", bulkCase: bulkCase{name: "linked projects, higher", files: linkedAt("1.0.0", "1.0.0"),
			moves: []string{"app.csproj A 2.0.0", "lib.csproj A 2.0.0"}}},
		{pkg: "A", version: "1.5.0", bulkCase: bulkCase{name: "linked projects, one there already", files: linkedAt("2.0.0", "1.5.0"),
			moves: []string{"app.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", pinned: true, bulkCase: bulkCase{name: "linked projects, one pinned", files: linkedAt("[2.0.0]", "2.0.0"),
			moves: []string{"app.csproj A [1.5.0]", "lib.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", bulkCase: bulkCase{name: "central version, lower", files: linkedCentral,
			moves: []string{"Directory.Packages.props A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", bulkCase: bulkCase{name: "central version, lower, from one project", file: "lib/lib.csproj", files: linkedCentral,
			moves: []string{"Directory.Packages.props A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", bulkCase: bulkCase{name: "property, lower", files: linkedProperty,
			moves: []string{"Directory.Build.props V 1.5.0"}}},
		{pkg: "A", version: "1.5.0", bulkCase: bulkCase{name: "property, lower, from one project", file: "app/app.csproj", files: linkedProperty,
			moves: []string{"Directory.Build.props V 1.5.0"}}},
		{pkg: "A", version: "1.5.0", says: "app.csproj is linked and stays at 2.0.0", bulkCase: bulkCase{name: "one linked project, the other left higher", file: "lib/lib.csproj", files: linkedAt("2.0.0", "2.0.0"),
			moves: []string{"lib.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", says: "lib.csproj is linked and stays at 2.0.0", bulkCase: bulkCase{name: "one linked project, the one it builds against left higher", file: "app/app.csproj", files: linkedAt("2.0.0", "2.0.0"),
			moves: []string{"app.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", says: "lib.csproj is linked and stays at 2.0.0", bulkCase: bulkCase{name: "one linked project moved up, the other left higher", file: "app/app.csproj", files: linkedAt("1.0.0", "2.0.0"),
			moves: []string{"app.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.5.0", says: "app.csproj is linked and stays at 1.0.0", bulkCase: bulkCase{name: "one linked project, the other left lower", file: "lib/lib.csproj", files: linkedAt("1.0.0", "2.0.0"),
			moves: []string{"lib.csproj A 1.5.0"}}},
		{pkg: "A", version: "1.0.0", bulkCase: bulkCase{name: "a reference for each framework, lower", file: "one/one.csproj",
			files: map[string]string{"one/one.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup>` +
				`<ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.5.0"/></ItemGroup>` +
				`<ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="2.0.0"/></ItemGroup></Project>`},
			moves: []string{"one.csproj A 1.0.0"}}},
	}, (*singleCase).serveNuGet)
}

// The same in the other ecosystems.
func TestPickedVersionIsWrittenAsNamed(t *testing.T) {
	lower := map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.5.0", "1.0.0"), "g:a": listing("1.2.0", "1.1.0", "1.0.0", "0.9.0"), "g:b": listing("1.2.0", "1.1.0", "1.0.0", "0.9.0")}
	testSingleCases(t, []singleCase{
		{pkg: "a", version: "1.0.0", bulkCase: bulkCase{name: "linked projects", files: cratesOf("2.0.0", "2.0.0"), answers: lower, references: map[string][]string{"one": {"two"}},
			moves: []string{"one a 1.0.0", "two a 1.0.0"}}},
		{pkg: "a", version: "0.5.0", bulkCase: bulkCase{name: "Cargo workspace dependency", files: cargoWorkspace, answers: map[string]ecosystem.Assessment{"a": listing("1.0.0", "0.5.0")},
			moves: []string{"one a 0.5.0", "root a 0.5.0", "two a 0.5.0"}}},
		{pkg: "a", version: "0.5.0", bulkCase: bulkCase{name: "Cargo workspace dependency, one crate", file: "one/Cargo.toml", files: cargoWorkspace, answers: map[string]ecosystem.Assessment{"a": listing("1.0.0", "0.5.0")},
			moves: []string{"one a 0.5.0", "root a 0.5.0", "two a 0.5.0"}}},
		{pkg: "g:a", version: "0.9.0", bulkCase: bulkCase{name: "Maven property two projects use", files: sameInTwo, answers: lower,
			moves: []string{"one g:a 0.9.0", "two g:a 0.9.0"}}},
		{pkg: "g:a", version: "0.9.0", bulkCase: bulkCase{name: "Maven property two packages use", files: sharedInOne, answers: lower,
			moves: []string{"one g:a 0.9.0", "one g:b 0.9.0"}}},
		{pkg: "x", version: "0.9.0", bulkCase: bulkCase{name: "pnpm catalog", files: nodeCatalog, npm: peerDocs{"x": {{"0.9.0", ""}, {"1.0.0", ""}}},
			moves: []string{"a x ^0.9.0", "b x ^0.9.0"}}},
		{pkg: "x", version: "0.9.0", bulkCase: bulkCase{name: "pnpm catalog, one project", file: "a/package.json", files: nodeCatalog, npm: peerDocs{"x": {{"0.9.0", ""}, {"1.0.0", ""}}},
			moves: []string{"a x ^0.9.0", "b x ^0.9.0"}}},
		{pkg: "a", version: "1.0", bulkCase: bulkCase{name: "requirements file two others include", answers: map[string]ecosystem.Assessment{"a": listing("2.0", "1.0"), "b": listing("1.0")},
			files: map[string]string{"one/requirements.txt": includedFile["one/requirements.txt"], "two/requirements.txt": includedFile["two/requirements.txt"], "base/requirements.txt": "a==2.0\n"},
			moves: []string{"base a ==1.0", "one a ==1.0", "two a ==1.0"}}},
	}, nil)
}

// The warning about linked projects left at another version names the way that
// writes the version picked there too, and the log says when restore may refuse
// the result.
func TestPickedVersionWarnsAboutLinkedProjects(t *testing.T) {
	for _, tc := range []struct {
		name, file, key, command, log string
	}{
		{"the one built against", "app/app.csproj",
			"lib.csproj is linked and stays at 2.0.0; U in the version picker updates it too",
			"A: lib.csproj is linked and stays at 2.0.0; update A --version 1.5.0 --all updates it too",
			"builds against lib.csproj, which stays at A 2.0.0; restore may refuse it as a downgrade"},
		{"the one that builds against it", "lib/lib.csproj",
			"app.csproj is linked and stays at 2.0.0; U in the version picker updates it too",
			"A: app.csproj is linked and stays at 2.0.0; update A --version 1.5.0 --all updates it too",
			"app.csproj is linked to a project updated alone and stays at A 2.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			one := singleCase{pkg: "A", version: "1.5.0", bulkCase: bulkCase{file: tc.file, files: linkedAt("2.0.0", "2.0.0")}}
			one.serve(t)
			one.serveNuGet(t)
			if said := one.pressed(t).said; !strings.Contains(said, tc.key) || !strings.Contains(said, tc.log) {
				t.Errorf("v said %q, want %q and %q", said, tc.key, tc.log)
			}
			if said := one.commanded(t).said; !strings.Contains(said, tc.command) {
				t.Errorf("--version said %q, want %q", said, tc.command)
			}
		})
	}
}
