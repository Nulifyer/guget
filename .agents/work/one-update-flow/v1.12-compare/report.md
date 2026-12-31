# NuGet behaviour of v1.12.0 and main, side by side

I ran the last stable release and main on the same scratch .NET workspaces and compared exit codes, files, output and `dotnet restore`. This report records what I saw. It doesn't say which behaviour is right.

## Reruns on main, last at e126bbf9

The fixes this report led to are merged, and the supervisor ran everything again the same day, then at f3613b2e and 78559792 after the fixes of the two per-ecosystem passes, with the same counts each time: 423 scenarios, none failed to run. 156 are the same (97 of them but for the restore note) and 267 differ; every difference has a row in `docs/upgrading.md` (`NAMED` in `scenarios.py` has the rows added since). `dotnet restore` refused main's edit in 11 scenarios, against 46 for v1.12.0: 8 asked for a version by hand or for the `stable` target (NU1202, NU1102), 2 left a linked project behind with `--file` and warned (NU1605), and 1 left a lockfile to restore and warned (NU1004). The four with a dependency no source has now stay at a version that restores.

After the owner's decisions of 2026-12-29 the supervisor ran it again at 16b1939a, b085c061 and e126bbf9, with the same counts each time: 423 scenarios, none failed to run, 155 the same (96 of them but for the restore note) and 268 different, each with a row in `docs/upgrading.md`. `dotnet restore` refused main's edit in 6 scenarios, against 46 for v1.12.0. All 6 asked for the `stable` target or for a version by hand (`A-ls-stable`, `A-ls-version`, `D-net6-stable-ef`, `D-net8-stable-ef`, `D-net8net6-stable-ef`, `D-ns20-stable-ef`).

The rest of this report is the first run, at 7bea4b82.

| | |
| --- | --- |
| Compared | `v1.12.0` (903d63b6) and main at 7bea4b82, both built with `CGO_ENABLED=0` |
| Where | `mcr.microsoft.com/dotnet/sdk:10.0` (SDK 10.0.405), 2026-12-29 |
| Packages | nuget.org, and a local feed for the `Cmp.*` packages |
| Repeat it | `run.sh OLD NEW OUT` (4 min 48 s for everything on 16 threads). A scenario prefix such as `A-up-` or `D` runs a part |

| Result | Count |
| --- | --- |
| Scenarios | 423, none failed to run |
| Same | 164, of which 101 differ only by the note that a project needs a restore |
| Different | 259 |
| Different, and not named in `docs/upgrading.md` | 35 scenarios, grouped into the 14 points below with 3 more where the guide names part of the change |
| Rows of `docs/upgrading.md` not true as written | 5 |
| Edits by main that `dotnet restore` refused | 19 of 321, in 15 scenarios |
| Scenarios where restore refused the v1.12.0 edit | 46 |

The 15 scenarios with a refused restore: 8 asked for a version by hand or for the `stable` target (NU1202, and NU1102 for a version that does not exist), 2 left a linked project behind with `--file` and warned (NU1605), 1 left a lockfile to restore and warned (NU1004), and 4 are the first row under "not true as written" (NU1101, NU1102).

A first run restored every workspace afresh for every command. The final one restores each once per binary and resets it from a copy. The two agreed on every exit code, output and file change, apart from the TUI key scenarios, which I had changed in between.

"Same" ignores new JSON keys, which `docs/upgrading.md` announces. It also ignores the note that an edited project needs a restore, which has its own rows there.

The offline workspaces use a small feed on the container's own loopback address, in a container without a network. The brief asked for a folder feed, but neither version reads package versions from a folder. The two folder scenarios do use a folder.

In the tables, "restore" is `dotnet restore` after main's edit, with `--locked-mode` where the project has a lockfile. EF is Microsoft.EntityFrameworkCore, Logging is Microsoft.Extensions.Logging, Http is Microsoft.Extensions.Http, SqlClient is Microsoft.Data.SqlClient. `App` and `Lib` stand for `App/App.csproj` and `Lib/Lib.csproj`. Most commands ran with `--format json`.

## Differences `docs/upgrading.md` does not name

