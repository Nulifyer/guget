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
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/timing"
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
	// LockOutdated says how Lockfile no longer fits what the project
	// declares, as "bun.lock is out of date: it lacks zod": the next
	// install resolves again. Empty when it fits, or when guget cannot
	// tell. Graph then resolves the difference itself.
	LockOutdated string `json:"lockOutdated,omitempty"`
	// WorkspaceRoot is the manifest of the workspace the project belongs to,
	// or empty for a standalone project or the root itself.
	WorkspaceRoot string       `json:"workspaceRoot,omitempty"`
	Dependencies  []Dependency `json:"dependencies"`
	// Platforms are what the project declares it runs on, in the
	// ecosystem's own words: target frameworks ("net8.0"), a requires-python
	// specifier, a rust-version, a go line, a Java release ("17"). Empty
	// when it declares none.
	// Each PublishedVersion's Compat is judged against them.
	Platforms []string `json:"platforms,omitempty"`
	// Inputs are the absolute paths of every file whose change alters what
	// Load reports for the project: the manifest, the lockfile, catalogs,
	// property files, and registry settings, including ones that do not
	// exist yet but would be read if created. guget watches them.
	Inputs []string `json:"-"`
	// Loads are the files of the project that its package manager loads
	// and runs even for a lockfile-only update, which runs no install
	// scripts: pnpm's .pnpmfile.cjs, the Yarn release a yarnPath names.
	// The tool needs them to resolve, so guget cannot leave them out; the
	// TUI says they run. Absolute paths; empty when there are none.
	Loads []string `json:"-"`
	// Imported is set for a file other projects import, which the adapter
	// lists so its own declarations can be seen and edited on their own
	// (NuGet's Directory.Packages.props). Its declarations are those of
	// the projects that import it, so All Projects shows them only through
	// those projects.
	Imported bool `json:"imported,omitempty"`
	// References are the manifests of the workspace's projects this one
	// builds against, directly or through another (NuGet's
	// ProjectReference), as absolute paths. A package such projects share
	// is restored together, so u gives them one version where it can.
	// Empty when it has none or the ecosystem does not say.
	References []string `json:"-"`
	// Moved, which guget sets and Load does not, are the moves of an update:
	// an UpdateLimiter then judges what the new versions of the other packages
	// allow, not the installed ones. Nil when nothing moves.
	Moved *Moves `json:"-"`
	// Prereleases, which guget sets too, says that the update target always
	// counts prereleases.
	Prereleases bool `json:"-"`
	// LockIncludes are the manifests of other projects of the workspace
	// whose packages this project's lockfile resolves too, directly or
	// through another, as absolute paths: a crate another Cargo workspace
	// depends on by path. An edit of one changes this lockfile; unlike
	// References, the projects keep versions of their own.
	LockIncludes []string `json:"-"`
}

// Moves are what one update moves. An adapter may remember answers by the
// pointer.
type Moves struct {
	// To is the version the package name moves to in the project of manifest,
	// or "" where it stays.
	To func(manifest, name string) string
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
	// Constraints are the limits a file outside the declaration puts on
	// the dependency: pip's constraints files (-c). EffectiveSpec includes
	// them; they are kept apart because they hold a Pinned dependency too.
	// Empty when nothing constrains it.
	Constraints string `json:"constraints,omitempty"`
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
	Source string `json:"source,omitempty"`
	// SourceName is the name the project's configuration gives Source (a
	// NuGet source key), for the Source column; empty when it gives none.
	SourceName string `json:"-"`
	// Remote is true when the package comes from a registry that Source
	// does not name: NuGet leaves Source empty when several configured
	// sources may serve the package, and the assessment's Source says
	// which one answered.
	Remote bool        `json:"-"`
	Edit   EditSupport `json:"edit"`
	// Condition is when the declaration applies, as written: a target
	// framework condition, a PEP 508 marker, a Cargo cfg target. Empty when
	// it always applies.
	Condition string `json:"condition,omitempty"`
	// ReferenceOwner is the file that declares the reference when that is
	// not Manifest: the project file of a central package version, the props
	// file of a global reference, an inherited POM. Empty means Manifest.
	ReferenceOwner string `json:"referenceOwner,omitempty"`
	// Pinned is true when the declaration names one exact version someone
	// pinned on purpose: Cargo "=1.2.3", Python "===1.2.3", NuGet and Maven
	// "[1.2.3]", Gradle strictly or "1.2.3!!". An exact version a tool
	// writes by default is not one: npm's "1.2.3" under save-exact, or
	// Python's "==1.2.3" from pip freeze. The TUI's keys ask before they
	// move a pin; its update of every row shown, and the CLI's update
	// --all, skip it.
	Pinned bool `json:"pinned,omitempty"`
	// Held is true when the declaration is a range someone narrowed on
	// purpose, judged on EffectiveSpec: npm "~5.4.2", "5.4.x", "18", or a
	// range with an upper bound; Cargo "~1.2.3", "1.2.*", or an upper bound;
	// Python "~=1.4", "==1.4.*", or an upper bound; NuGet and Maven ranges
	// with an upper bound, NuGet "1.2.*", Gradle "1.2.+". A form a tool
	// writes by default is never a hold: npm's "^1.2.3" (or "~1.2.3" under
	// save-prefix "~"), Cargo's "1.2.3", Poetry's "^1.2". u stays inside a
	// hold without asking; going past it asks, as for a pin, and the
	// rewrite keeps its form ("~5.4.2" to "~7.0.2", "18.x" to "19.x").
	// Ctrl+U and the CLI's update --all take the newest version inside
	// it. The TUI calls a hold "pinned", as people do. A PeerRange is a
	// hold whatever its form, and does not move inside itself either.
	Held bool `json:"held,omitempty"`
	// HoldByHand is true for a Held declaration whose hold Guget does not
	// write, whatever its form: a packages.config's allowedVersions, which
	// stands beside the version. Only an edit by hand goes past it.
	HoldByHand bool `json:"-"`
	// PinsFor are the manifests of the projects whose restores take the
	// version although no project declares the package: a NuGet
	// PackageVersion under CentralPackageTransitivePinningEnabled sets the
	// version of a package its projects only get through others. Empty for
	// a declaration a project makes.
	PinsFor []string `json:"-"`
	// Notes are detail lines the adapter writes about the declaration, such
	// as a global reference or the central version an override replaces.
	Notes []Note `json:"notes,omitempty"`
}

// PeerRange reports whether d states, in its own declaration, which versions
// a consumer may bring: an npm peerDependencies range. Raising it inside
// itself would shut consumers out. One that takes its range from elsewhere,
// such as a catalog entry, follows that.
func (d Dependency) PeerRange() bool { return d.Role == RolePeer && d.Via == "" }

// Note is one labelled detail line about a dependency.
type Note struct {
	Label string `json:"label"`
	Text  string `json:"text"`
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
	RoleDownload Role = "download" // downloaded on restore and not referenced (NuGet PackageDownload); Edit.Supported is false
	RoleImplicit Role = "implicit" // added by the SDK or build evaluation, not written by the project
	// RoleTransitive is a package the project does not declare but gets
	// because another package requires it, read from the resolved graph
	// (TransitiveProject). Its Edit is never Supported: it moves through a
	// fix (FixKind).
	RoleTransitive Role = "transitive"
)

// Via is how a version reaches a declaration that does not write it.
type Via string

const (
	ViaCatalog   Via = "catalog"   // a pnpm, yarn, or bun catalog, or a Gradle version catalog
	ViaProperty  Via = "property"  // a Maven or MSBuild property, gradle.properties, or a build-script variable; an MSBuild one is numbered ("V #2") when target frameworks read different definitions of it
	ViaWorkspace Via = "workspace" // inherited from the workspace (Cargo workspace = true)
	ViaOverride  Via = "override"  // an npm override or yarn resolution
	ViaCentral   Via = "central"   // a central package version (Directory.Packages.props); VersionRef is the package ID, numbered ("A #2") when projects read different entries of it
	ViaImport    Via = "import"    // declared in a file the project imports (NuGet's Directory.Build.props, a GlobalPackageReference); VersionRef as for ViaCentral
)

// EditSupport says whether guget can change the dependency's version.
type EditSupport struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
	// Removable is true when guget cannot rewrite the version but can
	// delete the declaration: a git, path, or URL dependency, or a range,
	// written in the project's own manifest. A Supported declaration is
	// always removable.
	Removable bool `json:"removable,omitempty"`
}

// Assessment is what a registry says about one dependency.
type Assessment struct {
	// Versions are every published version of the package, newest first,
	// flagged for the project that declares the dependency: Unlisted for
	// versions its package manager would not install, Compat against its
	// Platforms. Empty when the adapter does not list them yet.
	Versions []PublishedVersion `json:"versions,omitempty"`
	// Unserved are newer versions the source does not serve yet, newest
	// first. They are not in Versions.
	Unserved []UnservedVersion `json:"-"`
	// Unanswered are the sources that failed while another one answered,
	// so Versions may lack versions only they have. Without any answer Err
	// is set instead.
	Unanswered []SourceProblem `json:"-"`
	// Recommended is the registry's own pointer to the version a new
	// install gets, when the registry keeps one that may be older than the
	// newest stable version (npm's latest dist-tag). A latest-version update
	// never goes past it. Usually empty.
	Recommended string `json:"recommended,omitempty"`
	// Resolved is the version the dependency is at, read from Versions,
	// when Load could not tell it and the spec's Floor does not name it:
	// for NuGet, the version restore picks for a floating version or a
	// range without an inclusive lower bound. It is the version the update
	// policy starts from in place of Dependency.Resolved. Usually empty.
	Resolved string `json:"resolved,omitempty"`
	// AdvisoryVersion is the version Advisories are of when no lockfile
	// says which one is installed: the newest the declaration allows, as an
	// install would take. Empty when Advisories are of Dependency.Resolved
	// or Resolved.
	AdvisoryVersion string `json:"advisoryVersion,omitempty"`
	// Deprecated is the deprecation message of the resolved version, or why
	// it was yanked or retracted.
	Deprecated string `json:"deprecated,omitempty"`
	// Successor names a newer major version published under another name,
	// which changing a version cannot reach: Go's /vN module paths, as
	// "example.com/mod/v3 v3.1.0".
	Successor string `json:"successor,omitempty"`
	// Source is the registry that answered, when Load could only guess it
	// (Maven tries several repositories in turn). Empty means dep.Source.
	// With Err, it may name the registry that was asked instead: where
	// LibMan looked for the package a vendored folder is named after.
	Source string `json:"source,omitempty"`
	// SourceName is the name the project's configuration gives Source (a
	// NuGet source key); empty when it gives none.
	SourceName string     `json:"-"`
	Advisories []Advisory `json:"advisories"`
	// Err is set when the registry could not answer for this dependency.
	// Versions and Deprecated are then unknown.
	Err string `json:"error,omitempty"`
	// AdvisoryErr is set when advisories could not be checked, though the
	// registry answered: Advisories is then incomplete, but the versions
	// still stand. A deliberate skip, such as a private package that must
	// not reach a public advisory service, starts with NotChecked; anything
	// else is a failure worth retrying.
	AdvisoryErr string `json:"advisoryError,omitempty"`
	// AdvisoriesPending marks an answer given before the advisories were
	// fetched, so a slow advisory source does not hold up the versions. A
	// later emit for the same dependency replaces it.
	AdvisoriesPending bool `json:"-"`
	// Platforms are the project's Platforms as the adapter learned them
	// while assessing, when Load could not read them from the workspace's
	// files: a Maven project's Java release set by a parent POM in a
	// repository. Every assessment of the project carries them; Versions'
	// Compat is judged against them. Empty leaves Project.Platforms.
	Platforms []string `json:"-"`
}

// AssessedPlatforms are the Platforms the assessments of one project's
// dependencies learned (Assessment.Platforms), or nil.
func AssessedPlatforms(assessments []Assessment) []string {
	for _, a := range assessments {
		if len(a.Platforms) > 0 {
			return a.Platforms
		}
	}
	return nil
}

// NotChecked prefixes an AdvisoryErr, or an Assessment's Err, that reports
// a deliberate skip rather than a failure.
const NotChecked = "not checked: "

