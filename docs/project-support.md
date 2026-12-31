# Work with project files and shared versions

Guget discovers `.csproj`, `.fsproj`, and `.vbproj` files beneath the selected
workspace. Common build-output and tool directories such as `bin`, `obj`,
`build`, and `packages` are excluded, except for a project there that a `.sln`
or `.slnx` file in the workspace lists, such as `build/_build.csproj`. Choose a
workspace that contains every project you intend to manage.

Inside a Git repository, Guget also skips paths that Git ignores: rules from
`.gitignore` files, `.git/info/exclude`, and your global excludes file. Files
Git tracks are still found, even under an ignored directory. To search ignored
directories too, pass `--include-ignored` to the TUI or to a command that
reads the workspace: `list`, `show`, `why`, `detect`, `sources`, `search`,
`add`, `update`, `remove`, or `restore`. The built-in exclusions such as `bin` and `obj` still
apply.

```bash
guget --project ./src --include-ignored
```

```bash
guget list --project ./src --format json
```

Inspection and editing have different limits. A displayed package can be
read-only, and its requested expression may differ from the version restored.

## How Guget reads package declarations

Guget reads project files the way MSBuild evaluates them, without starting
MSBuild:

- `Directory.Build.props`, then `Directory.Packages.props`, then the project,
  then `Directory.Build.targets`. Only the nearest file of each name is
  imported automatically; a nested file must import its parent itself.
- The import switches and path overrides `ImportDirectoryBuildProps`,
  `DirectoryBuildPropsPath`, `CustomBeforeDirectoryBuildProps`,
  `CustomAfterDirectoryBuildProps`, `ImportDirectoryPackagesProps`,
  `DirectoryPackagesPropsPath`, `ImportDirectoryBuildTargets`, and
  `DirectoryBuildTargetsPath`, and the file name and base directory
  properties the common props and targets read to find each file, such as
  `_DirectoryBuildTargetsFile`, when they are set in `Directory.Build.props`
  or the environment.
- Properties in order, so a later value replaces an earlier one, and
  `$([MSBuild]::GetPathOfFileAbove(...))` imports with or without quotes. The
  one-argument form starts in the directory of the file that contains it.
- `PackageReference Update` changes an earlier reference only; on its own it
  declares nothing. `Remove` removes earlier items.
- When an ID is declared twice, restore uses the first declaration (NU1504,
  NU1506), and so does Guget.
- `NuGetAudit`, `NuGetAuditLevel`, and `NuGetAuditSuppress` items decide which
  vulnerabilities a project reports, as in restore. A setting or suppression
  under a condition Guget cannot decide is ignored, so Guget never hides a
  vulnerability that restore reports. Such a suppression never blocks an edit.

## How Guget edits versions

Guget never runs `dotnet` or MSBuild to read or edit packages. Only restore
runs `dotnet`. Guget does not check that the project still builds after an
edit: restore and build do that.

An update edits the version where it is written:

- When a condition Guget cannot decide, such as `'$(Configuration)' ==
  'Release'`, chooses between declarations, Guget updates every declaration
  restore may read. The same holds for a conditional import, a `Choose`, a
  duplicate declaration, and an `Update` item.
- A declaration whose condition names a target framework, such as
  `'$(TargetFramework)' == 'net8.0'`, gets the newest version that framework
  can use. In a project's list in the TUI it is a separate row; on All
  Projects, and with `U`, one press writes every definition the row
  covers, each with its own version.
- A version taken from a property, such as `Version="$(XunitVersion)"`, is
  edited where the property is defined, in the project or a `.props` or
  `.targets` file. Guget names the other packages that read the same
  property, since their version changes too. This includes a property with one
  definition, under a condition Guget cannot decide: the package is listed with
  that version.
- `Directory.Build.targets` and other imported `.targets` files are edited
  like `.props` files.

Guget refuses an update, with the reason, when a property has several
definitions and it cannot tell which one applies. The reason names the property
and the file.
It also refuses when the version is not written anywhere it can edit: a
property function such as
`$([System.String]::Copy('1.0.0'))`, a version built from parts such as
`$(Major).0.0`, a property no file defines, or a property such as
`$(TargetFramework)` that also decides how the project builds.