1. **`update --version` past a bounded range is refused.** With `Polly [7.0.0,8.0.0)`, `guget update Polly --version 8.5.0 --all` wrote `8.5.0` and exited 0 in v1.12.0. Main exits 4 and writes nothing: `edit refused: Polly is pinned at "[7.0.0,8.0.0)", a range Guget cannot rewrite; edit W/App/App.csproj by hand to go past it`. (`B-range-version`)
2. **A bounded range with nothing newer inside is refused.** With `Polly [7.2.4,8.0.0)`, `guget update Polly --latest --all` wrote `8.9.1` and exited 0. Main exits 4 with the same message. The guide says only that such a range moves inside its bound. (`B-range-top`)
3. **A float or range keeps its form.** With `Serilog 3.*`, `guget update Serilog --version 4.0.0 --all --include-pinned` wrote `4.0.0`. Main writes `4.*`. In the same way `Dapper 2.0.*` became `2.1.100` and now becomes `2.1.*`, and `--version 7.2.3` on `Polly [7.0.0,8.0.0)` wrote `7.2.3` and now writes `[7.2.3,8.0.0)`. (`E-float-version`, `A-hold-float`, `B-range-version-inside`)
4. **`update` exits 7 when one of two sources fails.** `guget update Cmp.A --latest --all` with sources `main` and `down` wrote `2.0.0` with both. v1.12.0 exited 0 with the warning `source down unavailable: ...`. Main exits 7 with `metadata for Cmp.A may be incomplete: ...`. The help of v1.12.0 already promised 7 here. (`E-partial-source`)
5. **`remove` works when a property sets the version.** With `Version="$(SerilogVersion)"`, `guget remove Serilog --all` exited 4 as read-only. Main removes the reference, leaves the property in `Directory.Build.props`, and exits 0. The guide names this for `update` only. (`C-property-remove`)
6. **`--all --dry-run` with an exact pin plans the pin.** With `Serilog [3.1.1]`, `guget update Serilog --latest --all --dry-run` printed `skip (pinned)  Serilog  [3.1.1]`. Main prints `update version  Serilog  4.4.2` and adds `alsoUpdates` and `notes`. Both exit 0, so a script that reads only the rows sees an edit that the real run refuses. The guide has this row for `--dry-run --file`, where v1.12.0 exited 4. (`C-exact-update-dry`)
7. **A computed version has no update target after a restore either.** With ``Version="$([System.String]::Concat('3.1', '.1'))"`` in a restored project, `guget list --metadata` gave `requestedExpression: "3.1.1"` and `updateTarget: "4.4.2"`. Main gives the expression as written and `null`. The guide names only the project that is not restored, and says nothing about `requestedExpression`. (`A-ls-expression-restored`)
8. **`updateTargetCompatibility` has a new value, `dropped`.** `guget list --outdated --update-target stable` on a `net8.0` project gave `compatible` for SqlClient 8.0.0, Http 11.0.1 and Logging 11.0.1. Main gives `dropped`. The versions are the same. (`D-net6-outdated-stable`, `D-net8net6-outdated-stable`, `D-net8-outdated-stable`)
9. **`add --latest-compatible` works.** It exited 4 with `add needs an explicit --version; latest-version selection is available for update`. Main adds the update target and exits 0. The guide names no version flag and `--latest`. (`E-add-latest-compatible`, `D-*-add-ef`)
10. **The table format shows paths relative to the workspace.** `guget list --format table` has `App/App.csproj` under VERSION OWNER where v1.12.0 had the absolute path. TSV and JSON still have absolute paths. (`E-list-table`)
11. **An invalid `--version` prints a JSON document.** `guget update Serilog --version nope --all --format json` printed only to stderr. Main also prints a document with `status: "invalid"`. Both exit 1. (`E-err-badversion`)
12. **`updateTarget` is `null` in more failed documents.** It was `compatible-stable` for `update` of a package nothing references (exit 4) and for a `list` that timed out (exit 124). (`E-err-nopackage`, `E-err-timeout`)
13. **`list` exits 7 when a source's vulnerability data cannot be read.** `guget list --metadata` and `guget list --vulnerable` exited 0 in v1.12.0. The guide describes the fields and the warning, but not the exit code. (`A-ls-audit`, `A-ls-audit-vulnerable`)
14. **Texts in `error` changed.** The exit codes did not. The cases:

| Case | v1.12.0 | Now |
| --- | --- | --- |
| `update Dapper`, which nothing references | `edit refused: package "Dapper" is not installed in the selected scope` | `Dapper is not declared by any project in the selected scope, nor in their resolved graphs` |
| `update --file` for an exact pin | `"Serilog" is pinned to [3.1.1] in ...` | `Serilog is pinned at "[3.1.1]" in ...` |
| `remove` of a package with one version per framework | `... has 2 definitions; ownership is not unique` | `... has conditional ownership and is read-only` |
| `--file` that is no project | ends with the path | adds `; guget detect lists them` |
| `--project` that does not exist | `finding projects: stat W/nope: no such file or directory` | `W/nope: no such folder` |
| No projects | `no parseable .csproj, .fsproj, or .vbproj files found in: W` | `no .NET projects or package manifests (...) found in: W` |
| A project that is not XML | `incomplete workspace discovery: project ... could not be parsed: ...` | `cannot read ...: parse XML: ...` |
| Restore fails | `restore failed for 1 of 1 project(s)` | `restore failed for 1 of 1 project(s) or lockfile(s)` |

The usage text for an unknown command and for `--file` with `--all` changed on stderr as well.

