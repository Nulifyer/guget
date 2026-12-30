# What NuGet writes for a packages.config project

A research worker's result of 2026-12-30, condensed. Sources: NuGet.Client at `c818110d` (`src/NuGet.Core/NuGet.PackageManagement` = PM, `src/NuGet.Clients/NuGet.CommandLine` = CLI, `src/NuGet.Clients/NuGet.PackageManagement.VisualStudio` = VS), the NuGet docs repository at `bd75902f`, and the worker's runs of `nuget.exe` 5.11.6, 6.12.2 and 8.0.1 in `docker.io/library/mono:6.12` with fake packages ("observed"). Nothing here was rerun by the supervisor.

## Which commands edit
- `nuget.exe install` edits neither the project nor `packages.config`. `nuget.exe update` edits both and runs under Mono, though the docs say it does not.
- Uninstall is Visual Studio only: `PreviewUninstallPackageInternalAsync` in `PM/NuGetPackageManager.cs` throws without a `SolutionManager`.

## packages.config (`NuGet.Packaging/PackagesConfigWriter.cs`)
- A new entry has `id`, `version`, `targetFramework`, then `allowedVersions`, `developmentDependency="true"`, `requireReinstallation="true"` when set.
- An update keeps the other attributes, drops `requireReinstallation`, and rewrites `targetFramework` to the project's (observed: `net45` became `net48`).
- Entries are sorted by id. Observed: comments lost, a UTF-8 BOM added, the final newline dropped.
- Removing the last package deletes the file.

## Project file
| Item | `nuget.exe` (`CLI/Common/MSBuildProjectSystem.cs`) | Visual Studio (`VS/ProjectSystems/VsMSBuildProjectSystem.cs`) |
| --- | --- | --- |
| `Reference` | full identity in `Include`, `HintPath` relative to the project, `Private=True` | added through the project system; CopyLocal and SpecificVersion true |
| `frameworkAssemblies` | nothing | adds a reference, never removes it |
| Content | copies files, adds no items | copies files and adds items |
| Binding redirects | nothing | written after the actions |
| `init.ps1`, `install.ps1`, `uninstall.ps1` | not run | run |

- Imports are the same in both: only `build\{id}.props` and `build\{id}.targets` count (`PackageReaderBase.IsAllowedBuildFile`); `.props` first in the project, `.targets` last, each with `Condition="Exists('…')"` and an `<Error>` in the target `EnsureNuGetPackageBuildImports` (`BeforeTargets="PrepareForBuild"`); an empty target is removed.
- Analyzers: no code in PM, VS or CLI. A package ships the `install.ps1` of the docs' analyzer conventions.
- `Include` is `AssemblyName.GetAssemblyName(path).FullName`, or the file name when that fails. Under Mono it had no `processorArchitecture`; what Windows writes was not established.
- MSBuild with a valid `HintPath` (observed, and `ReferenceTable.cs`, `Resolver.cs` in dotnet/msbuild): the correct identity resolves; an old version with `SpecificVersion` absent or `True` fails with MSB3245; a simple name, or `SpecificVersion=False`, resolves. So an edit must read the identity from the DLL, or write simple names, which the tool does not.

## Choosing files
- `FrameworkReducer.GetNearest` picks one group each for lib, references, framework assemblies, content, build and tools; no compatible group is an error.
- References are the group's `.dll`, `.exe` and `.winmd` without `.resources.dll`, filtered by the nearest nuspec `<references>` group. `ref\` is not used.

## Dependencies
- Default `DependencyVersion`: `Highest` for `nuget.exe update` and `Update-Package` without an id (the docs say `Lowest`; source and observation say `Highest`); `Lowest` for `nuget.exe install`, the Visual Studio window and `Update-Package -Id`.
- A single-package move prefers installed versions, moves a listed package when a range requires it, and adds new dependencies.
- `allowedVersions` prunes candidates and fails a disallowed target. `-Safe` keeps major and minor.
- Uninstall fails while others depend on the package unless forced; dependencies stay unless asked.

## Content (`PM/Utility/MSBuildNuGetProjectSystemUtility.cs`)
- An existing project file is a conflict: overwrite or ignore.
- Uninstall deletes a file only when it equals the package's copy; otherwise it warns and keeps it.
- `.pp` replaces `$token$` with project properties; `.transform` merges XML and is reversed on uninstall; `.install.xdt` and `.uninstall.xdt` run XDT when the target exists.
- An update is an uninstall of the old version, then an install.

## Binding redirects (`VS/Utility/RuntimeHelpers.cs`, `VS/Runtime/BindingRedirectResolver.cs`)
- Visual Studio only. Written to `web.config` for web projects, else `app.config`, for the project and its dependents.
- Rule: a strong-named assembly in the reference closure that another references at a different version gets `oldVersion="0.0.0.0-{new}" newVersion="{new}"`, unless the framework has a higher version.

## packages folder, restore, audit
- The folder is `{id}.{version}` with the nuspec's own version text (observed `Lib.B.1.0.0.0`). `nuget.exe update` leaves old folders.
- `nuget restore` works; `msbuild -t:restore -p:RestorePackagesConfig=true` needs MSBuild 16.5 or later; `dotnet restore` does not support these projects.
- NuGetAudit covers packages.config since NuGet 6.10 (Visual Studio 17.10).
- An opted-in `packages.lock.json` is updated too (`PM/Utility/PackagesConfigLockFileUtility.cs`).

## What guget has and lacks
- Has: `nuget/framework/nearest.go` `Nearest` (`ErrNearestUnsure` for portable and some profile choices); `nuget/msbuild/evaluate.go` reads `TargetFrameworkVersion`; `nuget/feed/flat.go` `PackageContext` downloads a `.nupkg` but returns only its hash and file names, `NuspecContext` fetches the `.nuspec`; `nuget/projectedit/` edits by byte range for package elements only; `edit/plan.go` applies edits, creations and deletions over several files with rollback.
- Lacks: package file contents and the nuspec's `references`, `frameworkAssemblies` and `developmentDependency`; a .NET metadata reader; edits of `Reference`, `Import`, `Target` and `Content`; a `packages.config` writer; a flat resolver; `.transform` merge, XDT, redirects; a restore that is not `dotnet restore`.

## Proof
- Oracle: `mono:6.12` with a pinned `nuget.exe`, no network: `nuget restore S.sln`, then `nuget update P.csproj -Id X -Version V -DependencyVersion Lowest -FileConflictAction Ignore -NonInteractive`. A fake v3 feed on 127.0.0.1 gave the same files as a folder feed.
- Normalise before comparing: path separators, the BOM, the final newline, `processorArchitecture`, lost comments.
- Mono differs for content in subfolders; content needs Windows.
- No command-line oracle: uninstall, redirects, framework references, content items, scripts, analyzers.

## Not established
- The XML Visual Studio writes for `SpecificVersion`, `Private` and `<Analyzer>`; whether Windows MSBuild matches the Mono observations; whether Visual Studio removes stale redirects; `-Safe` in practice.