// Deliberate reports whether an AdvisoryErr or Err is a deliberate skip.
func Deliberate(advisoryErr string) bool { return strings.HasPrefix(advisoryErr, NotChecked) }

// Advisory is one known advisory affecting the resolved version: a
// vulnerability, or an informational notice such as RustSec's unmaintained.
type Advisory struct {
	// ID is the advisory's own identifier, such as GHSA-xxxx-xxxx-xxxx or
	// RUSTSEC-2024-0375, or empty when the source gives none.
	ID string `json:"id"`
	// Aliases are the other identifiers of the same advisory, such as its
	// CVE and the copies other databases publish.
	Aliases  []string `json:"aliases"`
	Title    string   `json:"title"`
	Severity string   `json:"severity"`
	URL      string   `json:"url"`
	// Range is the vulnerable version range the advisory states.
	Range string `json:"range"`
	// Fixed is the lowest version that fixes the advisory for the resolved
	// version, or empty when none is published.
	Fixed string `json:"fixed"`
	// Informational is empty for a vulnerability. Otherwise it names the
	// kind of notice, such as unmaintained, unsound, or notice (RustSec's
	// informational advisories), which does not make a package vulnerable.
	Informational string `json:"informational,omitempty"`
}

// Vulnerability reports whether the advisory is a vulnerability rather than
// an informational notice.
func (a Advisory) Vulnerability() bool { return a.Informational == "" }

// Same reports whether a and b are the same advisory: by ID, by URL, or
// for advisories with neither by title.
func (a Advisory) Same(b Advisory) bool {
	return a.ID != "" && a.ID == b.ID || a.URL != "" && a.URL == b.URL || a.ID == "" && a.URL == "" && a.Title != "" && a.Title == b.Title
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
	// many projects use it. It calls emit once for each dependency,
	// with a describing projects[project].Dependencies[dep], as soon as that
	// answer is ready, and returns after the last call. An answer with
	// AdvisoriesPending comes before the complete one for the same
	// dependency, which replaces it. emit is never called
	// from two goroutines at once. An adapter that gathers every answer
	// before it has any passes them on with EmitAll; AssessAll collects the
	// calls for a caller that wants them all at once.
	//
	// Package names are private information: only packages that come from
	// the ecosystem's public registry may be sent to a public service such
	// as OSV. A package from a private registry or index is checked against
	// that registry alone, or not at all.
	Assess(ctx context.Context, projects []Project, emit func(project, dep int, a Assessment))
	// UpdateVersion plans moving project.Dependencies[dep] to version. The
	// index, not the name, picks the declaration: a package can be declared
	// more than once (renamed, under different markers or targets).
	//
	// When version is inside the declared spec and the project's package
	// manager can move its lockfile to exactly that version without touching
	// the manifest (cargo update --precise, uv lock --upgrade-package), the
	// update is that command alone, as the tool's own update would do it.
	// Otherwise it is a manifest edit keeping the spec's style (a ^ range
	// stays a ^ range, an exact pin stays exact). It may read files and ask
	// the registries the project uses, under the same privacy rule as Assess;
	// it runs nothing.
	//
	// pending are the edits planned and not written yet: the update is
	// planned from the files as they leave them (edit.ReadAfter), so several
	// updates of one file are planned one on top of another. A change it
	// returns of a file pending changes too has pending's Before, the file
	// on disk, and an After with both edits, so it takes the pending
	// change's place. An edit of a file pending creates is a creation whose
	// Before is pending's After. Files pending does not change are planned
	// as with nil pending. Guards describe the disk, and those in pending
	// are passed over. project and dep are as Load read them from disk, before pending;
	// the declaration must still be there in the pending files, or the
	// update is refused.
	//
	// When pending already sets the declaration's version, or the property
	// or catalog version it takes it from, to the text this update writes,
	// the change returned adds nothing to pending's. When it sets another
	// one, the error is a *PendingConflictError, except where the ecosystem
	// has a rule of its own: a go.mod keeps the highest requirement. A move
	// of the lockfile alone does not look at pending.
	UpdateVersion(ctx context.Context, pending []edit.Change, project Project, dep int, version string) (Update, error)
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

// Detail is what a Followup learned about a dependency after Assess
// answered for it. A field left empty keeps the assessment's own.
type Detail struct {
	// Successor replaces Assessment.Successor.
	Successor string
	// Limits says that what the adapter's Blockers and Limits answer for
	// any dependency of its project may have changed; one per project will do.
	Limits bool
}

// Followup is an Adapter that can learn some details after Assess has
// answered: a lookup that adds to a row but is not needed to show it, and
// that a slow registry can take long to answer, such as Go's newer major
// versions under another module path. Followups runs after Assess, with
// the same projects and the answers it gave (assessments[i][j] for
// projects[i].Dependencies[j]). It calls emit for each dependency whose
// detail it learned, when it differs from the answer's, and returns when
// nothing more will come or ctx ends. emit is never called from two
// goroutines at once.
//
// A caller that runs Followups marks the Assess before it with
// WithFollowups, so the adapter need not wait for those details there.
// Without the mark, the caller has no later step (the CLI), and the adapter
// need not look for them at all.
type Followup interface {
	Followups(ctx context.Context, projects []Project, assessments [][]Assessment, emit func(project, dep int, d Detail))
}

type followupsKey struct{}

// WithFollowups marks ctx for an Assess whose caller runs Followups next.
func WithFollowups(ctx context.Context) context.Context {
	return context.WithValue(ctx, followupsKey{}, true)
}

type advisoriesKey struct{}

// WithAdvisoriesOnly marks ctx for an Assess whose caller uses only the
// advisories: a second pass over the versions still installed. The adapter
// need not look for more, and what an earlier pass learned stands.
func WithAdvisoriesOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, advisoriesKey{}, true)
}

// AdvisoriesOnly reports whether ctx was marked by WithAdvisoriesOnly.
func AdvisoriesOnly(ctx context.Context) bool {
	marked, _ := ctx.Value(advisoriesKey{}).(bool)
	return marked
}

// FollowsUp reports whether ctx was marked by WithFollowups.
func FollowsUp(ctx context.Context) bool {
	marked, _ := ctx.Value(followupsKey{}).(bool)
	return marked
}

// EmitAll passes results to emit in order: results[i][j] as dependency j of
// project i. Adapters that answer for every dependency at once use it to
// implement Assess.
func EmitAll(results [][]Assessment, emit func(project, dep int, a Assessment)) {
	for i, row := range results {
		for j, a := range row {
			emit(i, j, a)
		}
	}
}

// AssessAll runs a's Assess and collects its answers: result[i][j]
// describes projects[i].Dependencies[j]. A dependency Assess gave no answer
// for keeps the zero Assessment.
func AssessAll(ctx context.Context, a Adapter, projects []Project) [][]Assessment {
	ctx, sp := timing.Start(ctx, timing.Ecosystem, "assess", string(a.ID()))
	defer sp.End()
	out := make([][]Assessment, len(projects))
	for i, project := range projects {
		out[i] = make([]Assessment, len(project.Dependencies))
	}
	var mu sync.Mutex
	a.Assess(ctx, projects, func(project, dep int, assessment Assessment) {
		if project < 0 || project >= len(out) || dep < 0 || dep >= len(out[project]) {
			return
		}
		mu.Lock()
		out[project][dep] = assessment
		mu.Unlock()
	})
	return out
}

// Update is a planned version change of one declaration.
type Update struct {
	// Changes are the file edits, applied together. Empty when the
	// lockfile alone moves.
	Changes []edit.Change
	// Commands move the lockfile to the new version, run in order in each
	// command's Dir: the package manager's own command for updating one
	// package inside its declared spec. guget runs them only as part of a
	// restore the user starts (WithMoves). Empty when Changes are the whole
	// update; a manifest edit leaves the lockfile to the next restore.
	Commands []Command
	// Lock is what the update moves in the lockfile when the adapter
	// writes its lockfiles itself (LockWriter): the package and version a
	// manifest edit asks for, or the move Commands would make. The caller
	// writes every Lock of one lockfile in one WriteLock; Commands are
	// then not run. Empty for an adapter that does not write lockfiles.
	Lock []LockMove
	// Warnings say what the ecosystem's tools do for the version and the
	// update leaves out, a line for each package: "A 2.0.0: install.ps1 not
	// run".
	Warnings []string
}

// LockMove is one package a lockfile update moves.
type LockMove struct {
	Name, Version string
	// Refresh resolves the name again wherever the lockfile has it, as
	// npm update name does, with the project's own dependency moved to
	// Version. Without it, only the project's own dependency moves: the
	// manifest edit's.
	Refresh bool
	// Picked is the manifest whose declaration the user picked Version for
	// (v, update --version), "" for a version guget chose. The lockfile then
	// holds what the tool's command for that very version locks, also when
	// it holds another one the edited manifest admits: npm install
	// NAME@VERSION, cargo update --precise.
	Picked string
	// Exact, with Refresh, is set for a version the user named: the lockfile
	// holds it everywhere the name is, also when the tool's own move would
	// pick another one the requirements allow. A writer that cannot reach it
	// says so in held, or leaves the lockfile.
	Exact bool
}

// LockWriter is an adapter that writes its lockfiles itself, so an update
// needs no package manager: guget resolves what the manifests and the
// moves ask for, the way the tool would, and the lockfile is one more
// file of the update's change.
type LockWriter interface {
	// WritesLock reports whether the adapter writes lockfile at all: npm's
	// adapter writes package-lock.json, not pnpm-lock.yaml.
	WritesLock(lockfile string) bool
	// WriteLock is the change to lockfile that brings it in line with
	// its projects' manifests as changes leave them, with moves made.
	// held lists moves the tree could not make, each "name stays at
	// version: why". ok is false when the adapter does not write that
	// lockfile, or not this change of it (a git dependency to resolve
	// again, for one): the update then keeps to Commands and the next
	// restore, and why says what was left to the tool. A writer that
	// rebuilt old entries past its ordinary resolution names them with
	// NoteRebuilt, and one whose tool rewrites the manifest with the
	// lockfile hands that over with SettleManifest.
	WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []LockMove) (change edit.Change, held []string, ok bool, why string, err error)
}

type settledKey struct{}

// Settled is an edited manifest as the tool leaves it with its lockfile.
type Settled struct {
	Change edit.Change
	// Stays are the removed declarations the tool writes again.
	Stays []Stay
}

// Stay is a removed declaration that the tool keeps at Version, as By, another
// package, needs it.
type Stay struct{ Name, Version, By string }

// WithSettled marks ctx for a WriteLock whose caller also writes the
// manifest SettleManifest hands over, which goes to into.
func WithSettled(ctx context.Context, into *Settled) context.Context {
	return context.WithValue(ctx, settledKey{}, into)
}

// SettleManifest hands the caller of WriteLock the edited manifest as the tool
// leaves it once it has resolved the lockfile (go mod tidy's go.mod): change
// goes from the file on disk to that, in place of the edit. It is false when
// the caller takes none, and the writer then leaves the lockfile.
func SettleManifest(ctx context.Context, change edit.Change, stays ...Stay) bool {
	into, ok := ctx.Value(settledKey{}).(*Settled)
	if ok {
		*into = Settled{change, stays}
	}
	return ok
}

type rebuiltKey struct{}

// WithRebuilt marks ctx for a WriteLock whose caller wants NoteRebuilt's
// line, which goes to into.
func WithRebuilt(ctx context.Context, into *string) context.Context {
	return context.WithValue(ctx, rebuiltKey{}, into)
}

// NoteRebuilt says that WriteLock, called with ctx, rebuilt lockfile's old
// entries of names, which conflicted with the edit: in the log, and to the
// caller that asked (WithRebuilt). Without names it says nothing. A writer
// calls it once, with the names of the whole lockfile.
func NoteRebuilt(ctx context.Context, lockfile string, names []string) {
	if len(names) == 0 {
		return
	}
	line := filepath.Base(lockfile) + ": old entries removed to resolve: " + strings.Join(slices.Sorted(slices.Values(names)), ", ")
	logging.Info("%s", line)
	if into, ok := ctx.Value(rebuiltKey{}).(*string); ok {
		*into = line
	}
}

// SectionMover is an Adapter whose add takes a package out of the section
// that has it, as npm install --save-dev does.
type SectionMover interface {
	// Moved reports whether change, an add of name to a manifest, took name
	// out of a section.
	Moved(change edit.Change, name string) bool
}