One more thing, new in main and so not a difference from v1.12.0. When a package has one version per target framework, `changes` has one row for two different edits. `guget update Microsoft.Extensions.Logging` wrote `10.0.16` for `net8.0` and `11.0.1` for `net10.0`. The document lists only `11.0.1`. (`A-work-tfm`)

## Rows of `docs/upgrading.md` that are not true as written

1. **List and show, "A new version that needs a package version no source has".** The row says the target is now "The newest version that can be restored, or `null`". I saw that only when the project declares the needed package itself.

   | Project has | Needs | `list --metadata` now | `update PACKAGE` and `update` write | `dotnet restore` |
   | --- | --- | --- | --- | --- |
   | `Cmp.Ghosted 1.0.0` | 2.0.0 needs `Cmp.Ghost`, on no source | 2.0.0, as in v1.12.0 | 2.0.0, exit 0, no warning about it | NU1101 |
   | `Cmp.Future 1.0.0` | 2.0.0 needs `Cmp.A` 9.0.0, newest is 2.0.0 | 2.0.0, as in v1.12.0 | 2.0.0, exit 0, no warning about it | NU1102 |
   | `Cmp.Future 1.0.0` and `Cmp.A 1.0.0` | the same | 1.5.0 | 1.5.0, with a warning | accepted |

   Commands: `guget list --metadata`, `guget update Cmp.Ghosted`, `guget update Cmp.Future`, `guget update`. (`A-ls-ghost`, `A-up-ghost`, `A-bulk-ghost` and the same three for `future` and `future-declared`)
2. **Updates that hold back, "A floating version such as `2.8.*` stays as it is. Pass `--include-pinned` to move it. `update PACKAGE` exits 4 without it".** True when the float is the only thing to update. With `Serilog 3.*` in App and `Serilog 3.1.1` in Lib, `guget update Serilog` moves Lib and exits 0. `guget update Serilog --include-pinned` does the same: App keeps `3.*` with an `unchanged` row and no message says why. v1.12.0 wrote `4.4.2` to both. (`B-float-beside`, `B-float-beside-plain`)
3. **List and show, "A source fails", "The row has the reason in `metadataError`".** With sources `main` and `down`, `guget list --metadata` exits 7 and each row has `metadataError: null`. The reason is only in `warnings`. When every source fails, `packages` is `[]`, so there is no row. The field was filled when no source had one of the packages: `package "Cmp.Ghost" not found`. (`A-ls-source-fails`, `A-ls-sources-fail`, `A-ls-nosource`)
4. **Update, "`--file` for a project that another one references".** The warning also appears the other way round. App references Lib, and `guget update Serilog --file App/App.csproj` warns `Serilog: Lib.csproj is linked and stays at 3.1.1; update Serilog --all updates it too`. (`C-linked-update-file`)

5. **Update, "`update` without `--restore`".** The row says `warnings` names the projects to restore. `guget update PACKAGE` does that. `guget update` without a package edits the project and leaves `warnings` empty, with nothing on stderr about a restore. (`A-up-norestore-bulk`, `A-work-bulk`)

Two rows have an example that has aged rather than a wrong rule. I can only guess that the `[7.0.0,8.0.0)` example is System.IdentityModel.Tokens.Jwt, because the guide names no package. That one still becomes `[7.7.3,8.0.0)`, but v1.12.0 now writes `8.26.0`, not `8.25.0`. And `Ctrl+U` in the "Keys" section asks for `y` before it writes, which the section does not mention.

## A. Rows of `docs/upgrading.md`

The first column quotes the row, so every difference here is one the guide names, except where the last column says otherwise.

### Top of the page and `--latest-stable`

| Row | Command | v1.12.0 | Now | Restore | True as written |
| --- | --- | --- | --- | --- | --- |
| "`guget update` in a .NET repository now also edits its `package.json`" | loop of `update P --latest --all`, now `update` | Cmp.A 2.0.0 | Cmp.A 2.0.0 and cmp-js 1.1.0 in `web/package.json` | ok | yes |
| "pass `--ecosystem nuget`", "`GUGET_ECOSYSTEMS=nuget`" | `update` with each | Cmp.A only | Cmp.A only | ok | yes |
| Every ecosystem is on | `list` | NuGet rows | also a row for cmp-js | | yes |
| "searches NuGet as before when only .NET projects are found, or when the workspace directory itself has a .NET project and no other" | `search Serilog`, `search Cmp` | exit 0 | exit 0, same results | | yes, both |
| "`search` asks, or exits 4 with no terminal" | `search Cmp` | exit 0 | exit 4, exit 0 with `--ecosystem nuget` | | yes |
| "is no longer sent to the NuGet sources" | `search org.example:cmp` | exit 0 | exit 4, exit 0 with `--ecosystem nuget` | | yes |
| "take the flags they took in v1.12.0" | `help` of 9 commands | | only `--latest-stable` is gone, from `add` and `update` | | yes |
| "It keeps your settings file" | `config show` on a v1.12.0 file | 7 settings | the same 7 values and sources, 2 new settings | | yes |
| "`update` now exits 1 with `unknown flag --latest-stable`" | `update EF --latest-stable --all`, `net8.0` | EF 11.0.1, restore NU1202 | exit 1, that message | | yes |
| "No version flag" | `update EF` | | EF 9.0.23 | ok | yes |
| "`--version VERSION`" | `update EF --version 11.0.1` | | EF 11.0.1 | NU1202 | yes |
| "`--update-target stable`" | `update EF --latest --update-target stable --all` | | EF 11.0.1, warns that it does not support net8.0 | NU1202 | yes |

