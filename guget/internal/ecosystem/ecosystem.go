// Package ecosystem defines what guget knows about a package ecosystem other
// than through NuGet: the projects a workspace declares, their dependencies,
// what the registry says about them, and how to change a declared version.
//
// Each ecosystem is an Adapter. Adapters read manifests and lockfiles and talk
// to registries in-process; they do not run the ecosystem's package manager to
// inspect a workspace. Running the package manager is left to install/restore.
package ecosystem

import (
	"context"
	"net/http"
	"strings"

	"github.com/nulifyer/guget/internal/edit"
)

// ID names an ecosystem in output and on the command line.
type ID string

const (
	NuGet  ID = "nuget"
	NPM    ID = "npm"
	LibMan ID = "libman"
	Go     ID = "go"
	Cargo  ID = "cargo"
	PyPI   ID = "pypi"
	Maven  ID = "maven"
)

// UserAgent identifies guget to registries. Maven Central and crates.io ask
// automated clients to say who they are.
const UserAgent = "guget (+https://github.com/nulifyer/guget)"

// HTTPDoer sends HTTP requests; *http.Client satisfies it. Adapters take one
// so tests can serve registries from httptest.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Project is one manifest guget can manage.
type Project struct {
	Ecosystem ID `json:"ecosystem"`
	// Manifest is the absolute path of the file that declares the project's
	// dependencies (package.json, libman.json, a .csproj).
	Manifest string `json:"manifest"`
	Name     string `json:"name"`
	// Tool is the package manager that installs the project: npm, bun, pnpm,
	// yarn, libman, or dotnet.
	Tool string `json:"tool"`
	// Lockfile is the absolute path of the lockfile that resolved the project,
	// or empty when it has none.
	Lockfile string `json:"lockfile,omitempty"`
	// WorkspaceRoot is the manifest of the workspace the project belongs to,
	// or empty for a standalone project or the root itself.
	WorkspaceRoot string       `json:"workspaceRoot,omitempty"`
	Dependencies  []Dependency `json:"dependencies"`
	// Inputs are the absolute paths of every file whose change alters what
	// Load reports for the project: the manifest, the lockfile, catalogs,
	// property files, and registry settings, including ones that do not
	// exist yet but would be read if created. guget watches them.
	Inputs []string `json:"-"`
}

// Dependency is one declared dependency of a project.
type Dependency struct {
	Name string `json:"name"`
	// Kind is the section that declares it, in the ecosystem's own words:
	// dependencies, devDependencies, peerDependencies, optionalDependencies
	// (npm); require, indirect (Go); dependencies, dev-dependencies,
	// build-dependencies (Cargo); dependencies, optional, dev, or a group
	// name (Python); implementation, api, testImplementation, compile, test,
	// plugin, platform (JVM); "library" for a LibMan library; "vendored" for
	// files copied into the project with no manifest. The TUI shortens the
	// ones it knows into a tag.
	Kind string `json:"kind"`
	// Role is what the dependency is for, in words every ecosystem shares;
	// Kind keeps the ecosystem's own.
	Role Role `json:"role,omitempty"`
	// Spec is the declared expression as written: "^18.2.0", "catalog:",
	// "workspace:*", "3.5.1". It is empty for vendored files.
	Spec string `json:"spec"`
	// EffectiveSpec is the expression after indirection such as a catalog,
	// or Spec when there is none.
	EffectiveSpec string `json:"effectiveSpec"`
	// Resolved is the installed version according to the lockfile or the
	// vendored file, or empty when unknown.
	Resolved string `json:"resolved,omitempty"`
	// VersionOwner is the file whose edit changes the version: the manifest,
	// or the file holding a catalog entry.
	VersionOwner string `json:"versionOwner"`
	// Via says how the version reaches the declaration when it is not
	// written on it; empty when it is.
	Via Via `json:"via,omitempty"`
	// VersionRef names the shared entry that holds the version when Via is
	// set: a catalog entry, a [versions] key, a property name. Every
	// declaration with the same VersionOwner and VersionRef changes with it.
	VersionRef string `json:"versionRef,omitempty"`
	// Source is where the package comes from: a registry URL or a LibMan
	// provider.
	Source string      `json:"source,omitempty"`
	Edit   EditSupport `json:"edit"`
}