// Raiser is an Adapter whose edit of one package can raise, add or drop other
// declarations in the same change, as go get raises the requirements a new
// version needs. The plan lists each one.
type Raiser interface {
	// Raised are the declarations change raises or adds besides name's, and
	// those it drops.
	Raised(change edit.Change, name string) []Raise
}

// Raise is a declaration an edit raises, or with Added adds, or with Dropped
// drops, with another package's.
type Raise struct {
	Name, Version  string
	Added, Dropped bool
}

// JointUpdater is an Adapter that can write several declarations of one
// package in one project in a single change: a NuGet project that
// defines the package once per group of target frameworks, each
// definition moving to its own version. Unlike UpdateVersion for each, it
// never lowers a version: one definition can be written in several places,
// and a place already past its version stays while the others move.
type JointUpdater interface {
	// UpdateVersions is UpdateVersion for deps[i] to versions[i], all of
	// them declarations of one package in project, as one update.
	UpdateVersions(ctx context.Context, pending []edit.Change, project Project, deps []int, versions []string) (Update, error)
}

// AheadReader is an Adapter whose UpdateVersion downloads packages to plan an
// edit. A batch plans its updates one after another; this lets the adapter
// download side by side first what they will read.
type AheadReader interface {
	// ReadAhead readies the UpdateVersion of project.Dependencies[deps[i]]
	// to versions[i], planned in that order with the same ctx, and the
	// WriteLock after them. It downloads nothing they would not, and changes
	// nothing they plan or report: after a failure they download as if it
	// had not run.
	ReadAhead(ctx context.Context, project Project, deps []int, versions []string)
}

// PendingConflictError refuses an update of a version that edits not
// written yet already set to another one, or an add of a declaration they
// already add with another one.
type PendingConflictError struct {
	// File holds the version and Place names it there: a declaration, or
	// the property or catalog entry several share.
	File, Place string
	// Pending is the version as the pending edits leave it, Wanted as the
	// refused update or add would write it.
	Pending, Wanted string
}

func (e *PendingConflictError) Error() string {
	return fmt.Sprintf("%s in %s is already being set to %s and cannot also be set to %s", e.Place, filepath.Base(e.File), e.Pending, e.Wanted)
}

// PendingTakes reports whether an update still has to write wanted at place
// in file, whose text is disk in the file on disk and pending as the
// pending edits leave it. It has not when they wrote wanted there already;
// anything else they wrote is a *PendingConflictError.
func PendingTakes(file, place, disk, pending, wanted string) (bool, error) {
	switch pending {
	case disk:
		return true, nil
	case wanted:
		return false, nil
	}
	return false, &PendingConflictError{File: file, Place: place, Pending: pending, Wanted: wanted}
}

// PendingAdded is for an add of a declaration, or of the shared entry that
// holds its version, that the file on disk lacks and the pending edits
// already add: nil when they write wanted at place in file, so the add has
// nothing left to write there, or a *PendingConflictError.
func PendingAdded(file, place, pending, wanted string) error {
	if pending == wanted {
		return nil
	}
	return &PendingConflictError{File: file, Place: place, Pending: pending, Wanted: wanted}
}

// PendingAt finds was[at], a declaration of the file on disk, among now,
// those of the file as pending edits leave it, for a removal. Both list the
// text of every declaration it could be taken for, such as those of one
// package in one section, in file order. Pending edits that only move
// versions keep the order. Otherwise the text finds it, and it is gone when
// each of now is still one of was. Of declarations with the same text the
// earlier ones went first. It fails when now cannot tell.
func PendingAt(was, now []string, at int) (index int, gone bool, err error) {
	if len(was) == len(now) {
		return at, false, nil
	}
	later := 0
	for _, text := range was[at+1:] {
		if text == was[at] {
			later++
		}
	}
	for i := len(now) - 1; i >= 0; i-- {
		if now[i] != was[at] {
			continue
		}
		if later == 0 {
			return i, false, nil
		}
		later--
	}
	left := slices.Clone(was)
	for _, text := range now {
		i := slices.Index(left, text)
		if i < 0 {
			return 0, false, errors.New("the edits not written yet change its declarations")
		}
		left = slices.Delete(left, i, i+1)
	}
	return 0, true, nil
}

// MoveBatcher is an Adapter whose package manager moves several packages of
// one lockfile in one run: npm update a b, uv lock --upgrade-package a
// --upgrade-package b. guget's update of every outdated package runs the
// lockfile moves (Update.Commands) of each lockfile through it, so a run
// of twenty packages is one tool run per lockfile, not twenty. Adapters
// whose moves take one package per run (cargo update --precise) leave it
// out, and BatchMoves runs each move on its own.
type MoveBatcher interface {
	// BatchMoves joins moves, each the Commands of one Update planned for
	// one lockfile, into runs, in order. Every index of moves is in
	// exactly one run; a move the tool cannot join is a run of its own.
	BatchMoves(moves [][]Command) []MoveRun
}

// MoveRun is commands that make one or more lockfile moves at once.
type MoveRun struct {
	Commands []Command
	// Moves are the indexes, into the moves given to BatchMoves, that the
	// commands make.
	Moves []int
}

// BatchMoves is a's MoveBatcher, or for an adapter without one, each move a
// run of its own; moves with the same commands (workspace members that
// share a lockfile) are one run.
func BatchMoves(a Adapter, moves [][]Command) []MoveRun {
	if b, ok := a.(MoveBatcher); ok {
		return b.BatchMoves(moves)
	}
	return SeparateMoves(moves)
}

// RestoreMover is a Restorer whose restore command can make lockfile moves
// itself, so a restore with moves waiting is still one tool run: npm
// update a b installs as npm install does and moves a and b on the way, and
// uv sync takes uv lock's --upgrade-package.
type RestoreMover interface {
	// RestoreMoves folds runs, the lockfile moves BatchMoves joined for
	// step's lockfile, into step's commands. ok is false when it cannot,
	// and the runs then go before the step's commands.
	RestoreMoves(step RestoreStep, runs []MoveRun) (RestoreStep, bool)
}

// WithMoves is step with moves (each the Commands of one Update planned
// for step's lockfile) made as part of it: joined where the tool takes
// several packages in one run (BatchMoves), and folded into the step's own
// command where the adapter can (RestoreMover); otherwise they run first,
// so the restore installs what they moved. A step with no moves is
// returned as it is.
func WithMoves(a Adapter, step RestoreStep, moves [][]Command) RestoreStep {
	if len(moves) == 0 {
		return step
	}
	out := withMoves(a, step, moves)
	out.Fallbacks = fallbacks(a, step, out, moves)
	return out
}

func withMoves(a Adapter, step RestoreStep, moves [][]Command) RestoreStep {
	runs := BatchMoves(a, moves)
	if m, ok := a.(RestoreMover); ok {
		if folded, ok := m.RestoreMoves(step, runs); ok {
			return folded
		}
	}
	var commands []Command
	for _, run := range runs {
		commands = append(commands, run.Commands...)
	}
	step.Commands = append(commands, step.Commands...)
	return step
}

// MoveRefuser is an Adapter whose lockfile moves ask the tool for one exact
// version, which the tool refuses when another requirement of the project
// rules that version out: uv lock --upgrade-package a==2, cargo update
// --precise 2. A tool that picks the version itself (npm update, poetry
// update) leaves the package where it is instead, and has nothing to fall
// back to.
type MoveRefuser interface {
	// RefusedMove is what to run when the tool refused move, the Commands
	// of one Update: the same move to the newest version, up to the one
	// asked for, that everything else allows. Nil when the tool has no
	// such command, and the move is left out. ok is false for a move of a
	// tool that picks the version itself, whose failure is the step's.
	RefusedMove(move []Command) (instead []Command, ok bool)
}

// fallbacks are the Fallbacks of step, which WithMoves made from base and
// moves.
func fallbacks(a Adapter, base, step RestoreStep, moves [][]Command) map[int][]Command {
	refuser, ok := a.(MoveRefuser)
	if !ok {
		return nil
	}
	var softer [][]Command
	for _, move := range moves {
		instead, ok := refuser.RefusedMove(move)
		if !ok {
			return nil
		}
		if instead != nil {
			softer = append(softer, instead)
		}
	}
	out := map[int][]Command{}
	if len(softer) == 0 {
		// Each move is its own command, before the step's.
		for i := range len(step.Commands) - len(base.Commands) {
			out[i] = nil
		}
		return out
	}
	again := withMoves(a, base, softer)
	if len(again.Commands) != len(step.Commands) {
		return nil
	}
	for i, c := range step.Commands {
		if CommandsKey([]Command{c}) != CommandsKey([]Command{again.Commands[i]}) {
			out[i] = []Command{again.Commands[i]}
		}
	}
	return out
}

// SeparateMoves runs each move on its own, once for moves with the same
// commands. An adapter's BatchMoves uses it for the moves it cannot join.
func SeparateMoves(moves [][]Command) []MoveRun {
	var runs []MoveRun
	at := map[string]int{}
	for i, commands := range moves {
		key := CommandsKey(commands)
		if j, seen := at[key]; seen {
			runs[j].Moves = append(runs[j].Moves, i)
			continue
		}
		at[key] = len(runs)
		runs = append(runs, MoveRun{Commands: commands, Moves: []int{i}})
	}
	return runs
}

// JoinMoves is BatchMoves for a tool whose one-package move is a single
// command whose arguments name the package: join reports, for one move's
// argv, the arguments shared by every move it can run with (its key) and
// the arguments that name its package; ok is false for a move it cannot
// join. Joinable moves with the same key, directory, and environment run
// as one command, key then every move's package arguments, in order.
func JoinMoves(moves [][]Command, join func(argv []string) (key, args []string, ok bool)) []MoveRun {
	type group struct {
		run  int
		args []string
	}
	var runs []MoveRun
	groups := map[string]*group{}
	var single [][]Command
	var singleAt []int
	for i, commands := range moves {
		if len(commands) != 1 {
			single, singleAt = append(single, commands), append(singleAt, i)
			continue
		}
		c := commands[0]
		key, args, ok := join(c.Argv)
		if !ok {
			single, singleAt = append(single, commands), append(singleAt, i)
			continue
		}
		id := CommandsKey([]Command{{Dir: c.Dir, Argv: key, Env: c.Env, ShownEnv: c.ShownEnv}})
		g, seen := groups[id]
		if !seen {
			g = &group{run: len(runs)}
			groups[id] = g
			runs = append(runs, MoveRun{Commands: []Command{{Dir: c.Dir, Argv: key, Env: c.Env, ShownEnv: c.ShownEnv}}})
		}
		if !containsRun(g.args, args) {
			g.args = append(g.args, args...)
		}
		runs[g.run].Moves = append(runs[g.run].Moves, i)
	}
	for _, g := range groups {
		c := &runs[g.run].Commands[0]
		c.Argv = joinArgv(c.Argv, g.args)
	}
	for _, run := range SeparateMoves(single) {
		for j, at := range run.Moves {
			run.Moves[j] = singleAt[at]
		}
		runs = append(runs, run)
	}
	return runs
}

// joinArgv puts args where the key's package arguments go: after the
// program and its subcommand words, before the first option.
func joinArgv(key, args []string) []string {
	at := len(key)
	for i, arg := range key {
		if i > 0 && strings.HasPrefix(arg, "-") {
			at = i
			break
		}
	}
	out := append(append([]string(nil), key[:at]...), args...)
	return append(out, key[at:]...)
}

// containsRun reports whether args appears as a contiguous run in list.
func containsRun(list, args []string) bool {
	for i := 0; i+len(args) <= len(list); i++ {
		if slices.Equal(list[i:i+len(args)], args) {
			return true
		}
	}
	return false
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
	// UpdatePastSpec is true for an ecosystem where u is the newest version
	// the project's platforms can use, whatever the spec allows: an update
	// past the spec rewrites it in its own style (^4.18.0 becomes ^5.3.0,
	// ==2.28.0 becomes ==2.34.2). Every ecosystem but Go sets it. Go's
	// require line is already a minimum, and a new major is another module
	// path, so u there stays on the module's major.
	UpdatePastSpec bool
	// Help is the ecosystem's rows of the help table: what each guget verb
	// does here, and the native command it stands for.
	Help []HelpRow
	// ListPlatforms is true for an ecosystem whose projects are told apart
	// by the platforms they target (NuGet's target frameworks): the
	// Projects panel describes a project by its Platforms.
	ListPlatforms bool
}