### Commands that failed and now work

| Row | Command | v1.12.0 | Now | Restore | True as written |
| --- | --- | --- | --- | --- | --- |
| "`update PACKAGE` with no version flag" | `update Serilog --all` | exit 1 | 4.4.2 | ok | yes |
| "`update PACKAGE` and `restore` with no `--file` or `--all`" | `update Serilog --latest`, `restore` | exit 1, exit 1 | both projects, exit 0 | ok | yes |
| "`add PACKAGE` with no `--file`" | `add Dapper --version 2.1.35` | exit 1 | one project: added. Two: exit 4 and lists them | ok | yes |
| "`remove PACKAGE` with no `--file` or `--all`" | `remove Serilog` | exit 1 | one project: removed. Two: exit 4 and lists them | ok | yes |
| "`update` with no package" | `update` | exit 1 | 4.4.2 | ok | yes |
| "`add PACKAGE` with no version flag, or with `--latest`" | `add Dapper --file App` with each | exit 1 | 2.1.100 | ok | yes |
| "`update` of a version that a property sets" | `update Serilog` | exit 4 | property set to 4.4.2 | ok | yes |
| "`update` of a package with one version per target framework" | `update Logging` | exit 4 | `net8.0` 10.0.16, `net10.0` 11.0.1 | ok | yes, but `changes` has one row |
| "`update` of a package that no project references directly" | `update Cmp.Vuln`, `update Cmp.Base` | exit 4 | adds Cmp.Vuln 1.0.1, moves the central pin to 2.0.0 | ok | yes |

### Updates that hold back and lockfiles

| Row | Command | v1.12.0 | Now | Restore | True as written |
| --- | --- | --- | --- | --- | --- |
| "An update that needs other packages moved too" | `update Cmp.Top --latest --all` | 2.0.0 alone, restore NU1605 | exit 4, Cmp.Base in `alsoUpdates`. With `--include-needed` both move | ok | yes |
| "A floating version such as `2.8.*`" | `update Dapper --latest --all`, `2.0.*` | 2.1.100 | exit 4. With `--include-pinned`, `2.1.*` | ok | not always, see above |
| "A range with an upper bound" | `update` of Polly, Npgsql, Jwt at `[7.0.0,8.0.0)` | 8.9.1, 11.0.0, 8.26.0 | `[7.2.4,`, `[7.0.10,`, `[7.7.3,` with `8.0.0)` | ok | yes |
| "skips a version that dropped its build for your .NET" | `update Logging --latest --all`, `net8.0` | 11.0.1 | 10.0.16 | ok | yes |
| "projects linked by `ProjectReference` move to one version" | the same, `net10.0` app and `net8.0` library | 11.0.1 in both | 10.0.16 in both, and a note | ok | yes |
| "updates an existing `packages.lock.json` itself" | `update Serilog --latest --all` | project only, locked restore NU1004 | project and lockfile, both in `changed` | ok, locked | yes |
| "`add` and `remove` give it an `update lockfile` row" | `add Dapper`, `remove Serilog` | project only, locked restore NU1004 | project and lockfile, with the row | ok, locked | yes |
| "A lockfile it leaves to a restore is in the new `lockfilesBehind` array" | `update Cmp.A --version 1.1.0 --all`, folder source | project only | project only, App in `lockfilesBehind`, warning | NU1004 locked, as warned | yes |

### Update