`list` and `show` read the same evaluation, and the resolved versions from
`obj/project.assets.json` (or wherever the project's
`BaseIntermediateOutputPath` puts it). A project that was never restored shows
no resolved versions, and the command says how to restore it. So does a project
whose last restore is out of date: it references a package or version the
restore did not record, or it targets other frameworks than the restore did. A package that
an MSBuild SDK package adds, such as `MSTest.Sdk` or a company build SDK named
in `global.json`'s `msbuild-sdks`, is read from that SDK's `Sdk.props` and
`Sdk.targets` in the NuGet package folder and listed read-only, naming the
SDK. Guget reads those files and never runs them. When the SDK package is not
in the package folder yet, the project gets a warning that says to restore it.

A project whose target framework Guget does not know gets no compatibility
check. This happens when `TargetFramework` uses a property no file sets, such
as `$(MyFrameworks)`, when the file that sets it is a missing optional import,
or when the project sets no `TargetFramework` at all. `list` warns with the
cause, such as `A.csproj: framework unknown: $(MyFrameworks) is not set`, and
exits with code 7. In JSON its `updateTargetLimit` is `unchecked`. In the TUI,
`u` answers `framework unknown`. Bulk updates leave it alone. An old-style project's
`TargetFrameworkVersion`, such as `v4.6.1`, is read as `net461`.

## Change a project-owned version

A straightforward project reference looks like this:

```xml
<ItemGroup>
  <PackageReference Include="Newtonsoft.Json" Version="13.0.3" />
</ItemGroup>
```

Preview an update for that project:

```bash
guget update Newtonsoft.Json --version 13.0.4 --project ./src --file App/App.csproj --dry-run --format json
```