// UnusablePlatforms is an adapter that can name which of a project's
// Platforms cannot use a version: NuGet's target frameworks that none of
// the version's frameworks support. guget says so after v writes such a
// version.
type UnusablePlatforms interface {
	UnusableBy(project Project, to PublishedVersion) []string
}

// UpdateBlockers is an adapter that knows, from a version's declared
// dependencies, which other packages a project must update before it can
// take that version: NuGet compares a version's dependency group for each
// target framework with the project's own requests, and npm a version's
// peerDependencies with the project's declarations, and Python a version's
// requirements, in a project whose tool resolves it as a whole. It also knows the
// installed packages whose own dependencies cap the version: NuGet's
// AutoFixture.AutoNSubstitute 4.18.1 allows NSubstitute < 6.0.0 only. guget's update refuses
// such a version until they are updated, and marks the row [deps].
type UpdateBlockers interface {
	// Blockers are the declarations of project that must move before
	// project.Dependencies[dep] can move to to: each one's request is
	// older than to requires. Empty when nothing stands in the way, or
	// nothing is known.
	Blockers(project Project, dep int, to PublishedVersion) []Blocker
}

// PeerBlockers is an UpdateBlockers adapter whose Blockers are the ranges
// packages state for one another (npm's peerDependencies). They can be read
// for a project as an update of several packages would leave it, which says
// whether the versions that move together work together.
type PeerBlockers interface {
	UpdateBlockers
	// BlockersArePeers does nothing: it marks the adapter.
	BlockersArePeers()
}

// LinkedBlockers is an UpdateBlockers adapter whose projects restore with
// the projects they build against (NuGet's ProjectReference), so an update
// in one can need a declaration of another moved. An update of every project
// moves it; one of a single project only says what the others need.
type LinkedBlockers interface {
	// LinkedBlockers are the declarations of other projects, by
	// Blocker.Project and Name, that must move before
	// project.Dependencies[dep] can move to to.
	LinkedBlockers(project Project, dep int, to PublishedVersion) []Blocker
}

// UpdateLimiter is an UpdateBlockers adapter that tells apart the
// blockers no version lifts: another installed package's dependency
// range allows only older versions, or the version needs one the project's
// own requirement on another package rules out (Blocker.Limit). u then takes the
// newest version below the limit, as it stays inside a hold, rather than
// waiting for a move that cannot come.
type UpdateLimiter interface {
	// Limits are the blockers of moving project.Dependencies[dep] to to
	// that no version lifts. Empty when nothing caps it, or nothing is
	// known.
	Limits(project Project, dep int, to PublishedVersion) []Blocker
}

// UpperBounder is an UpdateLimiter that can say, from what it has read, which
// packages a version of one allows only up to some version of theirs. Few do,
// so it tells quickly that an update brings no limit.
type UpperBounder interface {
	UpdateLimiter
	// UpperBounded are the names of the packages to of
	// project.Dependencies[dep] may limit.
	UpperBounded(project Project, dep int, to PublishedVersion) []string
}

// CompanionLimiter is an UpdateBlockers adapter that can also tell the
// declarations u itself keeps below what another update needs, because
// their newer versions are Dropped for the project. The compatible policies
// then leave that update out as well, rather than write a version restore
// refuses next to the one they keep; a and a picked version go ahead.
type CompanionLimiter interface {
	// Companions are the declarations that moving
	// project.Dependencies[dep] to to needs above their Blocker.Ceiling,
	// directly or through its dependencies, as far as the metadata already
	// read says. prereleases is whether the policy offers them.
	Companions(project Project, dep int, to PublishedVersion, prereleases bool) []Blocker
}

// PlannedMove is an update about to be chosen for writing.
type PlannedMove struct {
	Project Project
	Dep     int
	To      string
	// Linked is set when what LinkedBlockers says of the move counts too.
	Linked bool
}

// UpdateReader is an UpdateBlockers and CompanionLimiter that can read what
// Blockers and Companions do not know yet about moves: the dependencies of the versions about to be
// written. Callers do so just before an update, and for the packages shown
// that have one (WithBackground in the TUI).
type UpdateReader interface {
	// Unread reports whether ReadForUpdate has anything to read for
	// moves. It reads nothing itself.
	Unread(moves []PlannedMove, prereleases bool) bool
	// ReadForUpdate reads it, and returns the packages it could not
	// read. Those are left out, and asked for again by the next
	// ReadForUpdate. The moves may be chosen anew after it.
	ReadForUpdate(ctx context.Context, moves []PlannedMove, prereleases bool) []ReadFailure
}

// ReadFailure is a package an UpdateReader or AddLimiter could not read,
// and why.
type ReadFailure struct {
	Name string
	Err  error
}

// RemoveRefusals is an adapter that can tell from what Load read, without
// reading files again, that RemoveDependency refuses a declaration, so the
// TUI says why before it asks to confirm the removal: NuGet refuses a
// Directory.Packages.props row that only sets a version, and a
// PackageDownload.
type RemoveRefusals interface {
	// RemoveRefusal is why project.Dependencies[dep] cannot be removed,
	// in RemoveDependency's words, or "" when it may be.
	RemoveRefusal(project Project, dep int) string
}

// Blocker is one declaration that must update first.
type Blocker struct {
	// Dep is the declaration's index in the project's Dependencies, or -1
	// for a declaration of another project (Project).
	Dep int
	// Project and Name are set for a declaration of another project whose
	// restore the update reaches, such as a project that references this
	// one: Project is its manifest and Name the package it declares.
	Project, Name string
	// Requested is what the declaration asks for now, and Minimum the
	// lowest version the update needs, with ">=" or ">" before it, or,
	// without one, the requirement the declaration's version must meet in
	// the ecosystem's syntax (an npm peer range such as "4.0.18").
	Requested, Minimum string
	// Limit is set when the declaration's version caps the update instead:
	// it allows the package that would move only up to a version the
	// update passes, and no newer version of it is known to allow more.
	// It says what it allows, such as "NSubstitute < 6.0.0"; Minimum is
	// then empty, and nothing the run moves clears it.
	Limit string
	// Sets is what Name, a platform or a BOM, sets whatever else asks for it,
	// such as "com.example:leaf 1.2.0" (NeedGraph.Set).
	Sets string
	// Ceiling is set when u stops the declaration at a version below
	// Minimum (CompanionLimiter): it is that version.
	Ceiling string
	// Lack is set when Name is a package the project does not reference, of
	// which no source has what Minimum asks: "which no source has", or "newest is
	// 2.0.0". Nothing the run moves clears it.
	Lack string
	// Outcome is what the project's tool does instead of refusing a restore,
	// such as "Gradle installs 1.2.0" (HighestTaker), or "".
	Outcome string
	// Tolerated is set when the project's own tool installs the version all
	// the same, at most with a warning, such as a peer under yarn.
	Tolerated bool
}

// Refresher is an adapter that keeps registry sessions between loads, such
// as service indexes, sign-ins, and sources that failed. Refresh drops them,
// so the next request starts afresh, as an explicit reload asks.
type Refresher interface {
	Refresh()
}

// HelpRow is one line of an ecosystem's help table.
type HelpRow struct {
	// Verb is guget's word for the action: "update", "add", "restore".
	Verb string
	// Native is the ecosystem's own command for it, such as "npm update",
	// or empty when it has none.
	Native string
	// Note says how the action differs here, or is empty.
	Note string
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
	// Matches reports whether the ecosystem's resolver would accept version
	// for spec, including its rule for prereleases: "^1.2.0" matches 1.4.0
	// but not 1.5.0-beta.1 under npm. ok is false when the resolver cannot
	// judge spec as a version requirement (a git, path, workspace, or tag
	// spec) or version is not a version of this ecosystem.
	Matches(spec, version string) (match, ok bool)
	// Prerelease reports whether the ecosystem treats version as a
	// prerelease. It is false for a string that is not a version.
	Prerelease(version string) bool
	// Release is version's major, minor, and patch numbers, zero where the
	// version leaves them out. ok is false when version does not start with
	// a numeric release.
	Release(version string) (major, minor, patch int, ok bool)
}

// Change is how far an update moves a version.
type Change int

const (
	// ChangeUnknown is a move whose size cannot be told: one side is not a
	// version with a numeric release.
	ChangeUnknown Change = iota
	ChangePatch
	ChangeMinor
	ChangeMajor
)

func (c Change) String() string {
	switch c {
	case ChangePatch:
		return "patch"
	case ChangeMinor:
		return "minor"
	case ChangeMajor:
		return "major"
	}
	return "unknown"
}

// UpdateType classifies a move from one version to another by the first
// release number that changes, with the caret rule for 0.x: below 1.0.0 the
// first non-zero number is the major one, so 0.2.0 to 0.3.0 is a major
// change and so is 0.0.3 to 0.0.4. A move that keeps the release numbers
// and changes only the prerelease or build (1.2.0-beta.1 to 1.2.0) is a
// patch. The direction of the move does not matter.
func UpdateType(v Versioning, from, to string) Change {
	fMaj, fMin, fPat, ok1 := v.Release(from)
	tMaj, tMin, tPat, ok2 := v.Release(to)
	if !ok1 || !ok2 {
		return ChangeUnknown
	}
	switch {
	case fMaj != tMaj:
		return ChangeMajor
	case fMin != tMin:
		if fMaj == 0 {
			return ChangeMajor
		}
		return ChangeMinor
	case fPat != tPat:
		if fMaj == 0 && fMin == 0 {
			return ChangeMajor
		}
		return ChangePatch
	}
	return ChangePatch
}

// Restorer is an Adapter that can bring projects' lockfiles, or the files a
// manifest names, up to date after guget edits manifests, and make the
// projects ready to build when the user restores (RestoreRequest.Install).
// guget only edits manifests; regenerating a lockfile needs the package
// manager's resolver, so the steps run the tool. Every adapter implements
// it.
type Restorer interface {
	// Restore plans the steps, run in order, that restore the requested
	// projects and any other project in req.Projects that the edits affect
	// (NuGet follows ProjectReference). Projects that share a lockfile
	// share one step. It plans only; it runs nothing. Adapters with nothing
	// to do for a project leave it out.
	Restore(req RestoreRequest) []RestoreStep
}

// RestoreRequest is what Restore plans for.
type RestoreRequest struct {
	// Projects are the workspace's projects of this adapter, as Load
	// returned them.
	Projects []Project
	// Requested are the indexes into Projects to restore.
	Requested []int
	// Changed are files guget wrote since the last restore. NuGet restores
	// the projects that read them (a shared Directory.Packages.props).
	Changed []string
	// Edited maps an index into Projects to the dependencies (indexes into
	// its Dependencies) guget edited since its lockfile was last updated,
	// for tools that can limit an update to them (Gradle's
	// --update-locks). Empty when nothing is pending.
	Edited map[int][]int
	// Install asks for the projects to be made ready to build, as the
	// package manager's own install does: npm install, uv sync, cargo
	// fetch. Those steps set Installs, and Scripts where the tool runs the
	// packages' install scripts or builds. Without it, each step only
	// brings the lockfile in line with the manifests (npm install
	// --package-lock-only --ignore-scripts, uv lock); guget's own restores
	// (r, R, guget restore, --restore) always set it. Adapters whose
	// restore is the same either way (NuGet, LibMan, Maven/Gradle) ignore
	// it.
	Install bool
}