| Row | Command | v1.12.0 | Now | Restore | True as written |
| --- | --- | --- | --- | --- | --- |
| "`--all` with an exact pin such as `[1.0.0]` in one project" | `update Serilog --latest --all` | Lib 4.4.2, `skip (pinned)` row, exit 0 | exit 4, nothing written. `--include-pinned` moves both, `--file Lib` moves Lib | ok | yes |
| "`--dry-run --file` for a project with an exact pin" | `update Serilog --latest --dry-run --file App` | exit 4 | exit 0, pin planned, `alsoUpdates` and `notes` | | yes |
| "A version from an MSBuild property" | `update Cmp.A --latest --all` | exit 4 | property 2.0.0. Shared with Cmp.B: exit 4, and both with `--include-needed` | ok | yes |
| "`--version` with a version from an MSBuild property" | `update Cmp.A --version 1.1.0 --all` | exit 4 | property 1.1.0, a row for each package | ok | yes |
| "Several `--file` projects, where one does not have the package" | `update Serilog --latest --file App --file Lib` | App 4.4.2, exit 0 | exit 4, `Serilog is not declared in Lib/Lib.csproj` | | yes |
| "A package a project has only as a `PackageDownload`" | `update Serilog --latest --all` | exit 4, "not installed" | exit 4, "read-only here" | | yes |
| "`--file` for one of several projects that share a central version" | `update Serilog --latest --file App` | one row | a second row with `projectPath` for Lib | ok | yes |
| "Nothing newer that the sources of every project sharing a central version have" | `update Cmp.A --latest --all` | `unchanged` row, warning | `unchanged` row, no warning | | yes |
| "`--version` with the version the project has" | `update Serilog --version 3.1.1 --all` | no row | `unchanged` row | | yes |
| "`skipped`" | `update Cmp.A --latest --all`, one project current | 0 | 1 | ok | yes |
| "`--version` with an unlisted or deprecated version" | `update Cmp.Unl` and `Cmp.Depr --version 1.1.0 --all` | written | written, with a warning | ok | yes |
| "`--file` for a project that another one references" | `update Cmp.A --latest --file Lib`, `update Cmp.Top --latest --file Lib` | written, no warning | written, warning names App | NU1605 for App, as warned | yes, but it also warns the other way round |
| "`update` without `--restore`" | `update Serilog --latest --all` | no warning | warning with the command, exit 0. None with `--restore` | ok | for `update PACKAGE` only, see above |
| "No source has the package or answers" | `update Cmp.Ghost`, and `Cmp.A` with only `down` | exit 3 | exit 3, new text with the reason | | yes |
| "`package` in a `changes` row" | `update serilog --latest --all` | `serilog` | `Serilog` | ok | yes |

### Add and remove

| Row | Command | v1.12.0 | Now | Restore | True as written |
| --- | --- | --- | --- | --- | --- |
| "`remove --all` of a reference that projects get from an imported file, or of a `GlobalPackageReference`" | `remove Serilog --all`, `remove Microsoft.SourceLink.GitHub --all` | exit 4 | removed from that file. With `--file` still exit 4 | ok | yes, both |
| "`remove` of a package a project has only as a `PackageDownload`" | `remove Serilog --all` | exit 4. Beside a reference exit 0 | exit 4. Beside a reference exit 7 and a warning | ok | yes |
| "`remove` without `--restore`" | `remove Serilog --all` | no warning | warning, exit 0 | ok | yes |
| "`remove` of a package the `--file` project does not have" | `remove Serilog --file App` | exit 4 | exit 4, new text | | yes |
| "`package` in a `changes` row of `remove`" | `remove serilog --all` | `serilog` | `Serilog` | ok | yes |
| "a version no source has, or a range none is in" | `add Cmp.A --version 9.9.9`, `[5.0.0,6.0.0)` | written, restore NU1102 | exit 4 | | yes |
| "`add --version` with an unlisted version" | `add Cmp.Unl --version 1.1.0` | written | written, warning | ok | yes |
| "when no source answers or none has the package" | `add Cmp.Ghost --version 1.0.0`, and `Cmp.A` with only `down` | written | exit 3 | | yes |
| "to several projects, where the sources of one do not have the version" | `add Cmp.A --version 2.0.0 --file App --file Lib` | written to both. Shared central file: exit 4 | App only, exit 7, for both shapes | ok | yes |
| "when a source is a folder and no other source has the version" | `add Cmp.A --version 1.0.0` | written | written, warning | ok | yes |
| "`add` to a project that has the package, itself or from an imported file" | `add Serilog --version 4.0.0` | exit 0, no change | exit 4 | | yes, both |
| "`add` to several projects, where one has the package or shares another central version of it" | `add Serilog --version 4.0.0 --file ... --file ...` | exit 0, and exit 4 for the central version | added to the other, exit 7 | ok | yes, both |
| "`add` without `--restore`" | `add Dapper --version 2.1.35` | no warning | warning | ok | yes |
| "`add --kind Directory.Build.props`" | the same with `--kind` | exit 1, unknown flag | reference in that file | ok | yes |

### List and show

All with `guget list --metadata`. Every row ran on both versions, so the two the ledger lists as never run on v1.12.0 are covered.