Inspect the changed path, then apply with the same explicit workspace, package,
version, and project scope. See the [CLI guide](cli.md#preview-and-apply-an-update).

Attribute and child-element version forms are recognized. Literal
`VersionOverride` values can also represent a project-specific version. For
conditional and property-based declarations, the preview lists every file and
property the update changes; see
[how Guget edits versions](#how-guget-edits-versions).

## Central Package Management

CPM normally defines versions in `Directory.Packages.props`:

```xml
<Project>
  <PropertyGroup>
    <ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>
  </PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Newtonsoft.Json" Version="13.0.4" />
  </ItemGroup>
</Project>
```

A consuming project declares the reference without a version:

```xml
<ItemGroup>
  <PackageReference Include="Newtonsoft.Json" />
</ItemGroup>
```

CPM is on when `ManagePackageVersionsCentrally` is `true` after the project
file is evaluated and a central file was imported. A value set in
`Directory.Packages.props` replaces one from `Directory.Build.props`, and the
project replaces both. A value set only in `Directory.Build.targets` comes too
late and does not turn CPM on. Use `show` to inspect the reference and version
locations:

```bash
guget show Newtonsoft.Json --project ./src --format json
```

`referenceOwner` identifies where the reference comes from. `versionOwner`
identifies where the version comes from. In CPM, those can be different files.

A version change in `Directory.Packages.props` affects other projects consuming
that central version, including projects outside your opened workspace. Review
the preview's paths and restore all affected projects. A single `--file` value
selects a project reference; it does not make its central version project-local.

### Nested central files

A nested `Directory.Packages.props` usually imports its parent:

```xml
<Project>
  <Import Project="$([MSBuild]::GetPathOfFileAbove(Directory.Packages.props, $(MSBuildThisFileDirectory)..))" />
  <ItemGroup>
    <PackageVersion Update="Newtonsoft.Json" Version="13.0.4" />
  </ItemGroup>
</Project>
```

Guget edits a version in the file that sets it: here the nested file, while
other packages keep their versions in the parent.

### Add a package under CPM

`guget add` writes a versionless `PackageReference` to the project. A new
`PackageVersion` goes to the central file the project imports
(`DirectoryPackagesPropsPath`).

When the package already has a central version, Guget never writes a second
`PackageVersion`; restore would ignore it. If you request that same version,
Guget adds only the reference. If you request a different version, Guget
refuses with exit 4. The message shows the command that changes the shared
version for every consumer. With several `--file` targets, it adds the package to
the others and exits 7. Its `--project` is the directory of the central
file, so the command works from any directory:

```bash
guget update Newtonsoft.Json --version 13.0.4 --all --project /path/to/src
```

After that update, repeat the add. The central version now matches, so Guget
adds only the reference. If no project references the package yet, `update`
has nothing to change and exits 4. Edit the `PackageVersion` in the central
file instead, as the message says, then repeat the add.

`dotnet add package` behaves differently. When the central version comes from
an imported file, it refuses the add. Otherwise it changes the shared version
for every consumer without asking.

A floating central version such as `13.*` needs
`CentralPackageFloatingVersionsEnabled=true`; otherwise restore fails with
NU1011, and Guget refuses the edit.

### Version on a centrally managed reference

Under CPM, a `PackageReference` with `Version` fails restore with NU1008.
Guget marks it and refuses to update it. Replace `Version` with
`VersionOverride` for a project-specific version, or remove it to use the
central `PackageVersion`.

Guget also refuses updates that keep other restore errors: a reference
without a central version (NU1010), and a `VersionOverride` while
`CentralPackageVersionOverrideEnabled` is `false` (NU1013).

### Global package references

A `GlobalPackageReference` in `Directory.Packages.props` adds the package to
every project that imports that file, with `PrivateAssets="All"`. Restore
reads it only under CPM, and only when it is declared before NuGet's targets:
one in `Directory.Build.targets` has no effect.

Guget lists global packages with `global: true` and `privateAssets: "All"`.
Updating one edits its `Version` in that file. Removing one is a shared-file
edit: `guget remove --all`, or `d` on All Projects in the TUI, removes it there.
For one project, both refuse. Guget never adds a `PackageReference` or
`PackageVersion` for an ID that is already global.

### Removal compared with dotnet

`guget remove` deletes the `PackageReference` where it is declared and leaves
the central `PackageVersion` in place, as `dotnet remove package` does. For
one project, both refuse a reference that the project inherits from an
imported file. `guget remove --all`, and `d` on All Projects in the TUI,
remove it from that file for every project that imports it. Guget also refuses
a conditional reference, or an ID with more than one `PackageReference` in the
same file, which `dotnet remove package` deletes together.

## Imported props and inherited references

Packages may be declared in `Directory.Build.props` or imported `.props` files.
These shared files are distinct from the CPM version file.

Use `show` and an update dry run to inspect the shared file that would change.
`guget remove --file` refuses an inherited reference with exit 4, and so does
`d` in the TUI for a single project. `guget remove --all`, `d` on All Projects,
and `d` with the shared file selected remove it from the shared file, which
changes every project that imports it.

Declarations in `Directory.Build.targets` are listed, including
`PackageReference Update` items that change a project's version. Guget edits
their versions where they are written, as it does in `.props` files.

After editing shared files outside the opened directory, press `Ctrl+R` to
reload the TUI. Prefer a workspace containing the full shared scope when making
bulk changes.

## Version expressions and pinned references

A requested expression can be a single version, a range such as `[1.0,2.0)`, or a
floating expression such as `1.*`. Keep it distinct from the restored version
shown in CLI results. Updating to an explicit version replaces the supported
reference's existing expression; inspect that change before applying it.

Guget compares versions the way NuGet does, so `1.0` and `1.0.0` are the same
version. For a floating or open-ended expression such as `1.*` or `(1.0,)`, the
TUI compares the version restore would pick from the package source.

Guget treats `[1.0.0]` as an exact pin. The TUI requires confirmation to update
a pin, from a selected project and from All Projects, and the question names
every project whose pin would move. `Ctrl+U`, which updates every
package shown, skips pinned references. In the CLI, `update --all` skips
pins, and `update --file` refuses them with exit 4. Pass `--include-pinned` to
update them. The edit keeps the brackets. See [exact pins](cli.md#exact-pins).

A float such as `1.2.*` or `1.2.*-*` and a range with an upper bound such as
`[1.0,2.0)` are pinned by their range. `u` and `update` stay inside them: a float has
nothing to write, since restore takes its newest version, and a range raises
its lower bound, so `[1.0.0,2.0.0)` becomes `[1.5.0,2.0.0)`. Going past one
asks first in the TUI and needs `--include-pinned` in the CLI. A float keeps
its form, so `1.2.*` becomes `2.1.*` and `1.2.*-*` becomes `2.1.*-*`. An older
version the float matches takes an edit by hand, because restore would take the
newest: `update A --version 1.2.0` exits 4 for `1.*`. A bounded range cannot move past its
upper bound; edit it by hand. See [pinned ranges](cli.md#pinned-ranges).

For projects targeting different frameworks, inspect each framework's result
and restore each affected project after changing versions.

## Restore after an edit

`guget update --restore`, `add --restore`, and `remove --restore` restore more
than the projects you name. They also restore every project in the workspace
that reads a changed file, such as a shared `Directory.Packages.props`, and
every project that references one of those through `ProjectReference`,
directly or through other projects.
Guget prints each added project and the reason. In the TUI, `r` and `R`
include those projects until a restore succeeds.

In the TUI and with `guget add`, `update`, and `remove`, an edit writes the
`packages.lock.json` of each project that reads the edited file too, as
restore would write it, and runs no `dotnet`. That includes a lockfile that
fell behind a project file edited by hand. Guget never creates a
`packages.lock.json`. It leaves the lockfile to restore, and says why, for
runtime identifiers, package pruning whose data Guget cannot read (a
framework before .NET 10 without a `project.assets.json` from the same SDK,
`PrunePackageReference` items), and other cases it cannot match.

Restore with a `packages.lock.json` in locked mode (`RestoreLockedMode`)
fails with NU1004 when a lockfile Guget left behind no longer matches. For
such a project, Guget runs `dotnet restore --force-evaluate`, which
regenerates the lockfile. It also
does so when locked mode depends on a condition it cannot evaluate, such as
`$(ContinuousIntegrationBuild)`. Commit the regenerated lockfiles with the
edit. A restore without edits never adds `--force-evaluate`.

In the other ecosystems, `--restore` runs the same restore as `guget restore`:
the package manager's own install, such as `npm install` or `uv sync`, which
also runs the packages' install scripts. It brings the lockfile up to date
and makes any lockfile moves that wait. In the TUI, `u`, `U`, `v`, and
`Ctrl+U` edit manifests and lockfiles and run no package manager. A
lockfile Guget cannot write stays behind until `r` or `R` restores, and an
update inside the declared range then waits for that restore too (see
[lockfiles follow a restore](tui.md#lockfiles-follow-a-restore)). .NET
projects work the same way: the edit, then `r` restores.

## Editing limits

| Package or project form | What to expect |
| --- | --- |
| SDK-style C#, F#, or VB project | Inspect references and edit supported literal versions. |
| CPM reference or `VersionOverride` | Inspect reference/version locations and review shared effects. |
| Imported props or targets, conditions, properties, or duplicate declarations | Every declaration restore may read is updated; a shared property names the packages that share it. Review the preview. |
| Version computed by a property function, or from a property no file defines | Listed; updates are refused with the reason. |
| Package an MSBuild SDK package adds | Read from the SDK package's files; read-only. |
| Transitive package | Inspect the graph with `--include-transitive`, `why`, or `T`; `update PACKAGE` plans its fix as a direct reference or a pinned central version. |
| SDK-controlled implicit package | Treat it as SDK-controlled; avoid applying direct package edits to it. |
| `GlobalPackageReference` | Version edits go to its file; removal is a shared-file edit. |
| `PackageDownload` | Listed as read-only (`download: true`); it is restore-only and not a dependency. |
| `Directory.Build.targets` declarations | Listed and edited where written. |
| `packages.lock.json` | Written by Guget with the edit, as restore would; when Guget leaves it to restore, restore regenerates it, with `--force-evaluate` in locked mode. |
| `packages.config`, `packages.<ProjectName>.config` beside a project | Listed with versions, vulnerabilities, and deprecation. `add`, `update`, and `remove` write them; see [packages.config projects](#packagesconfig-projects). |
| .NET tools | Manage through .NET tool commands; Guget's package commands target project references. |

### packages.config projects

Guget lists each package in the `packages.config` beside a project at the
version written there. It judges newer versions against the project's
framework, such as `v4.8` in `TargetFrameworkVersion`. An `allowedVersions`
range counts as a [pinned range](cli.md#pinned-ranges) that only an edit by
hand goes past, and a `developmentDependency` package has the role `dev`. As in NuGet,
`packages.config` comes before `packages.<ProjectName>.config` when both are
there.

- `update`, `u`, and `Ctrl+U` write the version in `packages.config` and, in the
  project file, the `Reference` and `HintPath` of each assembly, as Visual
  Studio does. Guget reads the packages from the project's own
  sources. It keeps comments, the order of the entries, and metadata such as
  `Aliases` on a `Reference`, which Visual Studio and `nuget.exe` lose.
- Files in the package's `build` folder get their `Import`, and the target
  `EnsureNuGetPackageBuildImports` its `Error` line, with the text and the empty
  `NuGetPackageImportStamp` property that Visual Studio writes. Those of the old
  version go.
- [Content files](#content-files-of-a-packagesconfig-package) are written to the
  project.
- Only Visual Studio runs `install.ps1` and `uninstall.ps1` and adds analyzers.
  The update goes on without them, with a warning such as `Scr.Lib 2.0.0:
  install.ps1 not run, analyzers not added`. It names a script only when Visual
  Studio would run it: EntityFramework 6.5.1 has files in `tools/net45`, so on
  .NET Framework 4.5 and later Visual Studio does not run the `install.ps1` in
  `tools`.
- A package the new version needs and the file does not list is added at its
  newest version that fits. One the file lists and that must move too is
  [asked about](cli.md#packages-that-must-move-too), as in every
  ecosystem.
- Guget puts nothing in the `packages` folder. The new `HintPath` points to a
  folder that `nuget.exe restore` or Visual Studio fills. While that folder lacks
  a package the file lists, `add`, `update`, and `remove` warn `App.csproj:
  restore with nuget.exe or Visual Studio`, and the TUI's status row shows it.
- `Web.config` or `App.config` gets the binding redirects the project needs, as
  in Visual Studio. An assembly needs one when another assembly of the project,
  or of a project it references, was built with a different version of it, and
  .NET Framework has no version as new. Guget moves that redirect
  (`oldVersion="0.0.0.0-13.0.0.0" newVersion="13.0.0.0"`), removes duplicates, or
  adds it, and creates `app.config` or `web.config` when there is none. A redirect
  nothing needs stays as it is. Set `skip` to `true` under `bindingRedirects` in
  `NuGet.Config` to leave them all alone. `nuget.exe update` changes no redirects.
- To find them, Guget reads the assemblies from the `packages` folder, or from the
  package when it is not restored. What it cannot read gets a warning, such as
  `binding redirects not checked in App.csproj: Other.dll`. This can be a file
  outside the packages, a referenced project with `PackageReference` items, or a
  target older than .NET Framework 4. A redirect the config file has for an
  assembly that moved then follows it. A `packages.config` project that references
  the edited one gets the warning too, because Guget does not edit its config file.
- `update` refuses a package it cannot write whole, such as one with a content
  file it cannot place. Without `PACKAGE`, it leaves that package with the
  reason (`A.Lib stays at 1.0.0: ...`), moves the others, and exits 7. When
  other projects have the package too, it moves in those and a warning names
  the project it stays in.
- A library with `PackageReference` items that the project references goes no
  further than the project's own list, because the project runs with the
  library's packages. A package both have gets one version, and a package that
  the library's update needs newer in `packages.config` moves with it, as for
  [linked projects](cli.md#let-guget-choose-the-version). If Guget cannot write
  it there, or `allowedVersions` holds it, the library stays too. NuGet and
  Visual Studio do not check this. Two `packages.config` projects do not hold
  each other.
- `update` also refuses a project whose `packages.config` another project
  uses, or that has a `packages.lock.json`, and a `Reference` that has a
  condition, is there twice, or has no `HintPath` into the packages folder.
- `add` and `/` write the same for a new package, with the packages it needs.
  They move no package the file lists: `add` stops at the newest version that
  works with those, and refuses a `--version` that does not. Each package it
  needs goes to the newest version that fits all the others.
- `add` and `update` also add a `Reference` for each .NET Framework assembly the
  package names, if the project has none. They refuse a package that has nothing
  for the project's framework, as NuGet does (`A 2.0.0: the package has nothing
  for net48`).
- The first package of a .NET Framework project that is not SDK-style goes in a
  new `packages.config`, as in Visual Studio. To get a `PackageReference`, pass
  `--kind PackageReference`, or set `format` to `1` under `packageManagement` in
  `NuGet.Config`. The packages folder is the one a `HintPath` in the project
  shows, else `repositoryPath` in `NuGet.Config`, else `packages` beside the
  solution that lists the project. Without any of them, Guget refuses.
- `remove` and `d` take out all that the package brought, except content files
  you changed. They refuse a package that another one in the file needs (`B.Lib
  1.0.0 needs A.Lib >=1.0.0`). Packages that only the removed one needed stay,
  as in Visual Studio. The last package takes `packages.config` with it.
- `why`, `graph`, and `T` show which listed package requires which, from the
  package source. A required package that the file does not list is left out.
  `list` does not warn of one, nor of a listed version outside the range
  another package asks for.
- `guget restore` leaves the project out and says so, because `dotnet restore`
  does not restore `packages.config`. Use `nuget.exe restore` or Visual Studio.
- NuGet ignores the file when the project is SDK-style, has a
  `PackageReference`, or sets `RestoreProjectStyle` to `PackageReference`.
  Guget ignores it too. It lists the project's `PackageReference` items and
  warns that it did not read the file.
- Guget warns about a `packages.config` that no project uses, and does not read
  it. If a file has an entry Guget cannot read, `list` shows the others, warns,
  and exits 7.

#### Content files of a packages.config package

An update deletes the old version's files, writes the new version's for the
project's framework, and edits their items in the project file. These rules are
those of Visual Studio. `nuget.exe update` changes no items, and by default
deletes a file that both versions have.

- A file you changed stays as it is, with a warning such as `jQuery 3.7.1:
  Scripts/jquery.js changed, kept`. Line endings do not count as a change.
- A new file takes the item type of the file it replaces, also when only the
  version in the name differs (`jquery-3.3.1.js`, `jquery-3.7.1.js`). Any other
  new file gets the type Visual Studio gives its extension: `Compile` for source
  files of the project's language, `TypeScriptCompile` for `.ts` and `.tsx`,
  `EmbeddedResource` for `.resx`, and `None` for `.xsd`. Scripts, styles, pages,
  images, and text files such as `.js`, `.css`, `.html`, `.png`, and `.txt` are
  `Content`. All others are `Content` in a web application and `None` in other
  projects.
- In a `.pp` file, tokens such as `$rootnamespace$` and `$ProjectName$` take the
  project's value.
- `web.config.transform` and `app.config.transform` are merged into the config
  file, and what the old version merged is taken out. `.install.xdt` and
  `.uninstall.xdt` transforms run too. As with `nuget.exe`, an XDT transform
  formats the whole config file again.
- Of XDT, Guget knows `Insert`, `InsertIfMissing`, `Remove`, and the locators
  `Match` and two forms of `Condition`. It refuses a package with any other, and names the
  file.
- A web application gets no `app.config`, and another project no `web.config`.

If ownership cannot be established or a write is refused, inspect the message and
current project files. Do not assume a displayed editable flag proves that a
conditional or inherited reference can be changed as intended.