// RestoreStep is commands that bring one lockfile, or one project's
// restored files, up to date.
type RestoreStep struct {
	Commands []Command
	// Fallbacks are, by index into Commands, what to run in place of a
	// command that makes lockfile moves and that the tool refused, so that
	// one impossible move keeps no other change of the run out of the
	// lockfile (MoveRefuser). An empty one goes on without the moves. A
	// command with no entry has none: its failure ends the step.
	Fallbacks map[int][]Command `json:"-"`
	// Label names what the commands bring up to date, for messages: the
	// lockfile's base name ("Cargo.lock"), or for a Files step what is
	// restored ("app's LibMan libraries", "App.csproj").
	Label string
	// Manifests are the projects the step brings up to date.
	Manifests []string
	// Reason says why a project nobody asked for is restored; empty when
	// it was requested.
	Reason string
	// Files is set when the commands restore files a manifest names
	// (libman restore, dotnet restore) rather than update a lockfile:
	// messages say "restore", and name the manifest.
	Files bool
	// Installs is set when the commands install the project's packages
	// (npm install, uv sync, cargo fetch) as well as bring its lockfile up
	// to date: messages say "restore", and Label names the project.
	Installs bool
	// Scripts is set when the commands run code the project or its
	// packages provide: npm's install scripts, a Python build, a Gradle
	// build script. guget runs such a step only when the user asks for a
	// restore, never on its own after an edit.
	Scripts bool
	// Recheck, when set, plans the step again just before it runs, from
	// the files as they are then: NuGet adds --force-evaluate for a
	// locked-mode lock file that an earlier step created. Nil runs the step
	// as planned.
	Recheck func() RestoreStep `json:"-"`
	// Regenerates is set when the step rewrites a lockfile the edits made
	// invalid (NuGet's --force-evaluate), for the result message.
	Regenerates bool `json:"-"`
	// Interactive is set when the commands take --interactive, which lets
	// them ask on the terminal for a source's credentials (dotnet restore).
	// They run in guget's own directory. guget adds the flag, and gives the
	// commands the terminal as input, only when the user asks for an
	// interactive restore; otherwise a prompt fails at once.
	Interactive bool `json:"-"`
	// Notice reads the output of commands that succeeded and says what the
	// success hides that the user must know: install scripts the package
	// manager skipped, which may leave the project unable to build. The
	// text before the first "; " is short enough for a status row; after
	// it comes how to fix it. Empty when there is nothing; nil reads
	// nothing. Only the last command's output is read.
	Notice func(output []string) string `json:"-"`
}

// PerProject plans req one requested project at a time with step, for
// adapters whose projects restore independently, and merges the steps of
// projects that share a lockfile (workspace members). step is given the
// project and its pending edits; it returns false when the project has
// nothing to restore.
func PerProject(req RestoreRequest, step func(project Project, edited []int) (RestoreStep, bool)) []RestoreStep {
	var steps []RestoreStep
	for _, i := range req.Requested {
		if i < 0 || i >= len(req.Projects) {
			continue
		}
		s, ok := step(req.Projects[i], req.Edited[i])
		if !ok || len(s.Commands) == 0 || len(s.Commands[0].Argv) == 0 {
			continue
		}
		steps = append(steps, s)
	}
	return MergeSteps(steps)
}

// RestoreLockfiles is PerProject for an adapter whose step is a lockfile
// command, and each step is labelled with the project's lockfile. refresh
// returns the commands, run in order, that update project's lockfile to
// match its manifest without upgrading anything else. edited lists the
// dependencies (indexes into project.Dependencies) guget changed since the
// lockfile was last updated, for tools that can limit an update to them;
// it may be empty. refresh returns false when the project has nothing to
// refresh or the adapter knows no command. A project about to get its
// first lockfile (go.sum) still gets its commands.
func RestoreLockfiles(req RestoreRequest, refresh func(project Project, edited []int) ([]Command, bool)) []RestoreStep {
	return PerProject(req, func(project Project, edited []int) (RestoreStep, bool) {
		commands, ok := refresh(project, edited)
		return LockfileStep(project, commands), ok
	})
}

// LockfileStep is commands that update project's lockfile, labelled with
// the lockfile's base name, or "<tool> lockfile" before it exists.
func LockfileStep(project Project, commands []Command) RestoreStep {
	label := project.Tool + " lockfile"
	if project.Lockfile != "" {
		label = filepath.Base(project.Lockfile)
	}
	return RestoreStep{Commands: commands, Label: label, Manifests: []string{project.Manifest}}
}

// InstallStep is commands that install project's packages (Install),
// labelled with the project's name, or for a workspace member, which
// installs with its workspace, the workspace folder's name. scripts says
// whether the commands run install scripts or builds (RestoreStep.Scripts).
func InstallStep(project Project, commands []Command, scripts bool) RestoreStep {
	label := project.Name
	if project.WorkspaceRoot != "" {
		label = filepath.Base(filepath.Dir(project.WorkspaceRoot))
	}
	if label == "" {
		label = filepath.Base(filepath.Dir(project.Manifest))
	}
	return RestoreStep{Commands: commands, Label: label, Manifests: []string{project.Manifest}, Installs: true, Scripts: scripts}
}

// MergeSteps merges steps that run the same commands, in order of first
// appearance, joining their Manifests: projects sharing a lockfile run its
// update once.
func MergeSteps(steps []RestoreStep) []RestoreStep {
	var out []RestoreStep
	byKey := make(map[string]int)
	for _, s := range steps {
		key := CommandsKey(s.Commands)
		if i, seen := byKey[key]; seen {
			out[i].Manifests = append(out[i].Manifests, s.Manifests...)
			continue
		}
		byKey[key] = len(out)
		s.Manifests = append([]string(nil), s.Manifests...)
		out = append(out, s)
	}
	return out
}

// CommandsKey identifies a command list, so that steps running the same
// commands can be told apart from others.
func CommandsKey(commands []Command) string {
	var key strings.Builder
	for _, c := range commands {
		key.WriteString(c.Dir + "\x00" + strings.Join(c.Argv, "\x00") + "\x00" + strings.Join(c.Env, "\x00") + "\x00" + strings.Join(c.ShownEnv, "\x00") + "\x01")
	}
	return key.String()
}

// Command is one program run in Dir. Env adds variables to guget's own
// environment ("GOTOOLCHAIN=local"), and is never logged. ShownEnv adds
// variables too, and the log writes them before the command: those that
// change what the tool decides, such as Cargo's
// CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS, so that the logged line run
// in a shell does what guget did. Never a credential.
type Command struct {
	Dir      string
	Argv     []string
	Env      []string
	ShownEnv []string
	// Or are other tools that would do instead of Argv[0], named when
	// none is installed (Bun for npm's package-lock.json).
	Or []string
}

// The interfaces below are what make an adapter a full package manager, as
// guget is for NuGet: finding packages, adding and removing them, listing
// their versions and dependencies, and naming the registries a project uses.
// Every adapter implements all of them; a method refuses with an error that
// says why when its ecosystem cannot do something (Go has no search service,
// for example), and guget shows that error to the user.

// PublishedVersion is one version a registry lists for a package.
type PublishedVersion struct {
	Version string `json:"version"`
	// Published is when the version was published; zero when the registry
	// does not say.
	Published time.Time `json:"published,omitzero"`
	// Deprecated says why the version should not be used: a deprecation
	// message, a yank or retraction reason. Empty when nothing is wrong.
	Deprecated string `json:"deprecated,omitempty"`
	// Prerelease is true for a version the ecosystem treats as a prerelease.
	Prerelease bool `json:"prerelease,omitempty"`
	// Unlisted is true for a version the package manager would not pick for
	// a new install: unlisted, yanked, retracted, or held back by a
	// release-age gate. guget never offers it as an update.
	Unlisted bool `json:"unlisted,omitempty"`
	// Compat is whether the version runs on the asking project's Platforms.
	Compat Compatibility `json:"compat,omitempty"`
	// Reason says why the version is Unlisted, Incompatible or Dropped for the
	// asking project, as a sentence that names the version, when the
	// adapter knows: another build flavour of a Maven artifact, an npm
	// engines.node range the project's own does not meet. The detail
	// panel shows it for a version u passes over. Empty otherwise.
	Reason string `json:"reason,omitempty"`
	// DroppedFor are the platforms a Dropped version dropped, sorted: a
	// floor already on a version that dropped them all loses nothing more
	// by moving to it. Empty when the adapter does not say.
	DroppedFor []string `json:"-"`
	// WarnOnly is set on an Incompatible version that the package manager
	// installs anyway, with a warning: npm only warns (EBADENGINE) about an
	// engines.node range the Node.js in use does not meet. u still passes
	// such a version over, but an installed one is not marked not usable;
	// the detail panel shows Reason as a warning instead.
	WarnOnly bool `json:"warnOnly,omitempty"`
	// Requires are the dependencies the version declares, when the registry
	// gives them in the same answer (NuGet dependency groups, with the
	// target framework as Condition). Empty when not fetched.
	Requires []DeclaredDependency `json:"requires,omitempty"`
	// Platforms are the platforms the version declares support for, in the
	// ecosystem's own words (NuGet's target frameworks), when the registry
	// lists them. Empty when unknown.
	Platforms []string `json:"platforms,omitempty"`
	// Advisories are the version's known vulnerabilities, when the registry
	// lists them for every version (NuGet's registration data), filtered as
	// the asking project's audit settings filter them, or when a
	// VersionMarker looked them up. Empty when unknown.
	Advisories []Advisory `json:"advisories,omitempty"`
}

// SourceProblem is one of a project's sources that could not answer for a
// package, by the name its configuration gives it, and the error.
type SourceProblem struct {
	Source, Err string
}

// UnservedVersion is a version that Registry has published and the source a
// project uses does not serve yet, such as a release an Azure DevOps feed
// has still to pick up from its nuget.org upstream. It is only shown: the
// package manager cannot install it, so nothing offers or writes it.
type UnservedVersion struct {
	Version    string
	Published  time.Time
	Prerelease bool
	// Registry names where the version is, as "nuget.org".
	Registry string
}

// Compatibility is whether a published version runs on a project's
// platforms.
type Compatibility int

const (
	// CompatUnknown is a version nothing is known against; it counts as
	// compatible.
	CompatUnknown Compatibility = iota
	// Compatible is a version that declares support for the project's
	// platforms.
	Compatible
	// Fallback is a version usable only through a fallback the project
	// allows, such as NuGet's AssetTargetFallback.
	Fallback
	// Incompatible is a version the project's platforms cannot use: no
	// matching target framework, a requires-python or rust-version the
	// project does not meet.
	Incompatible
	// Unchecked is a version the adapter stopped short of checking, after
	// every newer one it checked was Incompatible: Go's go-line probes are
	// bounded. Nothing is known against it, but unlike CompatUnknown it
	// does not count as compatible, so the compatible policies pass it
	// over.
	Unchecked
	// Dropped is a version the project can install, but whose package
	// stopped building for the project's platform: NuGet then falls back to
	// its .NET Standard build. The compatible policies pass it over, unless
	// the project is on such a version already.
	Dropped
)

// Disqualifies reports whether the compatible policies pass over a version
// with compatibility c: Incompatible, Unchecked, or Dropped.
func (c Compatibility) Disqualifies() bool {
	return c == Incompatible || c == Unchecked || c == Dropped
}

// NotOffered reports whether a version with compatibility c is kept from
// the project by its platforms: Incompatible or Dropped.
func (c Compatibility) NotOffered() bool { return c == Incompatible || c == Dropped }

func (c Compatibility) String() string {
	switch c {
	case Dropped:
		return "dropped"
	case Compatible:
		return "compatible"
	case Fallback:
		return "fallback"
	case Incompatible:
		return "incompatible"
	case Unchecked:
		return "unchecked"
	}
	return "unknown"
}

// PackageInfo is what the registries a project uses say about one package,
// whether or not the project declares it.
type PackageInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Authors are the package's authors or maintainers, as the registry
	// names them.
	Authors []string `json:"authors,omitempty"`
	License string   `json:"license,omitempty"`
	// Repository is the package's source repository URL, used for release
	// notes; empty when the registry does not name one.
	Repository string `json:"repository,omitempty"`
	// Homepage is the project's site, when it differs from Repository.
	Homepage string `json:"homepage,omitempty"`
	// Source is the registry that answered.
	Source string `json:"source,omitempty"`
	// Versions are every version a new install could pick, newest first,
	// following the package manager's own rules for what to leave out
	// (yanked crates and unlisted versions are left out; deprecated and
	// retracted ones stay, with Deprecated set).
	Versions []PublishedVersion `json:"versions"`
	// LeftOut are the versions the registry has and Versions leaves out:
	// yanked, too new for a release-age gate, or excluded by the project.
	LeftOut []PublishedVersion `json:"-"`
	// Recommended is the registry's own pointer to the version a new
	// install gets, as Assessment.Recommended. Usually empty.
	Recommended string `json:"-"`
	// AddVersion is the version a new declaration gets unless the user
	// picks another, when it was worked out.
	AddVersion string `json:"-"`
	// AddLimit is the newer version AddVersion passes over and why, such as
	// "4.1.1: it needs typescript >=5.6.0, declared as ~5.1.3
	// (package.json)", or empty.
	AddLimit string `json:"-"`
	// AddLeft are the projects AddVersion is not for, among several the
	// package is added to, each with the reason.
	AddLeft []string `json:"-"`
	// Unserved are newer versions Source does not serve yet, newest first.
	Unserved []UnservedVersion `json:"-"`
	// Unanswered are the sources that failed while another one answered.
	Unanswered []SourceProblem `json:"-"`
	// AdvisoryErr says why Versions' Advisories were not looked up, as
	// Assessment.AdvisoryErr does. Only a VersionMarker sets it.
	AdvisoryErr string `json:"-"`
	// Deprecated is a deprecation of the whole package, such as npm's
	// deprecation of every version or an archived Go module.
	Deprecated string `json:"deprecated,omitempty"`
}

