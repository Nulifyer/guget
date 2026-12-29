package msbuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testDataDir returns the absolute path to the test-dotnet directory.
func testDataDir(t *testing.T) string {
	t.Helper()
	// guget/ is the module dir; test-dotnet/ is a sibling. This package is
	// guget/internal/ecosystem/nuget/msbuild.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(wd, "..", "..", "..", "..", "..", "test-dotnet")
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func TestFindDirectoryBuildProps_Found(t *testing.T) {
	td := testDataDir(t)
	subDir := filepath.Join(td, "ProjectA")
	got := findDirectoryBuildProps(subDir)
	if got == "" {
		t.Fatal("expected to find Directory.Build.props, got empty string")
	}
	if filepath.Base(got) != "Directory.Build.props" {
		t.Fatalf("expected Directory.Build.props, got %s", filepath.Base(got))
	}
}

func TestFindDirectoryBuildProps_NotFound(t *testing.T) {
	got := findDirectoryBuildProps(os.TempDir())
	if got != "" {
		t.Fatalf("expected empty string, got %s", got)
	}
}

func TestImportPathDistinguishesProjectAndReferringDirectories(t *testing.T) {
	root := t.TempDir()
	projectDir := filepath.Join(root, "App")
	propsDir := filepath.Join(root, "Shared")
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"relative to the declaring file", "imported.props", filepath.Join(propsDir, "imported.props")},
		{"project directory", "$(MSBuildProjectDirectory)/imported.props", filepath.Join(projectDir, "imported.props")},
		{"project directory backslashes", `$(MSBuildProjectDirectory)\imported.props`, filepath.Join(projectDir, "imported.props")},
		{"project directory has no trailing separator", "$(MSBuildProjectDirectory).props", projectDir + ".props"},
		{"referring directory", "$(MSBuildThisFileDirectory)imported.props", filepath.Join(propsDir, "imported.props")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ImportPath(tc.raw, filepath.Join(propsDir, "Shared.props"), filepath.Join(projectDir, "App.csproj"))
			if !ok || got != tc.want {
				t.Fatalf("resolved import = %q, %v; want %q", got, ok, tc.want)
			}
		})
	}
}