// Role is what a dependency is for, across ecosystems.
type Role string

const (
	RoleRuntime  Role = ""         // needed at run time
	RoleDev      Role = "dev"      // development and tests only
	RolePeer     Role = "peer"     // expected from the consumer (npm peers)
	RoleOptional Role = "optional" // installed when available, or an extra
	RoleBuild    Role = "build"    // build tooling: plugins, build scripts, annotation processors
	RoleIndirect Role = "indirect" // needed by another dependency, listed for pinning (Go // indirect)
	RolePlatform Role = "platform" // a BOM or platform that aligns other versions
	RoleManaged  Role = "managed"  // sets a version for others to use (dependencyManagement, [workspace.dependencies])
	RoleParent   Role = "parent"   // the project's parent POM
	RoleVendored Role = "vendored" // files copied into the project, with no manifest entry
	RoleCompile  Role = "compile"  // compile time only, not shipped (compileOnly, provided)
)

// Via is how a version reaches a declaration that does not write it.
type Via string

const (
	ViaCatalog   Via = "catalog"   // a pnpm, yarn, or bun catalog, or a Gradle version catalog
	ViaProperty  Via = "property"  // a Maven property, gradle.properties, or a build-script variable
	ViaWorkspace Via = "workspace" // inherited from the workspace (Cargo workspace = true)
	ViaOverride  Via = "override"  // an npm override or yarn resolution
)

// EditSupport says whether guget can change the dependency's version.
type EditSupport struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
}

// Assessment is what a registry says about one dependency.
type Assessment struct {
	// Wanted is the highest published version the effective spec allows, as
	// npm outdated reports it. Empty when the spec is not a version range.
	Wanted string `json:"wanted,omitempty"`
	// Latest is the version the registry recommends (npm's latest dist-tag,
	// a CDN's current version).
	Latest string `json:"latest,omitempty"`
	// Deprecated is the deprecation message of the resolved version, or why
	// it was yanked or retracted.
	Deprecated string `json:"deprecated,omitempty"`
	// Successor names a newer major version published under another name,
	// which changing a version cannot reach: Go's /vN module paths, as
	// "example.com/mod/v3 v3.1.0".
	Successor string `json:"successor,omitempty"`
	// Source is the registry that answered, when Load could only guess it
	// (Maven tries several repositories in turn). Empty means dep.Source.
	Source     string     `json:"source,omitempty"`
	Advisories []Advisory `json:"advisories"`
	// Err is set when the registry could not answer for this dependency.
	// Wanted, Latest, and Deprecated are then unknown.
	Err string `json:"error,omitempty"`
	// AdvisoryErr is set when advisories could not be checked, though the
	// registry answered: Advisories is then incomplete, but the versions
	// still stand. A deliberate skip, such as a private package that must
	// not reach a public advisory service, starts with NotChecked; anything
	// else is a failure worth retrying.
	AdvisoryErr string `json:"advisoryError,omitempty"`
}

// NotChecked prefixes an AdvisoryErr that reports a deliberate skip rather
// than a failure.
const NotChecked = "not checked: "

// Deliberate reports whether an AdvisoryErr is a deliberate skip.
func Deliberate(advisoryErr string) bool { return strings.HasPrefix(advisoryErr, NotChecked) }

// Advisory is one known vulnerability affecting the resolved version.
type Advisory struct {
	Title    string `json:"title"`
	Severity string `json:"severity"`
	URL      string `json:"url"`
	// Range is the vulnerable version range the advisory states.
	Range string `json:"range"`
	// Fixed is the lowest version that fixes the advisory for the resolved
	// version, or empty when none is published.
	Fixed string `json:"fixed"`
}