// SearchResult is one package a registry search found.
type SearchResult struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Latest is the version the registry recommends.
	Latest string `json:"latest,omitempty"`
	// Downloads is the registry's download count, or 0 when it gives none.
	Downloads int64 `json:"downloads,omitempty"`
	// Source is the registry that answered.
	Source string `json:"source,omitempty"`
	// SourceName is the name the project's configuration gives Source (a
	// NuGet source key); empty when it gives none.
	SourceName string `json:"-"`
	Deprecated string `json:"deprecated,omitempty"`
	// Unconfirmed is set, in a SearchProgress of a source still pending,
	// while the source has yet to say whether it has the package and at
	// which version. Latest is then empty.
	Unconfirmed bool `json:"-"`
}

// PrereleaseSearcher is a PackageManager whose search leaves prereleases
// out unless asked, as NuGet's search API does. With prerelease set, each
// result's Latest is the newest version, prerelease or not.
type PrereleaseSearcher interface {
	SearchPrerelease(ctx context.Context, project Project, query string, limit int, prerelease bool) ([]SearchResult, error)
}

// StreamingSearcher is a PackageManager whose search asks several sources
// at once and can report each source's results as it answers, so a caller
// can show a fast source's results before a slow one answers.
type StreamingSearcher interface {
	// SearchStream searches as SearchPrerelease does, and as Search does
	// with prerelease false, keeping the same results. It calls report
	// first with every source it asks pending, then for each source as it
	// answers or fails, one call at a time, and returns once each source
	// has. A source may report more than once: it stays pending until its
	// last report, and each report replaces its results so far, confirming
	// some, dropping others, or adding more. A canceled ctx ends the
	// sources still pending, which report their failure. A search that
	// cannot start reports only its failure.
	SearchStream(ctx context.Context, project Project, query string, limit int, prerelease bool, report func(SearchProgress))
}

// SearchProgress is one report of a StreamingSearcher's search.
type SearchProgress struct {
	// Source is the source that answered, with Results every package it
	// found so far or Err why it failed; zero in the first report.
	Source  Registry
	Results []SearchResult
	Err     error
	// Pending are the sources still searching.
	Pending []Registry
}

// DeclaredDependency is one dependency a package version declares.
type DeclaredDependency struct {
	Name string `json:"name"`
	// Spec is the version requirement as the package states it.
	Spec string `json:"spec"`
	// Kind is the section, in the ecosystem's words (dependencies,
	// optionalDependencies, an extra's name, a Maven scope).
	Kind string `json:"kind,omitempty"`
	// Condition is a marker, target, or platform the dependency applies
	// under, as written; empty when it always applies.
	Condition string `json:"condition,omitempty"`
}

// GraphNode is one package in a project's resolved dependency graph.
type GraphNode struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Source is the registry the package was resolved from, when the
	// graph's origin records it; empty when unknown. A package from a
	// private source must not be asked about at a public service.
	Source string `json:"source,omitempty"`
	// Direct is true for a package the project declares itself.
	Direct bool `json:"direct,omitempty"`
	// Local is true for a project of the workspace rather than a package
	// from a registry (a NuGet ProjectReference). It is shown on paths but
	// never assessed, looked up, or fixed, so its name reaches no service.
	Local bool `json:"local,omitempty"`
	// Manifest is a Local node's project file, when the graph's origin
	// names it: the node's name may differ from the project's.
	Manifest string `json:"-"`
	// Frameworks are the target frameworks whose resolution has this node,
	// for a graph with more than one (a multi-targeting NuGet project);
	// empty when the graph has one resolution. A node is Direct in each of
	// them.
	Frameworks []string `json:"frameworks,omitempty"`
	// Requires are the nodes this one depends on, in the same Graph, each
	// once.
	Requires []Edge `json:"requires,omitempty"`
}

// ShownVersion is the version a path shows for n: none for a Local
// project, whose version is not a package version (dotnet nuget why shows
// a project reference by name alone).
func (n GraphNode) ShownVersion() string {
	if n.Local {
		return ""
	}
	return n.Version
}

// Edge is one dependency from a GraphNode to another.
type Edge struct {
	// Node is the index of the required node in the same Graph.
	Node int `json:"node"`
	// Spec is the version requirement the requiring package declares for
	// it, as the graph's origin records it ("^4.17.0"); empty when the
	// origin records only the resolved version.
	Spec string `json:"spec,omitempty"`
	// Frameworks are the target frameworks in which the dependency holds,
	// when it does not hold in every framework both nodes are in; empty
	// otherwise.
	Frameworks []string `json:"frameworks,omitempty"`
}

// SortEdges orders edges by node index, as GraphNode.Requires keeps them.
func SortEdges(edges []Edge) {
	sort.SliceStable(edges, func(i, j int) bool { return edges[i].Node < edges[j].Node })
}

// Graph is a project's resolved dependency graph: every package installed,
// direct and transitive, and what requires what.
type Graph struct {
	Nodes []GraphNode `json:"nodes"`
	// From names where the graph came from: the lockfile, or the tool
	// command guget ran, or what guget built it from ("go.mod files").
	From string `json:"from"`
	// Approximate is true when guget resolved the graph itself, without
	// an install having done so: the project has no lockfile, or one that
	// no longer fits it (Project.LockOutdated), or is not restored. An
	// install can decide otherwise.
	Approximate bool `json:"approximate,omitempty"`
	// Outdated says why the graph is not the project's any more: it was
	// read from a lockfile that no longer fits (Project.LockOutdated), and
	// guget could not resolve the difference. Empty for any other graph.
	Outdated string `json:"outdated,omitempty"`
	// Incomplete says what an Approximate graph lacks because a lookup
	// failed: "zod: <the error>", and how many more. Those packages have
	// no version, or none of what they require.
	Incomplete string `json:"incomplete,omitempty"`
}

// Incompletion is a Graph.Incomplete for the lookups that failed, by
// package.
func Incompletion(failed map[string]error) string {
	if len(failed) == 0 {
		return ""
	}
	first := slices.Min(slices.Collect(maps.Keys(failed)))
	why := failed[first].Error()
	if !strings.HasPrefix(why, first) {
		why = first + ": " + why
	}
	if more := len(failed) - 1; more > 0 {
		why += fmt.Sprintf(" (and %d more)", more)
	}
	return why
}