| Row | v1.12.0 | Now | True as written |
| --- | --- | --- | --- |
| "A range with an upper bound, or a float such as `1.*`" | Polly 8.9.1, Serilog 4.4.2, Dapper 2.1.100 | Polly 7.2.4, the floats `null` | yes |
| "Another package in the project allows only older versions" | Cmp.A 2.0.0 | 1.1.0 | yes |
| "Projects linked by `ProjectReference`, where one cannot take the newest version" | Logging 11.0.1 in both | 10.0.16 in both | yes |
| "A central version shared by projects with different sources" | App 2.0.0, Lib 1.1.0 | 1.1.0 for both, `latestStable` too | yes |
| "A package with one version per target framework" | 11.0.1 for both frameworks | `net8.0` 10.0.16, `net10.0` 11.0.1 | yes |
| "A project restored at a newer version than its file asks for" | `null` | 2.0.0 | yes |
| "A new version that needs a package version no source has" | 2.0.0 | 2.0.0, or 1.5.0 if the project declares the needed package | no, see above |
| "A version an MSBuild expression computes, in a project that is not restored" | 4.4.2 | `null` | yes, but a restored project gets `null` too |
| "A target framework Guget cannot read" (`custom1.0`) | 4.4.2 | `null` | yes |
| "A source's vulnerability data cannot be read" | `false`, exit 0 | `null`, exit 7, and `--vulnerable` counts it in a warning | yes |
| "A source fails" | exit 7, or 3 when all fail | exit 7, or 3 when all fail, one line for each reason | not `metadataError`, see above |
| "`show PACKAGE` prints the same rows as before" | | the same, in text and JSON, and for a package nothing references | yes |

### JSON output and keys

| Row | v1.12.0 | Now | True as written |
| --- | --- | --- | --- |
| "No key was removed or changed type" | | true of all 410 pairs of documents | yes |
| "`versionOwner` and `ownerPath` of a version set by a property" and "`editSupported` is `true`" | App.csproj, `false` | Directory.Build.props, `true` | yes |
| "The implicit `NETStandard.Library` row" | the SDK's props file | `null` in all three | yes |
| "`vulnerable` and `advisories` follow the project's `NuGetAuditLevel`" and the two other settings | `true` with a high advisory | `false`, `[]` for each of the three | yes |
| "Entries in `advisories` gained ..." | `severity`, `url` | the six new keys, only `id` filled | yes |
| "`list` has a row for each central version that pins a transitive package" | no row | a row for Cmp.Base | yes |
| "`Esc` no longer quits", "`q` and `Ctrl+C` quit" | all three quit | `q` and `Ctrl+C` quit, `Esc` does not | yes |
| "`Ctrl+U` updates every outdated package the list shows" | does nothing | after `y`: writes Logging 10.0.16 | yes, it asks first |
| "`a` and `A` do nothing" (only `a` was run) | writes Logging 11.0.1 | writes nothing | yes |

## B. The four cases of the ledger finding

| Case | Command | v1.12.0 | Now | Named in the guide | Restore |
| --- | --- | --- | --- | --- | --- |
| Bounded range, nothing newer inside (`[7.2.4,8.0.0)`) | `update Polly --latest --all` | 8.9.1, exit 0 | exit 4, nothing written | no | |
| Bounded range, newer inside and past it (`[7.0.0,8.0.0)`) | the same | 8.9.1 | `[7.2.4,8.0.0)`, no word about 8.9.1 | "A range with an upper bound moves inside the bound" | ok |
| The same with `--include-pinned` | `update Polly --latest --all --include-pinned` | 8.9.1 | `[7.2.4,8.0.0)`, no word about 8.9.1 | the same row | ok |
| The same, `--version` past it | `update Polly --version 8.5.0 --all` | 8.5.0 | exit 4, nothing written | no | |
| The same, `--version` inside it | `update Polly --version 7.2.3 --all` | `7.2.3` | `[7.2.3,8.0.0)` | no | ok |
| Central version, nothing newer in common | `update Cmp.A --latest --all`, and `--file App` | `unchanged`, a warning names both projects, exit 0 | `unchanged`, no warning, exit 0 | "Nothing newer that the sources of every project sharing a central version have" | |
| Float beside a project that can move, `--include-pinned` | `update Serilog --latest --all --include-pinned` | both 4.4.2 | Lib 4.4.2, App keeps `3.*` with an `unchanged` row, no message | the row says the opposite | ok |
| The same without `--include-pinned` | `update Serilog --latest --all` | both 4.4.2 | the same as above, exit 0 | the row says exit 4 | ok |
| Several `--file`, one lacks the package | `update Serilog --latest --file App --file Lib` | App 4.4.2, exit 0 | exit 4, nothing written | "Several `--file` projects, where one does not have the package" | |

Today's shorter commands (`update Polly`, `update Serilog --include-pinned`) gave the same result as the v1.12.0 ones each time. So did the text format.

## C. Baseline shapes