// Adapter is one ecosystem's implementation.
type Adapter interface {
	ID() ID
	// Wants reports whether the workspace walk should hand this adapter a
	// file with this base name.
	Wants(name string) bool
	// Load reads the projects declared by the files the walk collected,
	// beneath root. It does no network access. Warnings describe files that
	// could not be read completely.
	Load(root string, files []string) (projects []Project, warnings []string)
	// Assess asks the registries about every dependency of projects, which
	// all came from this adapter's Load. Each package is fetched once however
	// many projects use it. result[i][j] describes projects[i].Dependencies[j].
	//
	// Package names are private information: only packages that come from
	// the ecosystem's public registry may be sent to a public service such
	// as OSV. A package from a private registry or index is checked against
	// that registry alone, or not at all.
	Assess(ctx context.Context, projects []Project) [][]Assessment
	// UpdateVersion plans changing the version of project.Dependencies[dep]
	// to version, keeping the spec's style (a ^ range stays a ^ range). The
	// index, not the name, picks the declaration: a package can be declared
	// more than once (renamed, under different markers or targets).
	UpdateVersion(project Project, dep int, version string) (edit.Change, error)
	// Versioning is the ecosystem's version rules.
	Versioning() Versioning
	// Info describes the ecosystem for display and for editors.
	Info() Info
	// PackageURL is the package's page on the ecosystem's public index, or
	// empty when dep does not come from the public registry: a private
	// package must not be linked to a public site that may host another
	// package of the same name.
	PackageURL(dep Dependency) string
}

// Info describes an ecosystem.
type Info struct {
	// DisplayName is how people write the ecosystem's name: "npm", "Go",
	// "Cargo", "Python", "Maven/Gradle".
	DisplayName string
	// Manifests are the file names Wants accepts, as globs where a family of
	// names is accepted ("requirements*.txt"). Editors activate on them.
	Manifests []string
	// Registries shortens public registry hosts for a narrow Source column,
	// such as "registry.npmjs.org" to "npmjs".
	Registries map[string]string
}

// Versioning is one ecosystem's version rules, so that the TUI and CLI can
// compare versions and describe specs without knowing the ecosystem.
type Versioning interface {
	// Compare orders a and b: negative when a is older. ok is false when
	// either is not a version of this ecosystem.
	Compare(a, b string) (c int, ok bool)
	// Floor is the version a spec is written at: "^1.2.3" and "1.2.3" give
	// "1.2.3", ">=2.0,<3" gives "2.0". It is empty when the spec names no
	// single version guget can rewrite.
	Floor(spec string) string
	// Rewrite is spec moved to version in the spec's own style: "^1.2.3" to
	// 2.0.0 is "^2.0.0". ok is false when the spec has no style to keep.
	Rewrite(spec, version string) (string, bool)
}

// LockfileRefresher is an Adapter that can bring a project's lockfile up to
// date after its manifest changes. guget only edits manifests; regenerating
// a lockfile needs the package manager's resolver, so it runs the tool.
type LockfileRefresher interface {
	// RefreshCommands are the commands, run in order, that update project's
	// lockfile to match its manifest without upgrading anything else.
	// changed lists the dependencies (indexes into project.Dependencies)
	// guget edited since the lockfile was last updated, for tools that can
	// limit an update to them; it may be empty. ok is false when the project
	// has no lockfile or the adapter knows no command.
	RefreshCommands(project Project, changed []int) (commands []Command, ok bool)
}

// Command is one program run in Dir. Env adds variables to guget's own
// environment ("GOTOOLCHAIN=local").
type Command struct {
	Dir  string
	Argv []string
	Env  []string
}

// Newer reports whether a is a newer version than b under v. Versions v
// cannot compare are not newer.
func Newer(v Versioning, a, b string) bool {
	c, ok := v.Compare(a, b)
	return ok && c > 0
}