// Frameworks are the target frameworks g's nodes name, sorted; nil for a
// graph with one resolution.
func (g Graph) Frameworks() []string {
	var out []string
	for _, node := range g.Nodes {
		for _, f := range node.Frameworks {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ForFramework is the resolution of one target framework in g: the nodes
// in it and the edges that hold in it, renumbered, with no Frameworks. A
// graph with one resolution is returned as it is.
func (g Graph) ForFramework(framework string) Graph {
	in := func(frameworks []string) bool { return len(frameworks) == 0 || slices.Contains(frameworks, framework) }
	index := make([]int, len(g.Nodes))
	out := Graph{From: g.From, Approximate: g.Approximate, Outdated: g.Outdated, Incomplete: g.Incomplete}
	for i, node := range g.Nodes {
		index[i] = -1
		if in(node.Frameworks) {
			index[i] = len(out.Nodes)
			node.Frameworks, node.Requires = nil, nil
			out.Nodes = append(out.Nodes, node)
		}
	}
	for i, node := range g.Nodes {
		if index[i] < 0 {
			continue
		}
		for _, e := range node.Requires {
			if e.Node < 0 || e.Node >= len(index) || index[e.Node] < 0 || !in(e.Frameworks) {
				continue
			}
			out.Nodes[index[i]].Requires = append(out.Nodes[index[i]].Requires, Edge{Node: index[e.Node], Spec: e.Spec})
		}
		SortEdges(out.Nodes[index[i]].Requires)
	}
	return out
}

// Registry is one package source a project uses.
type Registry struct {
	// Name is the registry's name in the project's configuration (an npm
	// scope, a Cargo registry name, a Maven repository id), or empty.
	Name string `json:"name,omitempty"`
	URL  string `json:"url"`
	// Scope says which packages come from it ("@corp/*", "all",
	// "GOPRIVATE=corp.example/*"), in the ecosystem's own terms.
	Scope string `json:"scope,omitempty"`
	// Public is true for the ecosystem's public registry (registry.npmjs.org,
	// crates.io, proxy.golang.org, PyPI, Maven Central).
	Public bool `json:"public,omitempty"`
	// Authenticated is true when guget found credentials for it; the
	// credentials themselves are never returned.
	Authenticated bool `json:"authenticated,omitempty"`
	// ConfiguredIn is the file or environment variable that names it, or
	// empty for a built-in default.
	ConfiguredIn string `json:"configuredIn,omitempty"`
}

// PackageManager is an Adapter that can do for its ecosystem what guget does
// for NuGet. Methods that need a registry use the registries and credentials
// project's configuration names, exactly as Assess does, and follow the same
// privacy rule: a private package's name never reaches a public service.
type PackageManager interface {
	Adapter
	// Search finds packages matching query in the registries project uses,
	// best match first, at most limit. An ecosystem without a search service
	// looks up query as an exact name instead and returns that package alone,
	// or nothing.
	Search(ctx context.Context, project Project, query string, limit int) ([]SearchResult, error)
	// Package fetches what the registries project uses say about name.
	Package(ctx context.Context, project Project, name string) (PackageInfo, error)
	// Dependencies lists what version of name declares, from registry
	// metadata.
	Dependencies(ctx context.Context, project Project, name, version string) ([]DeclaredDependency, error)
	// Graph reads project's resolved dependency graph from its lockfile, or
	// resolves it from the manifests when the ecosystem keeps none in a file.
	// It runs no tool. It fails, saying why, when the project has no
	// resolution to read.
	Graph(ctx context.Context, project Project) (Graph, error)
	// Registries lists the package sources project uses, public first.
	Registries(project Project) []Registry
	// AddPlaces are where a dependency can be added in project, the default
	// first: each a section ("dependencies", "devDependencies";
	// "implementation", "testImplementation") of a file.
	AddPlaces(project Project) []AddPlace
	// AddDependency plans declaring name at version in kind (an AddPlace's
	// Kind), written the way the project's package manager writes a new
	// dependency (npm's save prefix, a bare Cargo version, a Go require
	// line, the project's existing style for Python and Gradle). It refuses
	// when name is already declared in that kind. Some ecosystems write more
	// than one file (a Gradle version catalog and the build script). ctx
	// limits any request or program the plan needs (NuGet's MSBuild
	// evaluation).
	//
	// pending are the edits planned and not written yet, and the add is
	// planned on top of them as UpdateVersion plans an update. When they
	// already declare name there, or in the shared entry that holds its
	// version, with the text this add writes, the change returned adds
	// nothing to theirs; with another version the error is a
	// *PendingConflictError.
	AddDependency(ctx context.Context, pending []edit.Change, project Project, name, version, kind string) ([]edit.Change, error)
	// Fixes are the ways this ecosystem can move a transitive package to
	// another version, in the order guget prefers them: FixLockMove,
	// FixBumpParent, FixOverride. A kind left out is one the ecosystem's
	// tools cannot do; LockMove and Override then refuse, saying why.
	Fixes() []FixKind
	// LockMove plans moving name, a package in project's resolved graph,
	// to version in the lockfile alone, leaving every manifest as it is:
	// cargo update -p name --precise version. Only a version every package
	// requiring name already allows can be reached this way. It runs
	// nothing; the commands run in the lockfile's directory. It refuses,
	// saying why, when the project's tool cannot move one package in its
	// lockfile, or cannot move it to a version it does not pick itself.
	LockMove(project Project, name, version string) ([]Command, error)
	// Override plans making every package in project's graph that requires
	// name get version, by an entry in the project's own files: npm and bun
	// overrides, pnpm overrides, yarn resolutions, a NuGet PackageReference
	// (central transitive pinning under central package management), a
	// Maven dependencyManagement entry, a Gradle constraint, a uv
	// constraint, a PDM resolution override, a Go require. The lockfile
	// follows on the next restore. It refuses, saying why, where the
	// ecosystem has no such entry (Cargo's [patch] replaces a package's
	// source, not its version).
	//
	// pending are the edits planned and not written yet, and the override is
	// planned on top of them as UpdateVersion plans an update. When they
	// already write this entry with the same text, the change returned adds
	// nothing to theirs; with another version the error is a
	// *PendingConflictError, except that a go.mod keeps the highest
	// requirement.
	Override(ctx context.Context, pending []edit.Change, project Project, name, version string) ([]edit.Change, error)
	// RemoveDependency plans deleting the declaration project.Dependencies[dep],
	// keeping shared entries (catalog entries, version properties, workspace
	// dependencies) that other declarations still use. It refuses, saying
	// why, when the declaration cannot be removed by editing project's files
	// (an inherited or vendored dependency).
	//
	// pending are the edits planned and not written yet, and the removal is
	// planned on top of them as UpdateVersion plans an update: a shared
	// entry goes once they leave nothing that uses it. When they already
	// removed the declaration, the change returned adds nothing to theirs.
	// A file they delete is not deleted a second time.
	RemoveDependency(ctx context.Context, pending []edit.Change, project Project, dep int) ([]edit.Change, error)
}

// A WarningManager is a PackageManager whose adds and removals can leave
// something to do by hand, which it says in Update.Warnings as an update does.
type WarningManager interface {
	PackageManager
	AddWarned(ctx context.Context, pending []edit.Change, project Project, name, version, kind string) (Update, error)
	RemoveWarned(ctx context.Context, pending []edit.Change, project Project, dep int) (Update, error)
}

// A NewestLockMover is a PackageManager whose LockMove takes no version
// for some projects: the tool moves the package to the newest version every
// package requiring it allows (npm update, yarn up -R, poetry update). A
// fix plan's lock move then names that version rather than the lowest
// fixed one, since it is the one the tool picks.
type NewestLockMover interface {
	LockMovesToNewest(project Project) bool
}

// LowOverride is what an override (PackageManager.Override) below the version
// another package in the graph requires does.
type LowOverride int

const (
	// LowOverrideWins: the package gets the override's version.
	LowOverrideWins LowOverride = iota
	// LowOverrideIgnored: the highest version asked for wins, so the
	// override changes nothing.
	LowOverrideIgnored
	// LowOverrideRefused: the tool's restore may refuse it (NuGet's NU1605).
	LowOverrideRefused
)

// A LowOverrider is a PackageManager whose override does not always win.
type LowOverrider interface {
	OverrideBelow(project Project) LowOverride
}

// A HighestTaker is a PackageManager whose tool can install the highest version
// anything in the graph asks for (LowOverrideIgnored), whatever a declaration
// says.
type HighestTaker interface {
	PackageManager
	LowOverrider
	// IsOverride reports whether project.Dependencies[dep] only sets the
	// version of a package that others bring in: a Gradle dependency constraint.
	IsOverride(project Project, dep int) bool
	// Takes reports whether other resolves with project.Dependencies[dep]:
	// project itself, or for a Gradle root script's subprojects and allprojects
	// blocks the projects they configure.
	Takes(project Project, dep int, other Project) bool
	// BelowNeed is what the tool does with project.Dependencies[dep], or with a
	// new declaration in kind when dep is -1, written below needed, which
	// another package asks for. It is "" when the declaration decides.
	BelowNeed(project Project, dep int, kind, needed string) string
}

// A NeedRaiser is a PackageManager whose tool refuses a manifest that declares
// a package below the version the rest of the project needs (Go).
type NeedRaiser interface {
	PackageManager
	// RaiseToNeed says, for each of projects, what naming version for the
	// package name comes to when all of them do. It reads the projects as they
	// are on disk, and writes nothing.
	RaiseToNeed(ctx context.Context, projects []Project, name, version string) []Needed
}

// Needed is what a version named for a package comes to in one project.
type Needed struct {
	// Declares is set when the project's manifest can declare the package, and
	// the rest is about that.
	Declares bool
	// Version is the lowest version the tool accepts there, from the one named
	// up. By is what needs it, "github.com/spf13/cobra v1.8.0", or "" when it
	// is the version named.
	Version, By string
	// Has is the version the manifest declares, or "". Without a declaration,
	// Selected is the version the project builds with; it is only read when By
	// is set.
	Has, Selected string
	// Used is the higher version that builds in Workspace use all the same,
	// because UsedBy, another member or what one requires, needs it, or "".
	Used, UsedBy, Workspace string
	// Unchecked are what could not be read to tell, and why, by manifest.
	Unchecked map[string]error
}

// A NeedGrapher is a HighestTaker whose tool resolves a project more than once,
// each time with other declarations, such as Gradle's compile and runtime
// classpaths. For another HighestTaker the project's Graph is what decides.
type NeedGrapher interface {
	HighestTaker
	// NeedGraphs are the graphs that other, which Takes the declaration,
	// resolves with it. What constrains a package counts as asking for it.
	// There are none when the declaration decides.
	NeedGraphs(ctx context.Context, named NamedVersion, other Project) []NeedGraph
}

// NamedVersion is a version for Project.Dependencies[Dep], or for a new
// declaration of Name in Kind when Dep is -1.
type NamedVersion struct {
	Project             Project
	Dep                 int
	Name, Version, Kind string
	// Override is set for a new declaration that only sets the version of a
	// package others bring in.
	Override bool
	// Along are the other declarations of Name in Project that the same change
	// puts at Version.
	Along []int
}

// NeedGraph is one graph of a project that a declaration takes part in.
type NeedGraph struct {
	Graph Graph
	// Where is where the tool uses the graph, such as "the compile
	// classpath".
	Where string
	// Unread says what the adapter could not read that can also ask for more,
	// or "".
	Unread string
	Err    error
	// Set is the version SetBy gives the package whatever else asks for it, as
	// an enforced platform does, or "".
	Set   string
	SetBy GraphNode
}

// An OverrideReader is a PackageManager whose projects override packages they
// do not declare. Overridden is the package name as project's override sets
// it: its Version is what the override says, a version or a range. ok is
// false when none that Override would rewrite does.
type OverrideReader interface {
	Overridden(project Project, name string) (node GraphNode, ok bool)
}

// FrameworkVersion is the version an override gives a package in some of a
// project's target frameworks.
type FrameworkVersion struct {
	Frameworks []string
	Version    string
}

// A FrameworkOverrider is a PackageManager whose projects resolve their
// packages once per target framework (NuGet), so one package can have a
// version of its own in each. OverrideFrameworks is Override with a version
// for each group of frameworks, leaving every other framework as it is, in
// one edit. It is planned on top of pending as Override is, framework by
// framework: one that pending gives another version is a
// *PendingConflictError.
type FrameworkOverrider interface {
	OverrideFrameworks(ctx context.Context, pending []edit.Change, project Project, name string, versions []FrameworkVersion) ([]edit.Change, error)
}

// FixKind is one way to move a transitive package to another version.
type FixKind string

const (
	// FixLockMove moves the package in the lockfile alone, to a version
	// every package requiring it already allows (PackageManager.LockMove).
	FixLockMove FixKind = "lock-move"
	// FixBumpParent updates a package that requires it to a version whose
	// own requirement allows the fixed version: the project's declaration
	// through UpdateVersion, or a transitive parent through LockMove.
	FixBumpParent FixKind = "bump-parent"
	// FixOverride forces the version for the whole graph from the
	// project's own files (PackageManager.Override).
	FixOverride FixKind = "override"
)

// ErrUnsupportedFix is wrapped by a LockMove or Override refusal whose
// reason is that the ecosystem or the project's tool cannot do it at all,
// rather than that this package or version cannot be moved.
var ErrUnsupportedFix = errors.New("not supported")

// UnsupportedFix is a refusal wrapping ErrUnsupportedFix with its reason.
func UnsupportedFix(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnsupportedFix}, args...)...)
}

// SharedVersionError refuses a fix because the version it would set is
// declared once for several projects: File declares Package at From, and
// raising it to To for one project means updating that declaration for
// all of them, which is an update of the package where File declares it
// rather than a fix of one project. Reason is the refusal as the CLI says
// it, with the command that makes the update.
type SharedVersionError struct {
	Package, From, To, File string
	Reason                  string
}

func (e *SharedVersionError) Error() string { return e.Reason }

// TransitiveProject is project with its declarations replaced by the
// packages of g it does not declare: one RoleTransitive dependency for
// each node that is not Direct, at the node's version and from the node's
// Source, so that Assess judges them under the same rules as declared
// ones, the privacy rule included. nodes[i] is the node that dependency i
// came from. A node with no Name or Version, and a Local node (a project
// of the workspace), is left out. The adapter's
// Graph fills each node's Source the way its Load fills a declaration's;
// a node with no Source is judged as a declaration with none is (npm
// skips it).
func TransitiveProject(project Project, g Graph) (out Project, nodes []int) {
	out = project
	out.Dependencies = nil
	owner := project.Lockfile
	if owner == "" {
		owner = project.Manifest
	}
	for i, node := range g.Nodes {
		if node.Direct || node.Local || node.Name == "" || node.Version == "" {
			continue
		}
		out.Dependencies = append(out.Dependencies, Dependency{
			Name: node.Name, Kind: string(RoleTransitive), Role: RoleTransitive,
			Resolved: node.Version, Source: node.Source, VersionOwner: owner,
			Edit: EditSupport{Reason: "a transitive package moves through a fix: a lockfile move, its parent's update, or an override"},
		})
		nodes = append(nodes, i)
	}
	return out, nodes
}

// AddPlace is one place a new dependency can be declared.
type AddPlace struct {
	// File is the file the declaration goes in.
	File string
	// Kind is the section, in the ecosystem's words, that AddDependency
	// takes.
	Kind string
	// Description says more about the place when Kind alone does not ("the
	// socks extra"); usually empty.
	Description string
}

// AddLimiter is a PackageManager that says what keeps a new declaration
// below a version where the project's other declarations decide it.
type AddLimiter interface {
	PackageManager
	// AddLimits are the declarations, of project or of one whose restore
	// the new one reaches, that a restore with name at version could not
	// keep: one whose package allows older versions of name only
	// (Blocker.Limit), one that has no version the package works with
	// (Blocker.Minimum), and one the package needs above the version u keeps
	// it at (Blocker.Ceiling), with prereleases as u counts them. A
	// dependency no source has is one too (Blocker.Lack). It knows the
	// limits of packages Assess has read, and may ask the registries about
	// name's dependencies; those it could not read are returned. kind is
	// where the declaration goes, as for AddDependency. A version whose
	// requirement, as AddDependency writes it, lets the tool take another
	// that fits has none.
	AddLimits(ctx context.Context, project Project, name, version, kind string, prereleases bool) ([]Blocker, []ReadFailure)
}

// AddChecker is a PackageManager with its own rules for the version a person
// gives a new declaration: NuGet takes a range or a floating version there
// ("[1.0,2.0)", "1.*"), restores from sources guget cannot ask, and can
// declare a package in a file other projects read.
type AddChecker interface {
	PackageManager
	// ValidSpec reports whether AddDependency takes spec, a version included.
	ValidSpec(spec string) bool
	// SpecListed reports whether spec allows one of versions.
	SpecListed(versions []PublishedVersion, spec string) bool
	// UnreadSources are the sources project may get name from that Package
	// does not ask, such as a folder.
	UnreadSources(project Project, name string) []string
	// AddProblem says why another project that reads the file kind names
	// could not restore name at version from there, or "".
	AddProblem(ctx context.Context, project Project, name, version, kind string) string
	// AddUnmet is what the version spec resolves to needs that a restore
	// would refuse, as AddLimits finds it: a declared package newer
	// (Blocker.Minimum), or one no source has (Blocker.Lack). It asks the
	// registries, and returns the packages it could not read.
	AddUnmet(ctx context.Context, project Project, name, spec, kind string) ([]Blocker, []ReadFailure)
}