Each shape ran the same 16 commands: `list` and `list --outdated` as text and JSON, `update PACKAGE` as text, JSON, dry run, with `--file` and with `--version`, a bulk update and its dry run, and `add` and `remove` with a dry run each. For a bulk update the v1.12.0 script loops over `list --outdated`.

Three differences hold for every shape. `update --all` without a package exited 1 and now works. An edit of a named package without `--restore` warns. `add Dapper` without a version writes 2.1.100. The guide names all three. The table has the rest.

| Shape | Same | Different | Named in the guide | Restore |
| --- | --- | --- | --- | --- |
| `PackageReference` | everything | | | ok |
| Central package management | everything else | `update --file App` has a second row for Lib | yes, "`--file` for one of several projects that share a central version" | ok |
| Property in `Directory.Build.props` | `add` | `update` and bulk: exit 4 before, now write the property. `list`: owner and `editSupported` | yes | ok |
| | | `remove`: exit 4 before, now removes | no | ok |
| `VersionOverride` | everything. Both versions move, `--file App` moves only the override | | | ok |
| Conditional reference per framework | `add` | `update` and bulk: exit 4 before, now write both. `list`: targets and `editSupported` | yes | ok |
| | | `remove`: exit 4 in both, other text | no | |
| Exact pin `[3.1.1]` | `list`, `add`, `remove`, the files after a bulk update | `update PACKAGE`: `skip (pinned)` and exit 0 before, now exit 4 | yes, "`--all` with an exact pin" | |
| | | `--all --dry-run`: `skip (pinned)` before, now a planned update | no | |
| Float `3.*` | `add`, `remove` | `update`: 4.4.2 before, now exit 4. Bulk leaves it. `list --outdated` has no row for it | yes | ok |
| `packages.lock.json` | `list` | the lockfile is written with the project and has a row. v1.12.0 left it, and its locked restore failed with NU1004 every time | yes | ok, locked |
| Linked projects, 4.0.0 and 3.1.1 | everything else | `update --file App` warns that Lib stays | yes, but see the rows above | ok |
| `PrivateAssets` and `IncludeAssets` | everything. All metadata was kept, as attributes and as elements | | | ok |
| `GlobalPackageReference` | everything else | `remove --all`: exit 4 before, now removes it | yes | ok |

`remove PACKAGE` with no scope exits 4 where two projects have the package (central, `VersionOverride` and linked shapes). v1.12.0 exited 1 without a scope.

## D. Target-framework compatibility

What `list --outdated` offered as `updateTarget`:

| Package | `net6.0` | `net8.0;net6.0` | `net8.0` | `netstandard2.0` |
| --- | --- | --- | --- | --- |
| EF | 7.0.20, same | 7.0.20, same | 9.0.23, same | 3.1.32, same |
| Logging, Http | 11.0.1, now 8.0.1 | 11.0.1, now 8.0.1 | 11.0.1, now 10.0.16 | 11.0.1, same |
| SqlClient | 8.0.0, now 5.2.3 | 8.0.0, now 5.2.3 | 8.0.0, now 7.1.2 | 8.0.0, same |
| Dapper 2.1.35 | 2.1.100, now `null` | 2.1.100, now `null` | 2.1.100, same | 2.1.100, same |
| Serilog | 4.4.2, same | 4.4.2, same | 4.4.2, same | 4.4.2, same |

The guide names these: "The update target skips a version that dropped its build for your .NET". With `--update-target stable` both binaries offer the same versions, 11.0.1 for EF included, and main marks some as `dropped`.

What the updates wrote, in a project that has all six packages:

| Command | v1.12.0 | Restore of that | Now | Restore | Named in the guide |
| --- | --- | --- | --- | --- | --- |
| `update EF`, `net6.0` and `net8.0;net6.0` | 7.0.20 | NU1605 | exit 4, needs Logging 8.0.1. Both with `--include-needed` | ok | "An update that needs other packages moved too" |
| `update EF`, `net8.0` | 9.0.23 | NU1605 | exit 4, needs Logging 10.0.16. Both with `--include-needed` | ok | the same |
| `update EF`, `netstandard2.0` | 3.1.32 | ok | 3.1.32 | ok | same result |
| `update Http`, all four | 11.0.1 | NU1605 | exit 4, needs Logging. Both with `--include-needed` | ok | the same row |
| `update Logging`, `update SqlClient`, all four | the targets above | ok | the targets above | ok | "dropped its build" |
| bulk, `net6.0` and `net8.0;net6.0` | all six | ok | five, without Dapper | ok | "dropped its build" |
| bulk, `net8.0` | all six | ok | all six, at the targets above | ok | "dropped its build" |
| bulk, `netstandard2.0` | all six | ok | all six, the same versions | ok | same files |
| `update EF --latest-stable`, all four | 11.0.1 | NU1202 | exit 1. `--update-target stable --include-needed` writes 11.0.1 and warns | NU1202 | "The `--latest-stable` flag is gone" |
| `add EF --latest-compatible`, all four | exit 4 | | 7.0.20, 7.0.20, 9.0.23, 3.1.32 | ok | no |