func TestParseCsproj_NestedImportsRetainProjectDirectory(t *testing.T) {
	root := t.TempDir()
	projectDir := filepath.Join(root, "App")
	propsDir := filepath.Join(root, "Shared")
	for _, dir := range []string{projectDir, filepath.Join(propsDir, "Nested")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	projectPath := filepath.Join(projectDir, "App.csproj")
	projectOwner := filepath.Join(projectDir, "project-only.props")
	referringOwner := filepath.Join(propsDir, "Nested", "nested.props")
	mustWriteFile(t, projectPath, `<Project><Import Project="$(MSBuildProjectDirectory)/../Shared/first.props" /></Project>`)
	mustWriteFile(t, filepath.Join(propsDir, "first.props"), `<Project><Import Project="$(MSBuildProjectDirectory)/project-only.props" /><Import Project="$(MSBuildThisFileDirectory)Nested/nested.props" /></Project>`)
	mustWriteFile(t, projectOwner, `<Project><ItemGroup><PackageReference Include="Project.Owned" Version="1.0.0" /></ItemGroup></Project>`)
	mustWriteFile(t, referringOwner, `<Project><ItemGroup><PackageReference Include="Referring.Owned" Version="2.0.0" /></ItemGroup></Project>`)
	project, err := ParseCsproj(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, owner := range map[string]string{"Project.Owned": projectOwner, "Referring.Owned": referringOwner} {
		assertContains(t, pkgNameSet(project), name)
		if got := project.SourceFileForPackage(name); got != owner {
			t.Fatalf("%s source = %q, want %q", name, got, owner)
		}
	}
}

func TestParseCsproj_ImplicitBuildProps(t *testing.T) {
	td := testDataDir(t)
	// ProjectA has only Newtonsoft.Json in its csproj.
	// Directory.Build.props at test-dotnet root adds Serilog.
	// shared_versions.props (imported by Directory.Build.props) adds Microsoft.Extensions.Logging.Abstractions.
	proj, err := ParseCsproj(filepath.Join(td, "ProjectA", "ProjectA.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	assertContains(t, pkgNames, "Newtonsoft.Json")
	assertContains(t, pkgNames, "Serilog")
	assertContains(t, pkgNames, "Microsoft.Extensions.Logging.Abstractions")

	// Serilog should be sourced from Directory.Build.props, not the csproj
	serilogSource := proj.SourceFileForPackage("Serilog")
	if filepath.Base(serilogSource) != "Directory.Build.props" {
		t.Fatalf("Serilog source should be Directory.Build.props, got %s", serilogSource)
	}

	// Newtonsoft.Json should be sourced from the csproj itself
	njSource := proj.SourceFileForPackage("Newtonsoft.Json")
	if filepath.Base(njSource) != "ProjectA.csproj" {
		t.Fatalf("Newtonsoft.Json source should be ProjectA.csproj, got %s", njSource)
	}
}

func TestParseCsproj_NestedPropsImport(t *testing.T) {
	td := testDataDir(t)
	// Any project under test-dotnet inherits Directory.Build.props which imports shared_versions.props.
	proj, err := ParseCsproj(filepath.Join(td, "ProjectA", "ProjectA.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	assertContains(t, pkgNames, "Microsoft.Extensions.Logging.Abstractions")

	// Should trace back to shared_versions.props
	source := proj.SourceFileForPackage("Microsoft.Extensions.Logging.Abstractions")
	if filepath.Base(source) != "shared_versions.props" {
		t.Fatalf("expected source shared_versions.props, got %s", source)
	}
}

func TestParseCsproj_ExplicitImport(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "ProjectB", "ProjectB.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	// Own packages
	assertContains(t, pkgNames, "Newtonsoft.Json")
	assertContains(t, pkgNames, "StackExchange.Redis")
	// From explicit Import of imported.props
	assertContains(t, pkgNames, "Polly")
	// From implicit Directory.Build.props
	assertContains(t, pkgNames, "Serilog")

	// Polly should be sourced from imported.props
	pollySource := proj.SourceFileForPackage("Polly")
	if filepath.Base(pollySource) != "imported.props" {
		t.Fatalf("Polly source should be imported.props, got %s", pollySource)
	}
}

func TestParseCsproj_FSharpProject(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "ProjectC", "ProjectC.fsproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	// Own packages
	assertContains(t, pkgNames, "FSharp.Core")
	assertContains(t, pkgNames, "Thoth.Json.Net")
	// From Directory.Build.props
	assertContains(t, pkgNames, "Serilog")
	// From nested shared_versions.props
	assertContains(t, pkgNames, "Microsoft.Extensions.Logging.Abstractions")

	if proj.FileName != "ProjectC.fsproj" {
		t.Fatalf("expected FileName ProjectC.fsproj, got %s", proj.FileName)
	}
}

func TestParseCsproj_CsprojTakesPrecedence(t *testing.T) {
	td := testDataDir(t)
	// ProjectD has its own packages.
	// Directory.Build.props also defines packages.
	// The csproj's own packages should have the csproj as their source.
	proj, err := ParseCsproj(filepath.Join(td, "ProjectD", "ProjectD.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	loggingSource := proj.SourceFileForPackage("Microsoft.Extensions.Logging")
	if filepath.Base(loggingSource) != "ProjectD.csproj" {
		t.Fatalf("Microsoft.Extensions.Logging source should be ProjectD.csproj, got %s", loggingSource)
	}
}

func TestParseCsproj_CircularRefProjectE(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "ProjectE", "ProjectE.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	assertContains(t, pkgNames, "MediatR")
	assertContains(t, pkgNames, "FluentValidation")
	assertContains(t, pkgNames, "Serilog")
	assertContains(t, pkgNames, "Microsoft.Extensions.Logging.Abstractions")

	fvSource := proj.SourceFileForPackage("FluentValidation")
	if filepath.Base(fvSource) != "ProjectE.csproj" {
		t.Fatalf("FluentValidation source should be ProjectE.csproj, got %s", fvSource)
	}
}

func TestParseCsproj_CircularRefProjectF(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "ProjectF", "ProjectF.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	assertContains(t, pkgNames, "AutoMapper")
	assertContains(t, pkgNames, "FluentValidation")
	assertContains(t, pkgNames, "Serilog")

	amSource := proj.SourceFileForPackage("AutoMapper")
	if filepath.Base(amSource) != "ProjectF.csproj" {
		t.Fatalf("AutoMapper source should be ProjectF.csproj, got %s", amSource)
	}
}

func TestParseCsproj_CircularRefSharedPropsSource(t *testing.T) {
	td := testDataDir(t)
	projE, err := ParseCsproj(filepath.Join(td, "ProjectE", "ProjectE.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	projF, err := ParseCsproj(filepath.Join(td, "ProjectF", "ProjectF.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	// Both should source Serilog from the same Directory.Build.props
	srcE := projE.SourceFileForPackage("Serilog")
	srcF := projF.SourceFileForPackage("Serilog")
	if srcE != srcF {
		t.Fatalf("expected same Serilog source for both projects, got %s vs %s", srcE, srcF)
	}
	if filepath.Base(srcE) != "Directory.Build.props" {
		t.Fatalf("expected Directory.Build.props, got %s", srcE)
	}
}

func TestSourceFileForPackage_Fallback(t *testing.T) {
	pp := &ParsedProject{
		FilePath:       "/some/project.csproj",
		PackageSources: map[string]string{},
	}
	got := pp.SourceFileForPackage("UnknownPackage")
	if got != "/some/project.csproj" {
		t.Fatalf("expected fallback to FilePath, got %s", got)
	}
}

func TestParsePropsFile_Valid(t *testing.T) {
	td := testDataDir(t)
	refs, imports, _, err := parsePropsFile(filepath.Join(td, "Directory.Build.props"))
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].EffectiveName() != "Serilog" {
		t.Fatalf("expected 1 ref (Serilog), got %d refs", len(refs))
	}
	if len(imports) != 1 {
		t.Fatalf("expected 1 import, got %d", len(imports))
	}
}

func TestParsePropsFile_NotFound(t *testing.T) {
	_, _, _, err := parsePropsFile("/nonexistent/file.props")
	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
}

func TestParsePropsAsProject_DirectoryBuildProps(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParsePropsAsProjectReading(filepath.Join(td, "Directory.Build.props"), nil)
	if err != nil {
		t.Fatal(err)
	}

	if proj.FileName != "Directory.Build.props" {
		t.Fatalf("expected FileName Directory.Build.props, got %s", proj.FileName)
	}

	pkgs := pkgNameSet(proj)
	assertContains(t, pkgs, "Serilog")

	// Only direct packages — not nested imports (shared_versions.props)
	if pkgs["Microsoft.Extensions.Logging.Abstractions"] {
		t.Fatal("ParsePropsAsProject should not include packages from nested imports")
	}

	if proj.Packages.Len() != 1 {
		t.Fatalf("expected 1 package, got %d", proj.Packages.Len())
	}
}

func TestParsePropsAsProject_SharedVersionsProps(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParsePropsAsProjectReading(filepath.Join(td, "shared_versions.props"), nil)
	if err != nil {
		t.Fatal(err)
	}

	pkgs := pkgNameSet(proj)
	assertContains(t, pkgs, "Microsoft.Extensions.Logging.Abstractions")

	if proj.Packages.Len() != 1 {
		t.Fatalf("expected 1 package, got %d", proj.Packages.Len())
	}
}

func TestParsePropsAsProject_ImportedProps(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParsePropsAsProjectReading(filepath.Join(td, "ProjectB", "imported.props"), nil)
	if err != nil {
		t.Fatal(err)
	}

	pkgs := pkgNameSet(proj)
	assertContains(t, pkgs, "Polly")

	if proj.Packages.Len() != 1 {
		t.Fatalf("expected 1 package, got %d", proj.Packages.Len())
	}
}

func TestParsePropsAsProject_SourceMapping(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParsePropsAsProjectReading(filepath.Join(td, "Directory.Build.props"), nil)
	if err != nil {
		t.Fatal(err)
	}

	source := proj.SourceFileForPackage("Serilog")
	if filepath.Base(source) != "Directory.Build.props" {
		t.Fatalf("expected source to be Directory.Build.props, got %s", source)
	}
}

func TestParsePropsAsProject_NotFound(t *testing.T) {
	_, err := ParsePropsAsProjectReading("/nonexistent/file.props", nil)
	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
}

func TestFindDirectoryPackagesProps_Found(t *testing.T) {
	td := testDataDir(t)
	got := FindDirectoryPackagesProps(filepath.Join(td, "CPMProject"))
	if got == "" {
		t.Fatal("expected to find Directory.Packages.props, got empty string")
	}
	if filepath.Base(got) != "Directory.Packages.props" {
		t.Fatalf("expected Directory.Packages.props, got %s", filepath.Base(got))
	}
}

func TestFindDirectoryPackagesProps_NotFound(t *testing.T) {
	got := FindDirectoryPackagesProps(os.TempDir())
	if got != "" {
		t.Fatalf("expected empty string, got %s", got)
	}
}

func TestParseCsproj_CPMVersionResolution(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "CPMProject", "CPMProject.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	assertContains(t, pkgNames, "Newtonsoft.Json")
	assertContains(t, pkgNames, "Polly")

	for ref := range proj.Packages {
		if ref.Version.Raw == "" {
			t.Fatalf("package %q has an empty version; CPM resolution failed", ref.Name)
		}
	}
}

func TestParseCsproj_CPMSource(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "CPMProject", "CPMProject.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	njSource := proj.SourceFileForPackage("Newtonsoft.Json")
	if filepath.Base(njSource) != "Directory.Packages.props" {
		t.Fatalf("Newtonsoft.Json source should be Directory.Packages.props, got %s", njSource)
	}
}

func TestParsePropsAsProject_CPMDirectoryPackagesProps(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParsePropsAsProjectReading(filepath.Join(td, "CPMProject", "Directory.Packages.props"), nil)
	if err != nil {
		t.Fatal(err)
	}

	pkgs := pkgNameSet(proj)
	assertContains(t, pkgs, "Newtonsoft.Json")
	assertContains(t, pkgs, "Polly")
	assertContains(t, pkgs, "Microsoft.Extensions.DependencyInjection")
	assertContains(t, pkgs, "Microsoft.Extensions.Hosting")

	if proj.Packages.Len() != 6 {
		t.Fatalf("expected 6 packages, got %d", proj.Packages.Len())
	}
}

func TestParseCsproj_CPMLib(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "CPMProject", "CPMProject.Lib", "CPMProject.Lib.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	assertContains(t, pkgNames, "Microsoft.Extensions.DependencyInjection")
	assertContains(t, pkgNames, "Newtonsoft.Json")

	for ref := range proj.Packages {
		if ref.Version.Raw == "" {
			t.Fatalf("package %q has empty version in CPMProject.Lib", ref.Name)
		}
	}

	diSource := proj.SourceFileForPackage("Microsoft.Extensions.DependencyInjection")
	if filepath.Base(diSource) != "Directory.Packages.props" {
		t.Fatalf("expected Directory.Packages.props, got %s", diSource)
	}
}

func TestParseCsproj_CPMVersionOverride(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "CPMProject", "CPMProject.Worker", "CPMProject.Worker.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	pkgNames := pkgNameSet(proj)
	assertContains(t, pkgNames, "Newtonsoft.Json")
	assertContains(t, pkgNames, "Microsoft.Extensions.Hosting")

	var njVersion string
	for ref := range proj.Packages {
		if ref.Name == "Newtonsoft.Json" {
			njVersion = ref.Version.Raw
		}
	}
	if njVersion != "12.0.3" {
		t.Fatalf("expected VersionOverride 12.0.3, got %q", njVersion)
	}

	njSource := proj.SourceFileForPackage("Newtonsoft.Json")
	if filepath.Base(njSource) != "CPMProject.Worker.csproj" {
		t.Fatalf("VersionOverride source should be CPMProject.Worker.csproj, got %s", njSource)
	}

	hostingSource := proj.SourceFileForPackage("Microsoft.Extensions.Hosting")
	if filepath.Base(hostingSource) != "Directory.Packages.props" {
		t.Fatalf("Microsoft.Extensions.Hosting source should be Directory.Packages.props, got %s", hostingSource)
	}
}

func TestParseCsproj_ExactVersionLock(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "ProjectG", "ProjectG.csproj"))
	if err != nil {
		t.Fatal(err)
	}

	locked := make(map[string]bool)
	versions := make(map[string]string)
	for ref := range proj.Packages {
		locked[ref.Name] = ref.Locked
		versions[ref.Name] = ref.Version.Raw
	}

	if !locked["Newtonsoft.Json"] {
		t.Error("Newtonsoft.Json should be Locked=true (specified as [13.0.1])")
	}
	if versions["Newtonsoft.Json"] != "13.0.1" {
		t.Errorf("Newtonsoft.Json version: got %q, want 13.0.1", versions["Newtonsoft.Json"])
	}

	if locked["AutoMapper"] {
		t.Error("AutoMapper should be Locked=false (plain version)")
	}

	if locked["Polly"] {
		t.Error("Polly should be Locked=false (version range, not exact lock)")
	}
	if versions["Polly"] != "8.0.0" {
		t.Errorf("Polly version: got %q, want 8.0.0 (lower bound of range)", versions["Polly"])
	}
}

func pkgNameSet(proj *ParsedProject) map[string]bool {
	names := make(map[string]bool)
	for ref := range proj.Packages {
		names[ref.Name] = true
	}
	return names
}

func assertContains(t *testing.T, set map[string]bool, name string) {
	t.Helper()
	if !set[name] {
		t.Fatalf("expected package %q in set, got: %v", name, keys(set))
	}
}

func TestParseCsproj_AddTargets_Simple(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "ProjectA", "ProjectA.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.AddTargets) < 3 {
		t.Fatalf("expected at least 3 AddTargets (project + Directory.Build.props + shared_versions.props), got %d", len(proj.AddTargets))
	}
	if proj.AddTargets[0].Kind != AddTargetProject {
		t.Fatalf("expected first target to be AddTargetProject, got %v", proj.AddTargets[0].Kind)
	}
	foundBuildProps := false
	foundImportedProps := false
	for _, at := range proj.AddTargets {
		switch at.Kind {
		case AddTargetBuildProps:
			foundBuildProps = true
		case AddTargetImportedProps:
			if strings.HasSuffix(at.FilePath, "shared_versions.props") {
				foundImportedProps = true
			}
		}
	}
	if !foundBuildProps {
		t.Fatal("expected AddTargetBuildProps target")
	}
	if !foundImportedProps {
		t.Fatal("expected AddTargetImportedProps for shared_versions.props (transitively imported via Directory.Build.props)")
	}
}

func TestParseCsproj_AddTargets_CPM(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "CPMProject", "CPMProject.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	kinds := make(map[AddTargetKind]bool)
	for _, at := range proj.AddTargets {
		kinds[at.Kind] = true
	}
	if !kinds[AddTargetProject] {
		t.Fatal("missing AddTargetProject")
	}
	if !kinds[AddTargetCPM] {
		t.Fatal("missing AddTargetCPM")
	}
}

func TestParseCsproj_DoesNotEnableDisabledCPM(t *testing.T) {
	dir := t.TempDir()
	projectPath := filepath.Join(dir, "App.csproj")
	mustWriteFile(t, filepath.Join(dir, "Directory.Packages.props"), `<Project><PropertyGroup><ManagePackageVersionsCentrally>false</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="Example.Core" Version="2.0.0" /></ItemGroup></Project>`)
	mustWriteFile(t, projectPath, `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Example.Core" /></ItemGroup></Project>`)

	project, err := ParseCsproj(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range project.AddTargets {
		if target.Kind == AddTargetCPM {
			t.Fatalf("disabled CPM was offered as an add target: %#v", target)
		}
	}
	for ref := range project.Packages {
		if ref.Name == "Example.Core" && ref.Version.Raw != "" {
			t.Fatalf("disabled central version was applied: %#v", ref)
		}
	}
}

func TestParseCsproj_IgnoresPackageReferenceRemove(t *testing.T) {
	dir := t.TempDir()
	projectPath := filepath.Join(dir, "App.csproj")
	mustWriteFile(t, projectPath, `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Remove="Analyzer.Package" /><PackageReference Include="Example.Core" Version="1.0.0" /></ItemGroup></Project>`)

	project, err := ParseCsproj(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	if project.Packages.Len() != 1 {
		t.Fatalf("packages = %#v", project.Packages.ToSlice())
	}
	for ref := range project.Packages {
		if ref.Name != "Example.Core" {
			t.Fatalf("unexpected package %#v", ref)
		}
	}
}

func TestParseCsproj_AddTargets_ImportedProps(t *testing.T) {
	td := testDataDir(t)
	proj, err := ParseCsproj(filepath.Join(td, "ProjectB", "ProjectB.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, at := range proj.AddTargets {
		if at.Kind == AddTargetImportedProps {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected AddTargetImportedProps for ProjectB (imported.props)")
	}
}

func keys(m map[string]bool) []string {
	var result []string
	for k := range m {
		result = append(result, k)
	}
	return result
}

func TestParseCsprojChildVersionMetadata(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "App.csproj")
	mustWriteFile(t, path, `<Project><ItemGroup><PackageReference Include="Example"><Version>1.2.3</Version></PackageReference><PackageReference Include="Override" Version="1.0.0"><VersionOverride>2.0.0</VersionOverride></PackageReference></ItemGroup></Project>`)
	project, err := ParseCsproj(path)
	if err != nil {
		t.Fatal(err)
	}
	versions := make(map[string]string)
	for reference := range project.Packages {
		versions[reference.Name] = reference.Requested
	}
	if versions["Example"] != "1.2.3" || versions["Override"] != "2.0.0" {
		t.Fatalf("versions=%v", versions)
	}
}

func TestProjectInputRevisionsRejectDuplicateDifferentReads(t *testing.T) {
	project := &ParsedProject{}
	path := filepath.Join(t.TempDir(), "shared.props")
	if err := recordProjectInput(project, path, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := recordProjectInput(project, path, []byte("second")); err == nil {
		t.Fatal("different bytes from a repeated input were accepted")
	}
}

// The restore error of a multi-target project's reference is the one its
// frameworks' evaluations have, not that of the evaluation without a
// TargetFramework, which no restore runs.
func TestCentralVersionProblemIsTheFrameworks(t *testing.T) {
	const net8 = `<PackageVersion Include="A" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'" />`
	const net9 = `<PackageVersion Include="A" Version="2.0.0" Condition="'$(TargetFramework)' == 'net9.0'" />`
	const notNet9 = `<PackageVersion Include="A" Version="1.0.0" Condition="'$(TargetFramework)' != 'net9.0'" />`
	const reference = `<PackageReference Include="A" />`
	for _, tc := range []struct{ name, central, reference, version, problem string }{
		{"every framework has one", net8 + net9, reference, "1.0.0", ""},
		{"one framework has none", net8, reference, "1.0.0", "NU1010"},
		{"only the outer evaluation and one framework have one", notNet9, reference, "1.0.0", "NU1010"},
		{"none has one", "", reference, "", "NU1010"},
		{"the reference is conditional too", net9, `<PackageReference Include="A" Condition="'$(TargetFramework)' == 'net9.0'" />`, "2.0.0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{
				"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup>` + tc.central + `</ItemGroup></Project>`,
				"App/App.csproj":           `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup>` + tc.reference + `</ItemGroup></Project>`,
			})
			project, err := ParseCsproj(path(root, "App/App.csproj"))
			if err != nil {
				t.Fatal(err)
			}
			declaration := project.Declarations["a"]
			if code, _, _ := strings.Cut(declaration.Problem, ":"); code != tc.problem {
				t.Errorf("problem %q, want %q", declaration.Problem, tc.problem)
			}
			if got := project.Packages.ToSlice(); len(got) != 1 || got[0].Requested != tc.version {
				t.Errorf("packages %+v, want A %q", got, tc.version)
			}
			if tc.version != "" && (declaration.VersionSource != VersionCentral || declaration.VersionOwner != path(root, "Directory.Packages.props")) {
				t.Errorf("declaration %+v, want a central version", declaration)
			}
		})
	}
}

// Restore evaluates a project whose TargetFrameworks names one framework
// with TargetFramework set to it, so what a condition on that framework
// declares or sets is there, and what a condition on another does is not.
func TestSingleTargetFrameworksIsEvaluatedForItsFramework(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Directory.Build.props": `<Project><PropertyGroup Condition="'$(TargetFramework)' == 'net8.0'"><AVersion>1.0.0</AVersion></PropertyGroup></Project>`,
		"Net8.props":            `<Project />`,
		"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;</TargetFrameworks></PropertyGroup>
<Import Project="../Net8.props" Condition="'$(TargetFramework)' == 'net8.0'" />
<Import Project="../Outer.props" Condition="'$(TargetFramework)' == '' And Exists('../Outer.props')" />
<ItemGroup><PackageReference Include="A" Version="$(AVersion)" Condition="'$(TargetFramework)' == 'net8.0'" />
<PackageReference Include="B" Version="1.0.0" Condition="'$(TargetFramework)' == 'net9.0'" />
<PackageReference Include="C" Version="1.0.0" Condition="'$(TargetFramework)' == ''" />
<PackageReference Include="D" Version="1.0.0" /></ItemGroup></Project>`,
	})
	project, err := ParseCsproj(path(root, "App/App.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for ref := range project.Packages {
		got[ref.Name] = ref.Requested
	}
	if len(got) != 2 || got["A"] != "1.0.0" || got["D"] != "1.0.0" {
		t.Errorf("packages %v, want A and D 1.0.0", got)
	}
	if sites := project.Versions["a"].Sites; len(sites) != 1 || sites[0].Property != "AVersion" || sites[0].Frameworks != nil {
		t.Errorf("sites of A %+v, want the property AVersion for the whole project", sites)
	}
	if _, read := project.InputRevisions[path(root, "Net8.props")]; !read || project.TargetFrameworks.Len() != 1 {
		t.Errorf("inputs %v, frameworks %v", project.InputRevisions, project.TargetFrameworks)
	}
}