// AddAssessor is a PackageManager whose Package does not judge versions
// against the project's Platforms, because telling takes requests of its
// own: the go.mod of a Go module version, the Java metadata of a Maven
// artifact. Other adapters' Package sets Compat from the registry's one
// answer.
type AddAssessor interface {
	PackageManager
	// AssessAdd is info.Versions, as Package listed them for name, flagged
	// for a new declaration of name in kind (an AddPlace's Kind, or empty
	// for the default) as Assess flags them for one project has: Compat
	// against its Platforms, and Unlisted for those the package manager
	// would not pick. It asks the registries Package asked, for as few
	// versions as Assess does.
	AssessAdd(ctx context.Context, project Project, name, kind string, info PackageInfo) []PublishedVersion
}

// VersionMarker is a PackageManager whose Package leaves out what is known
// against each version, because telling takes requests of its own: the
// advisories that affect it, and for Go, Maven, and Gradle whether the project
// can use it. A version picker asks for them once it is open.
type VersionMarker interface {
	PackageManager
	// MarkVersions is info, which Package returned for project, with each
	// version's Advisories, Compat, and Reason filled as far as a bounded
	// number of requests tells. dep is the declaration the versions are for,
	// or for a new one its Name and the Source that listed it. It asks an
	// advisory service only about a package Assess would ask it about, and
	// AdvisoryErr says why it did not or could not.
	MarkVersions(ctx context.Context, project Project, dep Dependency, info PackageInfo) PackageInfo
}

// WithAdvisories is a copy of versions with the vulnerabilities among
// found[i] as the Advisories of versions[i]. Informational advisories do not
// make a version vulnerable and are left out.
func WithAdvisories(versions []PublishedVersion, found [][]Advisory) []PublishedVersion {
	out := slices.Clone(versions)
	for i := range out {
		out[i].Advisories = nil
		for _, a := range found[i] {
			if a.Vulnerability() {
				out[i].Advisories = append(out[i].Advisories, a)
			}
		}
	}
	return out
}

// VersionNames are the Version of each of versions, in order.
func VersionNames(versions []PublishedVersion) []string {
	out := make([]string, len(versions))
	for i, v := range versions {
		out[i] = v.Version
	}
	return out
}

// SectionCreator is a PackageManager whose users name sections of their
// own, such as Python's dependency groups and extras, and whose
// AddDependency creates the one it is given when the manifest has none.
type SectionCreator interface {
	PackageManager
	// NewSection is kind, which AddPlaces does not list, as AddDependency
	// takes it to create that section in project. It fails, saying why,
	// for a name that cannot be one or that reads as a misspelling of a
	// section with a fixed name.
	NewSection(project Project, kind string) (string, error)
}

// PlacesIn is kinds, in order, as places in file.
func PlacesIn(file string, kinds ...string) []AddPlace {
	if len(kinds) == 0 {
		return nil
	}
	places := make([]AddPlace, len(kinds))
	for i, kind := range kinds {
		places[i] = AddPlace{File: file, Kind: kind}
	}
	return places
}

// PlaceKinds are the Kinds of places, in order.
func PlaceKinds(places []AddPlace) []string {
	if len(places) == 0 {
		return nil
	}
	kinds := make([]string, len(places))
	for i, p := range places {
		kinds[i] = p.Kind
	}
	return kinds
}

// SourceChooser is a PackageManager whose new dependencies can come from
// more than one source, named in the manifest itself: LibMan's providers
// (cdnjs, jsdelivr, unpkg), Cargo's registries. It is these ecosystems'
// counterpart to NuGet's --source. An ecosystem whose source follows from the
// package name (npm scopes) or from the project's configuration alone does not
// implement it.
//
// A source is named the way the manifest names it ("unpkg", "my-registry",
// and "crates-io" for crates.io). The empty source is the default, so each
// method with "" behaves exactly as its PackageManager counterpart.
type SourceChooser interface {
	PackageManager
	// AddSources are the sources a new dependency of project can come from,
	// the default first.
	AddSources(project Project) []string
	// SearchSource is Search in one source.
	SearchSource(ctx context.Context, project Project, source, query string, limit int) ([]SearchResult, error)
	// PackageSource is Package from one source.
	PackageSource(ctx context.Context, project Project, source, name string) (PackageInfo, error)
	// AddDependencySource is AddDependency taking the package from source,
	// written the way the ecosystem's tool writes a dependency from that
	// source (a LibMan "provider" field when it differs from the default, a
	// Cargo `registry = "name"`).
	AddDependencySource(ctx context.Context, pending []edit.Change, project Project, name, version, kind, source string) ([]edit.Change, error)
}

// SourceGate is an adapter whose configuration decides which of its
// sources may supply a package to a project, as NuGet's package source
// mapping does. Search finds a package on one project's sources; adding
// it to another project is refused when that project may not take it from
// the source that found it. MaySupply reads configuration only and sends
// nothing to a registry, so a private package's name stays off sources the
// target project lists.
type SourceGate interface {
	// MaySupply reports whether project may take package name from
	// source, a registry URL as SearchResult.Source gives it.
	MaySupply(project Project, source, name string) bool
}

// NotesSource is an adapter whose registries publish release notes with
// each version, as NuGet's .nuspec <releaseNotes> does. guget reads every
// ecosystem's GitHub releases through PackageInfo.Repository; an adapter
// implements this only for notes the registry itself serves.
type NotesSource interface {
	// NotesLabel names where the notes come from, as the release-notes
	// overlay's tab shows it ("NuSpec").
	NotesLabel() string
	// VersionNotes fetches the notes of version of name from the registries
	// project uses, with the same privacy rule as Package: a private
	// package's name never reaches a public service. A version without notes
	// is not an error: Text is then empty.
	VersionNotes(ctx context.Context, project Project, name, version string) (ReleaseNotes, error)
}

// ReleaseNotes is what a registry publishes with one version.
type ReleaseNotes struct {
	// Text is the version's release notes as published, or empty.
	Text string
	// Repository is the source repository the version names, or empty. It
	// lets guget find GitHub releases for a package whose registry metadata
	// names none.
	Repository string
}

// NewestMatching is the newest of versions, which are newest first, that
// spec matches under v and that is neither Unlisted nor Incompatible: the
// version a resolver that always takes the newest allowed version picks
// for spec. It is empty when none matches or v cannot judge spec.
func NewestMatching(v Versioning, spec string, versions []PublishedVersion) string {
	for _, pv := range versions {
		if pv.Unlisted || pv.Compat == Incompatible {
			continue
		}
		if match, ok := v.Matches(spec, pv.Version); ok && match {
			return pv.Version
		}
	}
	return ""
}

// NoVersion is the AdvisoryErr of a dependency without a locked version
// whose declaration allows none guget knows, so there is none to check.
const NoVersion = NotChecked + "no version to check"

// PickMemo remembers, for each declaration an adapter's Assess saw, the
// version the project's package manager would move it to on its own
// one-package update (npm update, poetry update), so that UpdateVersion can
// tell whether that command reaches the version asked for without asking
// the registry again. A declaration Assess has not seen has no entry, and
// UpdateVersion then edits the manifest. Safe for concurrent use; the zero
// value is ready.
type PickMemo struct {
	mu sync.Mutex
	m  map[pickKey]string
}

type pickKey struct{ manifest, name, spec, source string }

func keyOf(project Project, dep Dependency) pickKey {
	return pickKey{project.Manifest, dep.Name, dep.EffectiveSpec, dep.Source}
}

// ToolPicker is an adapter whose package manager moves a package in the
// lockfile alone only to a version it picks itself: npm update, poetry
// update, and pdm update take no version. UpdateVersion makes that move
// only when the version asked for is the tool's pick, which it learns from
// the last Assess of the dependency (PickMemo), and edits the manifest
// otherwise. A front end that plans a version it did not take from an
// assessment (the CLI's update --version) asks NeedsPick first and
// assesses the dependency only when the answer is yes, so no registry is
// asked when its answer cannot change the plan.
type ToolPicker interface {
	// NeedsPick reports whether UpdateVersion could move
	// project.Dependencies[dep] to version in the lockfile alone, were
	// version the tool's own pick: the project's tool moves it that way,
	// and version is above the locked version and inside the declared spec.
	NeedsPick(project Project, dep int, version string) bool
}

// Set records version as the tool's pick for dep of project.
func (p *PickMemo) Set(project Project, dep Dependency, version string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = make(map[pickKey]string)
	}
	p.m[keyOf(project, dep)] = version
}

// Get is the pick Set last recorded for dep of project, or "".
func (p *PickMemo) Get(project Project, dep Dependency) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.m[keyOf(project, dep)]
}

// Newer reports whether a is a newer version than b under v. Versions v
// cannot compare are not newer.
func Newer(v Versioning, a, b string) bool {
	c, ok := v.Compare(a, b)
	return ok && c > 0
}

// LockfileMover is an adapter whose UpdateVersion moves some updates in the
// lockfile alone (npm update, cargo update --precise, uv lock
// --upgrade-package). MovesLockfileOnly reports whether
// UpdateVersion(project, dep, version) would, without reading a file or
// asking a registry, so a front end can say what an update will change
// before it plans one. An adapter that is not a LockfileMover always edits
// the manifest.
type LockfileMover interface {
	MovesLockfileOnly(project Project, dep int, version string) bool
}

// PickUpdater is an adapter whose UpdateVersion moves every version inside
// the declared spec in the lockfile alone (cargo update --precise, uv lock
// --upgrade-package). UpdatePicked plans a version the user named, which the
// declaration takes too: one above its floor raises the floor, and one it
// already says as written is UpdateVersion's. The update's Commands are the
// tool's move to exactly that version, for a lockfile guget leaves to it: a
// restore of the edited declaration would take a newer one.
type PickUpdater interface {
	UpdatePicked(ctx context.Context, pending []edit.Change, project Project, dep int, version string) (Update, error)
}

// KeptFloatPlanner is an adapter whose UpdateVersion itself plans a version
// the declaration already takes as written ("2.0.+" for 2.0.5): it keeps the
// declaration and names what moves in the lockfile, the packages that share
// the version included. For any other adapter the shared update plans that
// move, of the one package.
type KeptFloatPlanner interface {
	// PlansKeptFloat marks the adapter; it does nothing.
	PlansKeptFloat()
}

// Adopter brings a dependency guget reads but cannot change under the
// project's manifest, so it becomes an ordinary one: LibMan's copies of
// libraries in wwwroot/lib, and libman.json entries that name no version.
// Adopting asks the registries about the dependency's name, so it is done
// one row at a time when the user asks for it: u on the row, or the CLI's
// add naming it. Ctrl+U, U, and the CLI's update never adopt.
type Adopter interface {
	// AdoptOffer says what adopting project.Dependencies[dep] would do,
	// from the project's own files: nothing is sent anywhere. ok is false
	// when the dependency cannot be adopted.
	AdoptOffer(project Project, dep int) (offer AdoptOffer, ok bool)
	// Adopt plans adopting project.Dependencies[dep] at version, or at the
	// offer's version when version is empty. It refuses, saying why, when
	// the result would not keep the files the project has.
	Adopt(ctx context.Context, project Project, dep int, version string) (Adoption, error)
}

// AdoptOffer is what adopting a dependency would do.
type AdoptOffer struct {
	// Version is the version the project's files show, or "" when the user
	// must choose one.
	Version string
	// Detail explains the offer, for the detail panel.
	Detail string
}

// Adoption is a planned adoption.
type Adoption struct {
	// Name, Version, and Source are the package as the manifest will
	// declare it: Source is the registry or provider chosen.
	Name, Version, Source string
	Changes               []edit.Change
	// Question asks before the changes are written, naming what they
	// declare and where; Done says what they did once written.
	Question, Done string
	// Notes are differences the checks ignored, said with the result.
	Notes []string
}