The v1.12.0 loop script, run unchanged on main, leaves packages behind. `update EF` exits 4 and so does `update Http` when Logging has not moved yet. On `net8.0` it moved Logging, SqlClient, Serilog and Dapper but not EF and Http. `guget update` moved all six.

With EF, Logging or SqlClient as the only package, both binaries wrote the targets above for each framework, and restore accepted every one.

I saw no update target of main that restore refused for a target-framework reason, except where the command asked for it with `--version` or `--update-target stable`.

## E. Output contract

No document of main lacks a key that v1.12.0 had, and none renamed one. That covers `list`, `list --outdated`, `update --dry-run` and every other command that printed JSON from both, 410 pairs. Rows come in the same order.

New keys:

| Document | Added |
| --- | --- |
| `list`, `show` rows | `ecosystem`, `held`, `kind`, `role`, `via`, `versionRef`, `source`, `platform`, `updateTargetLimit`, `metadataError`, `advisoryError`, `lockfileBehind`, and `paths` on transitive rows |
| `advisories` entries | `id`, `aliases`, `title`, `range`, `fixed`, `informational` |
| `update`, `add`, `remove` | `lockfilesBehind`, and when there is something to say `alsoUpdates`, `notes`, `fixes`, `removesFrom` |
| `changes` rows | `projectPath`, `property`, `raisedBy`, `sharedWith` where they apply |
| `search` rows | `ecosystem`, `deprecated`, `downloads`, `verified` |
| `sources` rows | `ecosystem`, `authenticated`, `configuredIn`, `public` |
| `restore` rows | `ecosystem`, `command`, `lockfile` |

Exit codes that changed for the same command. Each is in the tables above, where the guide's row is quoted:

| Command | v1.12.0 | Now | Named in the guide |
| --- | --- | --- | --- |
| Commands without a scope, version flag or package | 1 | 0, or 1 or 4 when several projects could be meant | yes |
| `update --latest-stable` | 0 | 1 | yes |
| `add --latest-stable` | 4 | 1 | the flag is, this code is not |
| `add --latest-compatible` | 4 | 0 | no |
| `update` of an exact pin, `--all` | 0 | 4 | yes |
| `update --dry-run --file` of an exact pin | 4 | 0 | yes |
| `update` of a float | 0 | 4 | yes |
| `update` of a bounded range with nothing newer inside, or `--version` past it | 0 | 4 | no |
| `update` that needs another package | 0 | 4 | yes |
| `update` of a property, a per-framework version, a transitive package or a central pin | 4 | 0 | yes |
| `update` with several `--file`, one lacks the package | 0 | 4 | yes |
| `update` when one of two sources fails | 0 | 7 | no |
| `remove` of an imported or global reference | 4 | 0 | yes |
| `remove` where a property sets the version | 4 | 0 | no |
| `remove` beside a `PackageDownload` | 0 | 7 | yes |
| `add` of a package the project has | 0 | 4 | yes |
| `add` of a version, range or package no source has | 0 | 4 or 3 | yes |
| `add` to several projects, one cannot take it | 0 or 4 | 7 | yes |
| `list` when vulnerability data cannot be read | 0 | 7 | no, the row gives the fields but not the code |
| `search` in a mixed repository | 0 | 1 | yes |

These gave the same code in both: a bad `--version` (1), `--file` that is no project (1), an unknown flag or command (1), `--file` with `--all` (1), no projects or a bad `--project` (2), every source failing (3), a package nothing references (4), an unwritable `--output` (5), a failed restore (6), a missing restore in `list` (7), and a timeout (124).

TSV headers and columns, JSON lines and templates (`{{.package}}`, `{{.changed}}`) are the same. In JSON lines `ecosystem` now comes first in the object. `update --version` still writes a version nuget.org does not have (`Serilog 99.0.0`), and restore refuses it with NU1102 from both.

## What I could not run

- `guget self-update` from 1.12 to 2.0: there is no published release with this code to update to, and both test builds call themselves `dev`.
- The questions `update`, `add`, `remove` and `search` ask on a terminal. I ran every command without one.
- The `T` package graph and other TUI views. For keys I checked only whether Guget quit and which files changed.
- Sources that need a sign-in, paid feeds and Windows, as the task left them out.
- A nuget.org outage. The failing sources are local ones that answer with HTTP 500.

## Inference

These follow from the results but I did not test them on their own.

- Main reads the needs of a new version against the packages the project declares, and does not look up whether an undeclared one exists. That would explain why only the third case in the first untrue row is held back.
- The `net6.0` Dapper row has no target because each later version dropped the build that a `net6.0` project uses.
