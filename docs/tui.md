# Manage packages in the TUI

Open the directory containing your projects:

```bash
guget --project ./src
```

You can also run `guget` in that directory. Give the terminal at least 70 columns
and 12 rows; a window snapped to half of a small screen fits, with narrower
panels. Press `?` for help, and use `Ctrl+C` to quit from any screen.

The TUI also lists npm, LibMan, Go, Cargo, Python, and Maven/Gradle projects
in the same directory, and opens a directory that has no .NET projects at all.
See [other ecosystems](#other-ecosystems).

## Select the project you want to change

The left panel groups projects and shared props files by parent directory, keeping
their existing order within each directory. Select an individual
project, then press `Tab` or `Enter` to focus its packages. Use `Tab` and
`Shift+Tab` to move between panels. `Enter` on a package focuses its detail,
and `Esc` goes back to the package list. With the detail focused, `u`, `U`,
`Ctrl+U`, `d`, `t`, `v`, and `n` act on the package it
shows, as they do in the list.

**Below 120 columns the package list has priority.** Two panels show at a
time: the projects and the packages, or the packages and the package detail.
`Enter` on a package, or `Tab` from the packages, shows the detail; `Esc`
returns to the packages, and `Tab` moves on to the projects. Requested gives way before Available, and when
only one version column fits, Requested goes, so the list always says what
each package can move to. The detail panel shows the requested version.

**All Projects includes every discovered project.** With that row selected,
quick updates, version-picker Apply, and removal operate across projects
containing the selected package. For a single-project change, select that
project first. Editing a shared version can still affect other projects; see
[shared package versions](project-support.md#central-package-management).

Use arrow keys to navigate. `j` and `k` also navigate lists. `PgUp` and
`PgDn` move a page, and `Home` and `End`, or `g` and `G`, move to the first or
last row of the Projects panel, the package list, and the version picker. The package detail
panel shows metadata, versions, and notices for the selected package.

## Read the package detail

The right panel shows the selected package: its name, linked to its public
page, and its source, then what each key does, what is in the way, the files
that change, known vulnerabilities, and what the source says about it.

```text
vite ↗                                          npmjs
─────────────────────────────────────────────────────
bookshelf-web · dev

u  8.4.3  major  fixes 20/20
v  6.4.4  major  fixes 20/20  lowest

! also updates
  @vitejs/plugin-react  4.2.1 → 5.2.0

package.json  ^5.1.4 → ^8.4.3
bun.lock      5.1.4  then r

▲ 2 high 15 moderate 3 low                   fixed in
  high     GHSA-c27g-q93r-2cwf ↗                5.4.9
```

- **Keys.** The version `u` writes, how far it moves, and how many of the known
  vulnerabilities it fixes. A `v` row is a version you can pick with `v`: the
  latest stable version when `u` stops before it, and `v … lowest`, the lowest
  version that fixes them all, when `u` goes further. `! not net8.0` marks a
  version the project cannot use, `moves pin` an exact pin (the key asks
  first), `past pin` a version past a pinned range, `edit by hand` a range
  Guget cannot rewrite, and `per project` a version that differs by project.
- **Problems.** Only what needs attention, each with its marker.
- **Files.** Each file that changes, with its request and what the key makes
  of it. `then r` says the restore updates the lockfile, and `on r` that a
  move waits for it. With All Projects selected, each project has its own
  row, and a shared file lists the projects that use it.

A wide terminal gives most of its extra room to the package list. `[` and `]`
change the panel's width.

## Update a package

1. Select a project and package.
2. Press `v` to open its version picker.
3. Select a version and press `Enter` or click Apply.
4. Confirm if the current version is pinned.
5. Press `r` to restore the selected project.

The picker marks framework compatibility, prereleases, known vulnerabilities
(`▲`), and deprecated versions (`~`) when the source supplies that metadata.
NuGet deprecates individual versions, so each one carries its own `~`. The
`~ deprecated` line under the package name appears when the newest stable
version is deprecated, and names the suggested replacement. Compatibility
indicators are guidance; restore and your project tests validate the result.
A version marked `no net8.0 build` restores, but the package [stopped building
for that .NET](settings.md#versions-without-a-build-for-your-net).

In the other ecosystems the picker opens at once, and the `▲` marks follow when
the advisory service answers. `checking vulnerabilities…` shows until then. If
the service does not answer, or the package is private, the picker shows
`? vulnerabilities not checked` with the reason and marks no version. The next
`v` asks again after a failure. A version the project's Go, Rust, Python, or
Java version cannot use is colored `incompat`, and the selected one says what it
needs, such as `✗ needs Go 1.25`. npm only warns about `engines.node`, so there
it reads `! needs Node.js >=22`. See [which versions are
checked](#versions-the-picker-checks).

Compatibility follows NuGet's framework rules, judged from the frameworks the
source lists for each version. A .NET Framework-only package counts as
compatible with .NET, .NET Core 2.0+, and .NET Standard 2.0+ projects because
restore accepts it through AssetTargetFallback, with warning NU1701. Target
frameworks that come from MSBuild properties Guget cannot evaluate are skipped.
Unlisted versions appear in the version list, but Guget never chooses one as
the latest or default version.

For quick updates from the package panel:

| Key | Scope and version |
| --- | --- |
| `u` | The update target for the selected project, in every section that declares the package, such as `dependencies` and `devDependencies`. A pinned section keeps to its [pinned range](cli.md#pinned-ranges). |
| `U` | Apply the selected package's update target across projects. |
| `Ctrl+U` | Update every outdated package the list shows to its update target. See [update every package shown](#update-every-package-shown). |

To go past the update target, press `v` and pick a version.

Each press updates the selected row, and the selection stays at the same
list position. With the default sort, an updated row moves down and the next
outdated package takes its place. Holding `u` therefore updates the list row
after row. A row the key cannot update stops this: a pinned reference asks for
confirmation, a `[deps]` row asks to update the packages it needs too, and a
failed save reports why in the status line. Move past that row to continue. When `u` stops on a row it has nothing
for while the list has other updates, the status line counts them, past the
end of a section too: `xunit is up to date · 20 more updates below`. To
update them all at once, use [`Ctrl+U`](#update-every-package-shown).

An update that edits the manifest shows on its row at once, and you can
update the next package straight away. In other ecosystems an update changes
the manifest and the lockfile and runs no package manager. A lockfile
Guget cannot write stays behind until `r` restores the project (see
[lockfiles follow a restore](#lockfiles-follow-a-restore)). An update that
waited in the [queue](#queued-changes) leaves the cursor on the package it
is on, even if that package moves, so the next key acts on the package you
are looking at.

A `[deps]` row needs other packages changed too. Where one of them can move by
itself, the status sort lists it just above the first row that needs it, in
either direction, so holding `u` updates it before them. The other sorts do
not do this.

Package details load after the list opens and can change its order. Until you
select a row, the selection stays on the top row. After that it follows the
package you selected.

Once every package has loaded, Guget reads in the background what the new
version of each NuGet package needs, for the rows shown first. A row can then
change to an older version, the one `u` writes. If you press `u`, `U`, `v`, or
`Ctrl+U` before that, the footer can show `checking dependencies of Polly...`
while Guget reads what that update needs. Only then can `u` write an older
version than the row showed.

In a large workspace, working out which versions `u`, `U`, `v`, or `Ctrl+U`
writes can take a second or more. The footer then shows `checking versions for
Polly...`, and you can keep browsing. The update still applies to the package
and the view you pressed it in. If the workspace reloads meanwhile, Guget works
the versions out again. `Esc` stops it before anything is written, and the
status line says `■ Stopped u Polly`.

A version that needs a package no source has, or a version of it none has, is
not written: `Contoso.Web needs Contoso.Core >=2.0.0, newest is 1.9.0
(App.csproj)`. `v` writes it all the same and warns with that reason.
When a source does not answer for one of those packages, the update goes ahead
without it: the status line starts with `▲` and says `needs not checked:
Polly.Core`, the log says why, and restore may fail with NU1605. The next
press reads it again. The background read asks for such a package once per
load. Its row keeps the newer version, and the detail panel says `? needs not
checked: Polly.Core`.

Guget makes one package change at a time. A change you press while a save
or reload runs waits in the [queue](#queued-changes) and runs when it ends.

The update target follows the [`update-target` setting](settings.md#update-target):

| Value | Alias | Meaning |
| --- | --- | --- |
| `compatible-stable` | | The newest stable version the project can use. The default. |
| `compatible` | `prerelease` | The newest version the project can use, prereleases included. |
| `stable` | `latest` | The newest stable version, whether or not the project can use it. |

Under the first two, Guget passes over a version that [has no build for the
project's .NET](settings.md#versions-without-a-build-for-your-net) when an older
one does. `stable` chooses what `dotnet package update` would.

A reference on a prerelease, such as `11.0.0-preview.6`, follows these rules:

- Under `compatible-stable` and `stable`, it is offered newer prereleases
  until a stable version newer than it is listed. From then on it is offered
  the newest stable version.
- Under `compatible`, it is offered the newest version, prereleases included.

No update goes below the version in use, and the Available column never shows
an older version. When `u` has nothing newer, the status line says one of
these:

- `Polly is up to date`: it is at the target, or past it.
- `Polly stays in one.csproj, not 8.5.0: it shares its version with
  two.csproj`: the sources of a project with the same shared version, such as a
  central one, lack the newer one.
- `Polly 99.0.0 is not listed by any source; v picks a version`.
- `no source lists a version of Polly`, or `Polly has only unlisted versions`:
  Guget cannot tell whether it is up to date.
- `Nothing newer for Polly; v shows the versions this project can use`: a
  newer version exists, and the project cannot use it.
- `Nothing newer for Microsoft.Data.SqlClient; 8.0.0 has no net8.0 build`:
  the latest stable version has no build for the project's .NET.
- `Nothing newer for zod; 4.2.0 is less than 1 day old: pnpm 11 and later hold
  new versions back that long by default`: a
  [release-age gate](ecosystems/npm.md#release-age-gates) holds back every newer
  version.
- `Nothing newer that AutoFixture.AutoNSubstitute allows; v can update
  NSubstitute to 6.2.0`: a newer version is past a limit another package
  sets, or past the range (`Nothing newer within …`).
- `one: nothing newer within ~1.0.0; v there can update a to 2.0.0`: the same on
  All Projects, when the projects' sources share no version. Select `one` and
  press `v`.

A pinned reference, such as `[13.0.1]`, moves only after you confirm, from a
selected project and from All Projects alike, with `u`, `U`, or `v`. The
question names every project whose pin would move and shows each pin as its
project writes it. `Cancel` comes first and has the focus, so `Enter` alone
leaves the pin; press `y`, or `→` then `Enter`, to move it. The moved reference
stays a pin. `Ctrl+U` leaves pins alone. The question also lists the package's
pinned ranges in the same scope, described next, and `Update` moves them all
past themselves, as `guget update PACKAGE --include-pinned` does.

A range narrowed on purpose, such as NuGet's `1.2.*` or `[1.0,2.0)`, npm's
`~5.4.2` or `18.x`, or Python's `~=1.4`, is pinned by its range. The CLI's
[pinned ranges](cli.md#pinned-ranges) list every form. `u` stays inside it,
with no question: `~5.4.2` becomes `~5.4.5`. Going past it asks the same
question: `v` to a version past it, `u` on a row with nothing newer inside it,
and `U` when no project's declaration has an update without going past one.
Otherwise `U` updates what it can and leaves the ranges with nothing newer
inside, whichever project is selected, as `guget update PACKAGE --all` does.
The Requested column tags the row `pin`, and the detail panel shows
the version past it with the key that goes there and `past pin`. The rewrite
keeps the range's form: `~5.4.2` becomes `~7.0.2` and `1.2.*` becomes `2.1.*`.
A range with an explicit upper bound, such as `>=3.0.0 <3.3.0` or `[1.0,2.0)`,
cannot move past itself: the detail panel says `edit by hand`. `Ctrl+U` moves a
pinned range only inside it.

A range in npm's `peerDependencies` is pinned too, whatever its form, and does
not move inside itself either. `u`, `U`, and `Ctrl+U` move the package's other
sections and leave it. `u` asks for a package that is only a peer.

To see which setting is active, press `?`: the Settings section of the help
names it and what it chooses. The footer reads `u/U update/all` under every
setting, with a project or All Projects selected. "All" is all projects: `U`
applies the selected package in all projects.

When All Projects is selected, `u` also works across projects.

On All Projects, `u`, `U`, and `Ctrl+U` give each project its own newest
version that its frameworks can use. When a test project targets `net6.0` and
the app targets `net8.0`, one package can move to 7.0.20 in the test project
and to 9.0.23 in the app. The row then shows an update while any project has
one, and the Available column shows the spread of those versions, such as
`7.0.20–9.0.23`, as Requested shows the versions in use. Once each project
is at its own, it shows the newest. The detail panel gives each project a row with its
version and its target after `→`. A version that
several projects share, such as one in `Directory.Packages.props`, gets the
newest version every one of those projects can use.

All Projects also lists a `PackageVersion` that no project references but that
[pins a transitive package](cli.md#nuget-transitive-pins), with its central
file as the project. `u` and `Ctrl+U` update it like any other row.

Projects linked by `ProjectReference` share one version: the projects of the
row that reference one another, directly or through another project, get the
newest version every one of them can use, so a library and the app that
builds against it run the same version. The status line says so: `✓ Updated
Npgsql: linked projects share 8.0.9`. A project with no such link keeps its
own newest version. When no one version fits every linked project, each gets
its own, except that a referenced project never ends on a newer version than
a project that references it, which restore would refuse (NU1605); it stays
where it is. A pinned or held reference that stays where it is stays out of
the group, and a project it references does not move past the version it
stays at, for the same reason: it moves up to that version when it can use
it, and otherwise stays. A pin or a hold that `u` moves on
purpose, after its question, joins the group and takes its version in its
own form: `[1.0.0]` becomes `[2.0.0]` and `1.*` becomes `2.*`.
In one project's view, `u` and the version picker move that project
only, as you asked, and the status line warns about the linked projects it
leaves lower: `▲ Updated Db to 2.0.0; S6.csproj and S8.csproj are linked and
stay at 1.0.0; U updates them too`. Until they move, restore can refuse a
project that builds against a newer version than its own (NU1605); the log
says so. `Ctrl+U` in one project's view says so in its summary:
`2 linked projects stay lower`. The version picker writes the version you pick
as it is, also a lower one, and does not look for one that linked projects can
share. Only a Go version below what another module needs is
[raised](ecosystems/go.md#name-a-version-below-what-another-module-needs) to
it. Its warning also names linked projects left higher: `M.csproj is linked
and stays at 2.0.0; U in the version picker updates it too`. A version you pick, or the `stable` setting,
can require newer frameworks. Restore and test each affected project.
When a project uses a version its frameworks cannot use, the detail panel adds
`! 3.0.0 not usable by net8.0`. The row is marked `!` when no update is
available.
The version picker opens on the update target. For an add, that is the version
`guget add` writes without `--version`. When that is not the newest one, a line
above the list says why: `! 4.1.1: it needs typescript >=5.6.0, declared as
~5.1.3 (package.json)`. When no version fits, the line starts with `no version
fits`, and the picker opens on the newest. You can still choose any version.
The status line then says what the project's tool would refuse, as
[`add --version`](cli.md#add-a-package) does: `X 2.0.0: it needs Y >=3.0.0,
declared as 2.1.0 (App.csproj); restore may fail`.
When you add to several projects, the target, the marks, and that line cover
all of them. A version that one of them cannot use is marked `✗` and names it:
`two: needs Node.js 22`, or `two: not published` when that project's registries
do not have it. A project that no version fits gets a line of its own. It still
gets the version you pick. Go back and clear it to leave it out.

A shared file such as `Directory.Packages.props` can hold the version for
projects with different NuGet sources. Guget then refuses a version that the
sources of some of those projects lack, and writes nothing. The status line
names the file and the projects, for example `▲ Not updated: Polly 8.5.0 is not
available from the NuGet sources of Worker.csproj, which take its version from
Directory.Packages.props (shared by App.csproj, Worker.csproj)`.

The Available column shows the version `u` writes first. That is the update
target, or a lower version when another package or project allows no more. When
the latest stable version differs, it follows in parentheses:

| Setting | Available shows |
| --- | --- |
| `compatible-stable` | Newest compatible stable version, then the newest stable one if a framework cannot use it or it has no build for the project's .NET. |
| `compatible` | Newest compatible version, prereleases included, then the newest stable one if different. |
| `stable` | Newest stable version only. |

For example, `11.12.0 (12.2.0)` under `compatible-stable` means `u` goes to
11.12.0 and the latest stable version is 12.2.0, which a target framework
cannot use. When the
package is already at 11.12.0, its marker is `✓`, Available shows only
`(12.2.0)`, since `u` has nothing to install, and the detail panel marks the
parenthesized version `! not net8.0`.

When another package or project keeps `u` from the update target, the row is
marked `⇑` and still names the newer version: `8.57.1 (10.17.0)` means `u` goes
to 8.57.1. Only `(10.17.0)` means `u` writes nothing. The detail panel says why
in one line, such as `! stops at 8.57.1 in web, not 10.17.0:
eslint-config-airbnb-base ^15.0.0 allows eslint ^7.32.0 || ^8.2.0 only
(package.json)`. Guget works this out in the background once every package has
loaded. Until then the row shows the package's own update target. A NuGet row
can change once more, when Guget has [read what the new version
needs](#update-a-package). `Ctrl+U` can stop at a lower version than the row
shows, since it does not take needed packages along (see [Update every package
shown](#update-every-package-shown)).

`- (12.2.0)` means no version qualifies as the update target. A version older
than the one in use is never shown: its place holds `-`, or the parentheses
are left out. In a narrow
column the parenthesized version shortens to `(...)`; select the row to read
it in the detail panel.

A long request, such as a version range or a prerelease, is cut with `...` in
the Requested column when the panel cannot fit it beside Available. Select a
project and the row: the detail panel shows it in full beside its file.
With All Projects selected, it lists every project's request.

The detail panel names every file an update changes, for example
`Shop.Api.csproj  12.0.1 → 13.0.4`. `moves pin` beside a key says it moves an
exact pin and asks first, with Cancel focused. In another ecosystem the
lockfile has a row too: `then r` says the restore updates it. For pnpm it
adds `! runs .pnpmfile.cjs` when the project has one. When the package
manager moves the package inside its range in the lockfile alone (see
[Update a package in another
ecosystem](#update-a-package-in-another-ecosystem)), the
manifest's row keeps its range and the lockfile's row has the arrow, for
example `Cargo.lock  1.0.193 → 1.0.200  then r`.

With All Projects selected, the update target never lowers any project's
version, and prereleases count when the most recent version in use was
requested as a prerelease.

An available version marked `[deps]` needs other packages of the project
changed too. The detail panel lists them under `! also updates`, and `u` asks
once for all of them, with what those need in turn and any that are pinned:

```text
Update 4 more packages?
vitest 5.1.2 needs

@vitest/browser            4.1.12 → 5.1.2
@vitest/coverage-istanbul  4.1.12 → 5.1.2
@vitest/coverage-v8        4.1.12 → 5.1.2
@vitest/ui                 4.1.12 → 5.1.2
```

`Cancel` has the focus and changes nothing. `Update all` writes every one of
them in one save. Each goes to its own update target when that fits, and
otherwise to the newest version that does. A package whose requested range
already allows a version that fits is not asked about: only its lockfile entry
moves. When a package it needs has no version that fits, or Guget cannot edit
it, `u` takes the newest version that works without it. When there is none, the
move is past a pin or a held range, or the policy is `stable`, `u` changes
nothing and says which package is in the way, as the detail panel does.

Some packages take their version from the same place, such as an MSBuild or
Maven property or a Gradle catalog version. `u` moves them all to the newest
version every one of them has and can use. It asks first, and lists the other
packages:

```text
Update 1 more package?
com.example:a 1.1.0 also updates

com.example:b  1.0.0 → 1.1.0
```

Other projects can take the same package from one entry, such as a line of
`Directory.Packages.props`, a pnpm catalog entry, or a Cargo workspace
dependency. They move with it, and `u` does not ask. When one of them cannot
use the newest version, `u` writes the newest one they all can use, and the
status line says why: `✓ Updated x to 2.0.0 (1 file); stops at 2.0.0 in a, not
3.0.0: it shares its version with b`. It does the same when a package in one of
them allows only older versions, or would have to move and cannot.

With no newer version for all of them, `u` writes nothing and names the
package or the project in the way: `it shares its version with com.example:b,
and no newer version fits both`. `v` writes the version you pick without
asking, and the status line then warns: `com.example:b has no 1.2.0`.

When a source does not answer for a package in one project, `u` and `U` leave
the package where it is in every project and show what the source said. A shared
entry also stays when a source fails for a project you did not select that uses
it, or for an npm package beside it in one of its projects.

Guget reads this from what the versions declare: NuGet dependency groups, npm
`peerDependencies`, and Python requirements. Restore still validates the full
dependency graph. `v` writes the version you pick without asking. When the
project's tool would refuse it, the status line and the history say why, as
[`update --version`](cli.md#name-a-version-the-project-cannot-meet) does: `X
2.0.0: it needs Y >=3.0.0, declared as 2.1.0 (App.csproj); restore may fail`.

With All Projects selected, and with `U`, this also counts what .NET projects
linked by `ProjectReference` declare. An update of one selected project
leaves the linked projects alone. After `u`, the status line warns when one of them
needs a change: `Auto 1.0.0 in L.csproj needs >=2.0.0`. `Ctrl+U` on one
project logs one line for each such need, after the package's name.

A requested version marked `pin` is an explicit exact-version pin such as
`[13.0.1]`. This is separate from a dependency requirement. All Projects shows
pins beside each affected project's version in the detail panel.

The saved package state refreshes before the next change becomes available.
The footer shows `saving...` only for a save that takes longer than 80 ms. A
shorter save shows just its result.
You can continue navigating while saving, reloading, or fetching package information.

### Update every package shown

`Ctrl+U` updates every package the list shows that has an update, to the
update target, as `u` would. It follows what the list shows: All Projects or
the selected project, and the ecosystem [`e` shows](#show-one-ecosystem). It
works in every ecosystem, and from the Projects panel too.

One question comes first, with `Cancel` focused, so `Enter` alone changes
nothing. It counts the packages per ecosystem and says what it skips. When
the list already knows that some moves cross a major version, as `u` may in
every ecosystem, or that a target does not support a project's framework, a
line says how many; Guget looks nothing up to say so:

```text
Update 25 packages?
NuGet 6 · npm 11 · Go 4 · Cargo 3 · Python 1
to the update target, in All Projects
12 of 25 are major updates · 2 do not support net8.0
Skipped: 3 pinned, 2 read-only
```

If you select another project or change the ecosystem filter before the question
opens, Guget drops the update and says `ctrl+u dropped: the list changed`. Press
`Ctrl+U` again for the new list.

Press `y`, or move to `Update` with the arrow keys or `Tab` and press `Enter`.
Exact pins and read-only rows are skipped, and the log gives the reason for each
read-only one. A pinned range moves only inside
itself and counts as pinned when nothing newer is inside it: a pin moves only
with `u`, `U`, or `v`, which ask first. Pins, such ranges, and read-only rows
count once for each project and section that declares them, as the warnings of
`guget update` count them. A package still loading is skipped too,
and so is one that [a source did not answer
for](#when-one-source-does-not-answer), counted as `not fully checked`, and the
summary starts with `▲`. `guget update --all` skips it too, and exits 7.

The run then plans every package at once. `Ctrl+U` settles the plan one project
at a time, so every bulk update leaves a workspace that restores: a NuGet
package whose new version needs another package of the project newer (a
`[deps]` row) goes along when the same run moves that package far enough in
that project. When it does not, for example because that package is pinned, or
is a central version that pins a package the project only gets transitively,
the package goes to the newest version that works without it in that project.
Packages that keep each other back come down together in the same run.
When no version works, or the policy is `stable`, it stays where it is in that
project only, and so do that project's packages that need its new version. It
also stays in the projects that project references, which restore would
otherwise refuse (NU1605). The other projects still get it. The log has
one line for each package and reason, with the first project and how many
others: `Core stays in a.csproj and 3 other projects: ...`. The summary counts
them: `2 kept in some projects: Core (needs Cache first)`. The result is what `guget update
--all` writes.

When another installed package allows only older versions of a package, such as
AutoFixture.AutoNSubstitute 4.18.1 allowing NSubstitute below 6.0.0, `Ctrl+U`
stops at the newest version that limit allows, as `u` does, and the log says
so: `NSubstitute stops at 5.3.0 in Tests.csproj, not 6.2.0:
AutoFixture.AutoNSubstitute 4.18.1 allows NSubstitute < 6.0.0 only
(Tests.csproj)`. When the limit allows nothing newer, the package stays and the
question counts it as `capped by another package`. A package whose newer
version needs a dependency that no source has in a version it accepts counts as
`needs a dependency no source has`.

When nothing can move, no question opens. The status line counts what was
skipped, as in `Nothing shown to update to the update target; skipped: 1 needs
another package first`, and the log gives the same reasons.

The run writes each project's edits in one transaction; projects that share a file, such as a pnpm catalog or a
`Directory.Packages.props`, write together. A failed write leaves that
project's files as they were and the other projects' edits in place. When Go
modules need different versions of the same module, `go.mod` gets the highest,
in the same press.

Packages that take their version from one definition, such as an MSBuild or
Maven property or a Gradle catalog version, move together: to the newest
version every one of them has released and can use. The log says so when that
is not a package's own target: `b stops at 1.1.0 in pom.xml, not 1.3.0: it
shares its version with a`. With no newer version in common they stay, and the
question counts them as `sharing a version with no newer one in common`.

The same goes for one entry that several projects use, such as a pnpm catalog
entry or a Cargo workspace dependency. With one project selected, the other
projects that use the entry count too, because the edit moves them as well.
A package beside the entry that allows only older versions stops it at the
newest one that works in all its projects, and the log names that package.

The run writes the edits and each project's lockfile, once for all its
packages, and runs no tool. A lockfile Guget cannot write stays behind
until `r` or `R` restores the project, and an update inside the declared
range then waits for `r`, as with `u` (see
[lockfiles follow a restore](#lockfiles-follow-a-restore)). While the run
writes, the status row shows `ctrl+u · 24 packages`, and a key pressed
meanwhile is answered on that line, such as `ctrl+u is already running;
esc stops it`. The workspace reloads once, at the end. Nothing restores: `node_modules`,
an environment, a lockfile, or a .NET project's restore waits for `r`.

The run is one entry of the log, with every file it saved under it. The
moves that wait are noted there too: `Nothing ran yet; inside their
requested ranges, only the lockfiles move, with r: …`. When the run ends,
the status line has one summary: how many packages it updated, how many of
them wait for `r`, how many lockfiles are behind, the packages that failed
or were not updated and why, what the question said it skips, and the one key
that restores:

```text
✓ Updated 6 packages (npm 6) · 4 wait for r · 2 lockfiles behind; r restores
✓ Updated 24 packages (NuGet 6 · npm 11 · Go 4 · Cargo 3) · 1 waits for r · 3 lockfiles behind · skipped 3 pinned, 2 read-only; R restores
```

A narrow status row keeps what to press next and drops the rest in turn,
which the log keeps: why each package failed, the counts per ecosystem, the
time, the names that failed, then what was skipped down to its count, so
`2 failed: express, typescript` outlasts `(NuGet 4 · Go 5)`. A failure of
more than three packages keeps its first reason while it fits instead. What waits for `r` and the
lockfiles behind stay as long as the key does, so a narrow row reads, for
example, `✓ Updated 24 · 1 waits for r · 3 lockfiles behind · skipped 5; R
restores`.

### Queued changes

Guget saves one package change at a time, and a save and the reload after it
take milliseconds. A change you press during one waits in a queue: `u`,
`U`, `d` (after you confirm), and an add. A change also waits while a
restore (`r` or `R`) of its project runs, because the restore could undo it,
and while `Ctrl+U` runs. An edit of another project is written
at once meanwhile. The row of a queued change turns with the spinner, and
the detail panel says what it waits for, as in `… u queued`. The status row shows
the queue after the work it waits for, for example:

```text
⠋ npm install · web/package.json · 4s · queued: vite, react-dom
```

The queued changes of a project run in the order you pressed them once the
work ends.
Each acts on the package it was pressed on, even if the cursor moved; a
change whose package is gone after the reload is skipped, and the status
line says so. Pressing the same key on the same package again does not
queue it twice, and a held key does not repeat. An update key pressed on
the package being updated is dropped too, until its update has ended and
its versions have loaded again. A queued update whose package is still
loading after the reload waits for it, then runs. An update that moves an
exact pin asks its question when you press the key, not when its turn comes,
so the question never covers the result of the work before it; the
confirmed update then waits its turn. The question stays open across the
reload that work ends with, and the update it confirms is planned again
against the reloaded workspace; if that would move the pin to another
version, it asks again. A pin question asked while nothing runs closes if
the workspace reloads under it (a change on disk), and the status line says
so: `Dapper: question closed by a reload; press u again`. `Esc` clears the queue
(`■ Cleared 2 queued actions`), and stops any command that runs. If the
workspace cannot be reloaded, the queue is dropped and the status line says
to fix the files and press `Ctrl+R`.

## Add a package

1. Select the destination project, or All Projects, and press `/`.
2. Type a package name and wait for results.
3. Select a result and press `Enter`.
4. From All Projects, choose the projects and press `Enter`.
5. Choose a version and press `Enter` or click Add.
6. If prompted, choose the section, project file, or shared props location.
7. Restore the affected projects with `r`.

`Esc` goes back one step, and from the search it closes the add. `q` or `[×]`
closes the add from any step after the search.

To add a package of another ecosystem, see [Add, remove, and inspect packages
in another ecosystem](#add-remove-and-inspect-packages-in-another-ecosystem).

In the project list, use `Space` to toggle a project, `a` to toggle all, and
`Enter` to go on. A project that has the package is marked `declares Serilog`.
When only one project can take the package, Guget skips the list.

`/` also takes a package the project already has, for another place in the same
project, as `guget add --kind` does. In an npm project it moves the package to
the section you choose and reports `✓ Moved zod to dependencies (1 file); r
restores`. Cargo, `pyproject.toml`, and Gradle projects keep the first
declaration and get a second one. Where `guget add` refuses, such as in a .NET
project, a POM, or a yarn 1 project, nothing is written and the status gives its
reason: `Not added: App.csproj: already references Serilog`. The section list
marks the section that has the package. When the project has one place for
packages, `/` says `Serilog is in project` before it asks for a version.

Search follows the [NuGet sources](sources.md#how-guget-finds-configuration)
of the selected project. From All Projects it offers what any project's sources
have, so an add can still leave one destination: `1 not added: App.csproj may
not use source nuget.org for Serilog 4.0.0; see its NuGet configuration`, or
`1 not added: App.csproj: Serilog 4.0.0 is not published in the registries
App.csproj uses`. The others get the package, as with `guget add`. Choose a
version from a source that project lists, or change its NuGet configuration.

Each source's results show as soon as it answers, so a slow private feed
does not hold back nuget.org's. While other sources are still searching, the
last row names them: `Still searching corp...`. Their results join the list
as they arrive, and the selected result stays selected. Typing a new query
stops the sources still searching the old one.

A Go search's versions come from pkg.go.dev. When it answered and `GOPROXY`
starts with another proxy, the last row says so: `versions from pkg.go.dev, not GOPROXY (HOST)`. See
[search for a module](ecosystems/go.md#search-for-a-module).

An Azure DevOps feed with nuget.org as an upstream source shows what nuget.org
finds at once, with a spinner in place of each version. The feed then confirms
each package: the version shown is the newest one the feed serves, and a
package it does not have leaves the list. See [Azure DevOps
feeds](sources.md#azure-devops-feeds).

NuGet results show the newest stable version. Press `Ctrl+T` in the search
dialog to include prereleases; the title shows `+prerelease` while they are
included. They are included from the start when the
[update target](settings.md#update-target) is `compatible`.

## Remove a package

Select the project and package, then press `d`. Review the package name and
press `y`, or move to `Remove` with the arrow keys or `Tab` and press `Enter`.
`Cancel` starts focused, so `Enter` alone removes nothing; `Esc` cancels too.
On All Projects the question names the projects that lose the package, as
`from Shop.Api.csproj, Shop.Api.Tests.csproj`, or counts them when the names
do not fit. Restore the project afterward.

Removing a reference does not automatically remove its shared central version.
With a project selected, Guget refuses to remove a reference that the project
inherits from a props file. Select All Projects or the props file to remove it
there.

With a shared props file selected, `d` removes a `PackageReference` or
`GlobalPackageReference` that file holds. It refuses, before asking, a row the
file only versions (`▲ Not removed: Directory.Packages.props only sets Polly's
version; remove its reference from a project`).

When Guget refuses or fails to save a change, the status line starts with
`▲ Save failed`, `▲ Not added`, `▲ Not updated`, or `▲ Not removed` and gives
the reason. If the
line is cut short, it says `(l for logs)`: press `l` to read the whole message,
which wraps in the log panel.

A status line too long for the row is cut in its middle, marked with `…`, so
it keeps what to do next: the key that restores after an edit (`; r restores`),
the file to edit, and `l for logs`.

## Global, private-asset, and download-only packages

A package from a [`GlobalPackageReference`](project-support.md#global-package-references)
appears in every project that imports its file. The detail panel shows
`Global reference` for it, and All Projects marks each project's version
`global`. Updating it changes the shared file for all of those projects.
Removing it from one project is refused, because the reference is not that
project's own. `d` on All Projects removes it from the shared file.

For a reference with `PrivateAssets`, the detail panel shows `Private assets`
and the value.

`PackageDownload` items are not shown. They are restore-only, exact-version
downloads rather than dependencies, and Guget does not edit them. List them
with [`guget list`](cli.md), where they have `download: true`.

## Restore and reload

| Key | Action |
| --- | --- |
| `r` | Restore the selected project; All Projects or a shared props selection does what `R` does. |
| `R` | Restore all discovered projects. |
| `Ctrl+R` | Reload project declarations from disk. |

In a workspace with other ecosystems, `r` and `R` restore their projects too,
with each package manager's own install, such as `npm install` or `uv sync`.
See [restore other ecosystems](#restore-other-ecosystems).

A restore also covers every project that your unrestored package edits affect:
projects that read an edited shared file such as `Directory.Packages.props`,
and projects that reference those. The status line shows how many ran, for
example `✓ Restored 3 projects (2 affected by package edits)`. With other
ecosystems, `R` adds up what both halves restored and names a project it has
no restore for, as `✓ Restored 5 projects in 2s · requirements.txt has no
restore`. A lockfile in
locked mode that an edit invalidated is regenerated, and the status line counts
it. An edit stays pending until a restore that covers it succeeds, so pressing
`r` again after a failure retries the same projects.

Guget watches project files, loaded imports, and source configuration, including
loaded files outside the opened directory. A change Guget saved itself, and a
lockfile a command Guget ran wrote, does not cause a reload. Use `Ctrl+R` to
request a fresh scan. Only `Ctrl+R` ends with `✓ reloaded from disk`; a reload
that follows Guget's own change keeps that change's result on the status line,
and a reload after an outside change says `reloaded after 1 disk change`
unless the status line shows an error, or something it showed in the last 5
seconds, such as the answer to a key.

After an update, add, or remove that a restore has to follow, the status line
ends with `; r restores`, and the right of the status row keeps a reminder,
`1 edited file not restored · r`, until a restore that covers the edit
succeeds. A lockfile Guget leaves to the restore counts too: `1 edited file not
restored, 1 lockfile behind · r`. When the edited file feeds
other projects too, such as a shared `Directory.Packages.props` with one
project selected, both say `R`, which restores them all. So does the reminder
when an edit of another project waits. Guget cannot restore a project that uses
`packages.config`, so its files do not count, and where every project uses it
the footer leaves `r/R` out. While the packages folder lacks a
package such a project lists, the row names it without a key: `App.csproj:
restore with nuget.exe or Visual Studio`. In a narrow window
the end of the status line says it instead. After that restore, press `Ctrl+R`.
A run that takes under a second states no time.
If a reload fails while a file is being saved, you can keep browsing the previous
view. Finish or repair the save, then reload successfully before making changes.
After a restore failure, open logs with `l` and inspect the message before retrying. See [restore troubleshooting](troubleshooting.md#restore-failed-after-an-edit).

### While a restore runs

A restore, including `libman restore`, runs while you keep browsing. The footer says which command runs on what, the step when there are
several, and, after 2 seconds, how long the command has run:

```text
⠋ 2/3 npm install · web/package.json · 12s · esc to stop · l for logs
```

After 10 seconds it adds the keys to stop the command and to read the log.
After 30 seconds it shows the time limit, and when the command has written
nothing for 30 seconds it says so. If Guget's own lookups for the project's
packages got no answer from a source, the line names that source, because the
command most likely waits for it too:

```text
⠋ npm install · web/package.json · 2m14s of 10m · no output for 2m14s · registry.npmjs.org has not answered guget either
```

The log records the same, and after 60 seconds of silence it adds that the
command is still running and when the time limit stops it. On a narrow
terminal the line drops the keys, then the limit, then shortens the command
and the source note, then shortens the file's path to its name and drops
it, keeping the command. While the command is silent it always keeps
`esc stop`, ahead of any other result on the line. Otherwise the answer to
a key you press meanwhile outranks the rest: at 71 columns the line reads
`⠋ r: the restore is already running; esc stops it`, without the command
or `+1 more running`. When `R` starts
both a .NET restore and other ecosystems' restores, the footer shows each in
turn for 2 seconds, with `+1 more running: npm install`, which names the other
command when the row has room. When one of them ends first, its result
joins the line, for example `✗ dotnet restore failed (1 of 2)` or
`✓ restored 3 projects`.

When the last command ends, the status line has one summary of everything
`R` ran:

```text
✓ Restored 5 projects in 14s
✗ Restore failed: Api.Tests.csproj · 2 of 3 restores failed (web, app) · restored 2 projects · l for logs
✗ Restore timed out after 20s (tool-timeout setting): web · restored 2 projects · l for logs
```

A failure leads the summary, before what worked, and a command that ran out
of time names the setting that limits it. The projects each half restored
add up to one count after the failures, the projects a failed half did
restore and a half that names its one project included, and a
summary too long for the row is cut before its time, which stays. A failed restore names up to three
projects. Each project whose restore or
lockfile update failed is marked `✗ restore failed` or `✗ lockfile update
failed` in the Projects panel until a later one succeeds.

While a command runs, the status row is its running line, so other messages
show on that line for 3 seconds after the command's own text: a refusal, or
`R: the restore is already running; esc stops it` when you press `R` again,
or `r: …` for `r`. The newest answer comes first: a change queued after a
refusal shows `queued: Newtonsoft.Json` there, so a narrow row keeps it. While either half of `R` runs, a second `R` starts nothing, not even
the half that has ended.

Press `Esc` to stop every command that runs, and the processes it started,
and to clear queued changes. On Linux and macOS a process that left the
command's process group, as a daemon does, keeps running; on Windows the
command's job object ends every process it started. The status line then names
every command that was stopped, for example
`■ Stopped npm install (web/package.json) after 12s; 1 of 3 done`, in
yellow, neither a success nor a failure, then
the queued changes it dropped, `· 1 queued change dropped (Newtonsoft.Json)`,
and any failure or timeout from the same run. A narrow status row shortens the
failures first, so the dropped changes stay in view. A process the command left
behind that keeps its output open does not hold up the stop or quitting. Guget
writes no files during a restore, so stopping leaves nothing half-written by
Guget; a tool may have written part of its own work, and Guget reloads the
workspace to show the files as they are. Edits waiting for a restore stay
pending, and so do the lockfile moves that wait for `r`. `q` and `Ctrl+C`
quit, which stops the commands too; `q` asks first while lockfile moves
wait (see [quit while moves wait](#quit-while-moves-wait)). `Esc` never
quits: with nothing running, it clears the status row. While a command runs,
the key row ends with `esc stop · q quit` from the first second, at every
width.

Each command has a time limit of 10 minutes, set by the `tool-timeout`
[setting](settings.md#keys). A command that passes it is stopped the same
way, the status line says, for example, `✗ Restoring web timed out after
10m (tool-timeout setting); l for logs`, and the log names the command, the
setting, and the command's last output. To allow longer, run
`guget config set tool-timeout 30m`. A command that fails adds the error line of its output, for example
`✗ Restoring app failed (failed to get regex as a dependency); l for
logs`. The commands get no input and no terminal, so a tool that asks a
question fails instead of waiting for an answer you cannot give. On Windows a
tool that asks on the console waits unseen instead: `Esc` stops it.

## Browse dependencies and release notes

Select a package and press `t` for its declared dependency tree. Press `T`
for the package graph: the selected project's resolved graph or, on All
Projects, every project's graph in one drawing. In one project's graph,
columns run from left to right, from the packages the project declares to
what they require, and each package appears once. On All Projects the
projects are the first column. A package at one version is one node, so the
lines into it show which projects use it, and the line under the drawing
says how many (`in 3 projects`). A project that another project references,
such as a NuGet `ProjectReference` or a Cargo path crate, is that project's
node. With projects of several ecosystems, each ecosystem is drawn in a band
of its own under a rule with its name, and the line under the drawing names
the cursor's ecosystem.

Guget always draws the whole graph. From the package list, the cursor is on
the selected package. From the Projects panel nothing is selected, and the
first arrow key or a click selects. What requires a package is on its left,
and what it requires on its right. The cursor's lines are heavy. On All Projects, a
project under the cursor also lights everything further on that it brings in,
with thin lines. The line under the drawing names the package and counts what
requires it and what it requires. A package that a
multi-targeting project resolves in only some of its target frameworks is
marked with them, such as `net8.0 only`. Names are drawn whole; pan to see
what is off the screen.

| Key | In the graph |
| --- | --- |
| `↑↓←→`, `hjkl` | Move to the next package; left and right follow the lines |
| `Shift`, `Ctrl` or `Alt`+arrows, `HJKL` | Pan the drawing without moving the cursor |
| `PgUp`, `PgDn`, `Home`, `End` | Pan a screen up or down, or to the left or right edge |
| `c` | Center the drawing on the cursor |
| `/` | Find a package by name; finding again goes on to the next match |
| `n`, `N` | Go to the next or previous vulnerable package, in the middle of the screen |
| `u` | Fix the vulnerable transitive package under the cursor |
| `Esc`, `q`, `[×]` | Close the graph |

With the mouse, drag to pan, the way a map pans. Click a package to select
it. The wheel scrolls up and down; `Shift`, `Ctrl` or `Alt`+wheel, or a sideways wheel, scrolls left and right.
Some terminals keep `Shift`+wheel for themselves.

The graph comes from the lockfile, or from a .NET project's last restore.
When that is missing or no longer fits the manifest, Guget resolves the graph
itself, keeping the versions that still fit, and marks it `approximate`: in the
title, or on All Projects in the line under the drawing when the cursor is on
the project. If it cannot, the old graph shows with what is out of date. A
graph that lacks packages Guget could not look up says so in the same place,
and All Projects counts such projects (`1 incomplete`). Go's graph is built
from `go.mod` files and Maven's from POM files. No tool runs. See [where a
package graph comes from](cli.md#where-a-package-graph-comes-from).

On All Projects, a project
whose graph cannot be read is drawn as `no graph`, and the line under the
drawing counts it (`2 unread`) and says why when the cursor is on it.

Once the graph shows, `T` checks the transitive packages for vulnerabilities
in the background, through each project's own registries, so a private
package is never named to a public service. Each vulnerable one is marked `▲`.
A vulnerable package that a project declares itself is marked too, from its
row in the package list. With the cursor on it, the line under the drawing says
which key there moves it: `u` when the row has an update, also when `u` asks
first because it moves a pin, `v` when only a version you pick is newer, or
`no newer version`. A range Guget cannot rewrite takes an edit by hand. With the cursor on a
transitive one, its severity, the path that brings it in, and its fix
plan show under the drawing, best first: a lockfile move, an update of the
package that requires it, the same past its range, then an override. On All
Projects, each project that has the package gets its own plan. One that
crosses a major version is labelled `major`. Each fix moves the package as little as fixes it: the lowest fixed
version in its minor, then major, version (`override System.Text.Json 8.0.0 →
8.0.5`), and a later major only when no other is fixed. The first fix the package manager can make is marked `← u fixes`, with the
command that does the same where it fits, such as `guget update
System.Text.Json --file src/Shop.Api/Shop.Api.csproj`. A fix
it cannot make says why. A fix that would change a version several
projects share, such as a central version in `Directory.Packages.props`,
names the update to make there instead: `update AutoMapper to 17.0.0 (major)
in Directory.Packages.props (u or v on its row)`. Planning the fixes reads the project files
and the restore, and runs no `dotnet`. See [fix a
vulnerable transitive package](cli.md#fix-a-vulnerable-transitive-package)
for what each ecosystem supports. `guget graph` draws the same graph on the
command line; see [draw the package graph](cli.md#draw-the-package-graph).

Press `u` to make the fix. It writes what `guget update PACKAGE` writes: in
one project's graph for that project, and on All Projects for every project of
the package's ecosystem. A package of the same name in another ecosystem is
left alone, as with `--ecosystem`. Guget plans the fix, then asks once and lists every change
with its file. A long list scrolls with `↑` and `↓`. `Cancel` has the focus,
and `Esc` goes back to the graph. A change marked `on r` waits for your next
`r`, because Guget cannot write that lockfile itself. After the write, the
graph is read again. A .NET project shows the fixed version once you restore
it. Where no fix can be made, `u` writes nothing and the status row says why.
A package that a project declares is updated from its row in the package list.

Press `n` for release notes. Use `1` for GitHub releases and `2` for NuSpec notes,
when available. Other ecosystems show GitHub releases of the repository their
registry names. `Tab` switches between the version list and note content. Use
arrow keys to navigate or scroll, and `Esc` to close.

Some sources or packages do not provide release notes, dependency metadata, or
publication dates. Version ages use the source's publication timestamps. When a
mirrored source and nuget.org report different dates, an age labeled
`nuget.org:` refers to nuget.org's date. That label does not establish that the private artifact
is identical to the public one. Missing or future dates are left blank.

## Use the mouse

Left-click a project or package row to select it. Click visible Add, Apply,
Update, Remove, or Cancel buttons to use them. Picker rows select or toggle their
items. Links open in the browser. The wheel navigates or scrolls the panel under
the pointer. Double-clicking is not a separate action.

Click Requested, Available, or Source in the package header to sort. Click the
bracketed sort mode to cycle modes, or its arrow to reverse direction. The
Requested and Available sorts use publication dates. In `--sort-by` and the
`sort` setting, these modes are named `requested` and `available`. `current`
is still accepted for `requested`.

To leave mouse input to the terminal for text selection and native link handling:

```bash
guget --project ./src --no-mouse
```

Your terminal may also support a mouse-bypass modifier such as Shift.

## Change the view

| Key | Action |
| --- | --- |
| `o` / `O` | Cycle package sort mode or reverse its direction. |
| `[` / `]` | Resize the focused panel or overlay. With the log panel focused, `]` makes it taller and `[` shorter. |
| `l` | Show the log panel, then the log full screen, then hide it. `Esc` returns from full screen to the panel. Hiding it gives the focus back to the panel that had it before. |
| `s` | Show configured sources. |
| `?` | Show keyboard help. |
| `Ctrl+X` | Dismiss the Guget update notice for this release. |
| `Esc` | Stop every running command or version check, and clear queued changes. With nothing running, leave the full-screen log, or go back from a focused package detail to the package list, else clear the status row. Closes an overlay; use `Esc` in search. `Esc` never quits. |
| `q` / `Ctrl+C` | Quit, stopping any running command. While queued changes wait for the running command, or lockfile moves wait for `r`, `q` asks first; see [quit while moves wait](#quit-while-moves-wait). `q` also closes most overlays; `Ctrl+C` quits at once from any screen. |

Below 20 terminal rows, the log panel does not fit beside the package panels,
so the first `l` shows the log full screen and the second, or `Esc`, hides it.
Use the arrow keys to scroll.

### Logs

The log panel is the session's history: what you did, what Guget ran, what
did not work, and what is still running. Each entry starts with the time of
day.

A key that runs commands, such as `R` or `r`, is one entry: the time it started, the key, what it does, how long
it took, and how it ended. The commands it ran are listed under it, each with
its folder, duration and outcome, and a command that failed shows its last
lines of output, up to 40, under it. Paths inside the workspace are written
relative to it. `T` is one entry too, `T  dependency graph Shop.Api.csproj`,
with the commands it ran under it and what it found.

```text
22:38:24  R      restore all                                    14s  ✗
   ✓ dotnet restore src/Shop.Api/Shop.Api.csproj                 5s
   ✗ dotnet restore tests/Shop.Api.Tests/Shop.Api.Tests.csproj   2s  exit 1
       tests/Shop.Api.Tests/Shop.Api.Tests.csproj : error NU1605: Detected package downgrade: ...
   ✗ Restore failed for 1 of 2 projects
   ✗ npm install   src/client   3s  exit 1
       npm error code EPERM
   ✗ Restoring client failed
22:38:39  INFO   reloaded (projects restored): 6 projects, 30 packages
```

`✓` succeeded, `✗` failed, `■` was stopped with `Esc`, `⏱` passed the
[time limit](#while-a-restore-runs), and `…` is still running. While a command
runs, the panel pins a line for it above the history with how long it has
run, its folder, and, after 5 seconds without output, how long it has been
silent:

```text
RUNNING  22s  npm install   (src/client)   no output for 22s
```

Every other entry has a level: `ERROR` for a failure, `WARN` for a request
Guget refused or a package it could not check, and `INFO` for the rest. Only
the level and the outcome marks are coloured. A reload is one line that counts
the projects and packages of every ecosystem and says why it happened. The
reload a `Ctrl+U` run causes, and those up to 5 seconds after
it, are one line, `reloaded (ctrl+u changes)`, with a count. When a
package source cannot answer, one `ERROR` line names the source, how many
packages it could not check, and why, also when another source answered for
them; it is not repeated until the source answers again or you press `Ctrl+R`.
Missing vulnerability data is a `WARN` line.

A message repeated right after itself, such as the refusal of a held key, is
one entry that ends with how many times it was logged, for example `(x26)`,
and has the time of the last one. When a warning or an error was logged while
the panel was hidden, `l` opens it at the newest one; otherwise it opens at
the end.

The panel keeps these entries whatever the `verbosity`
[setting](settings.md). Set `verbosity` to `debug` to also see each line of a
command's output as it arrives and the steps of each workspace scan, or to
`trace` for more detail. `--log-file` gets the same history as plain text,
plus the `debug` and `trace` entries the setting asks for. The file is
written as things happen: a line when an action starts and when each of its
commands starts, then the whole action, stamped with the time it ended. A
guget that is killed mid-action leaves a record of what it was running. Credentials are
hidden in every entry.

Start with a theme or sort preference:

```bash
guget --project ./src --theme dracula
guget --project ./src --sort-by available:desc
guget --project ./src --no-color
```

Available themes include `auto`, `auto-light`, `auto-dark`, `dracula`,
`catppuccin-mocha`, `catppuccin-macchiato`, `catppuccin-frappe`,
`catppuccin-latte`, `nord`, `tokyo-night`, `everforest`, `gruvbox`, and
`karchy`.

The `auto` theme asks the terminal for its background color when Guget starts
and picks light or dark colors for it. For a terminal that does not answer, it
uses `COLORFGBG` when that is set, and dark otherwise. Select
`--theme auto-light` if a light terminal still gets the dark colors.

The `karchy` theme uses the colors of the theme applied by
[karchy](https://github.com/nulifyer/karchy), light or dark. Guget reads them
when it starts, so restart it after you switch themes. On a computer without
karchy, it uses the colors of karchy's `nulifyer` theme.

Guget does not paint a background, so pick the theme that matches your
terminal's. Where a theme's color would be too faint to read on that
background, Guget makes it lighter or darker until it can be read.

To keep a theme, sort order, or other preference without passing flags, save
it in your [settings file](settings.md), for example with
`guget config set theme dracula`. The help overlay's Settings section shows
the active update target and the `guget config` and `GUGET_<KEY>` ways to
change a setting.

## Read package status

| Marker | Meaning |
| --- | --- |
| `⠋` (spinner) | Metadata is loading, or the package's update is being saved. |
| `✗` | Metadata lookup failed, or the projects that share the package's version, such as through `Directory.Packages.props`, use NuGet sources with no version of it in common. The detail panel shows the error under `✗ lookup failed`, such as `no version is available from the sources of every project that references it`. |
| `▲` | A known vulnerability is reported for an installed version. |
| `~` | The source marks an installed version deprecated. |
| `!` | No update is available, and the source lists an installed version without support for a target framework of its project. The detail panel says `not usable by` and the framework, and `v` marks the versions that are usable. |
| `?` | No source lists the version in use, and every version it lists is older, as for a mistyped `99.0.0`. The detail panel shows `? 99.0.0 not listed`, and `u` on it says `Polly 99.0.0 is not listed by any source; v picks a version`. It also shows `?` when no source lists a version of the package, or only unlisted ones: the detail panel shows `? no source lists a version`, and `u` says `no source lists a version of Polly`. An All Projects row whose projects' sources share no version shows what the projects' own rows show, so it is `?` when one of them is, and the reason names that project: `one: no source lists a version of Polly`. A package that looks current also shows `?` when [one of its sources did not answer](#when-one-source-does-not-answer). |
| `↑` | An update to the update target is available. |
| `⇑` | A newer stable version is beyond the update target (`u`); `v` can pick it. For NuGet it is one some target framework cannot use; for npm or Cargo it is a newer major outside the requested range. In every ecosystem it can be one past a pinned range, which `u` stays inside. For NuGet it can also be one past the upper limit another installed package sets on it, such as AutoFixture.AutoNSubstitute 4.18.1 allowing NSubstitute below 6.0.0; `u` stops below the limit and the detail panel names the limit, as in `! AutoFixture.AutoNSubstitute 4.18.1 allows NSubstitute < 6.0.0`. It can also be one that a project sharing the version keeps `u` from, because its sources lack it. The detail panel then says `stays in one.csproj, not 2.0.0: it shares its version with two.csproj`. The row starts as `✓` and changes once Guget has checked it in the background. |
| `✓` | No update is available under the update target. A newer version that a framework cannot use does not count; Available shows it in parentheses and the detail panel says what cannot use it. |

A row shows one marker. The first that applies wins, in this order: `.`, `▲`,
`✗`, `↑` or `⇑`, `~`, `!`, `?`, `✓`. So a deprecated package with an update shows
`↑`.

The help overlay (`?`) gives each key a one-line answer, with its notes
indented beneath. It repeats these markers and the Available convention under
**Package list**. In a workspace with projects outside NuGet, **Update rules**
lists what `u` writes: ranges, pinned ranges, Go majors, and LibMan
libraries with no version. When the help is longer than the overlay, its last
line says which lines show, such as `lines 1–34 of 150, pgdn for more`.

The legacy Windows console (conhost, outside Windows Terminal and terminals
that set `TERM_PROGRAM`) uses Consolas or Lucida Console, which lack some of
these glyphs. There guget draws `»` for `⇑`, `•` for the project bullet `◦`,
`◊` for the All Projects marker `◈`, `→` after a link instead of `↗`, `>` for
the selected row of a picker, `> Cancel <` for the focused button, and `°`
for a command that ran out of time (`⏱`) in the log, since `!` marks an
installed version that is not usable. The
help overlay shows the glyphs the terminal draws.

`▲` and the vulnerabilities in the detail panel follow NuGet audit, as
restore reports them: each project's `NuGetAudit`, `NuGetAuditLevel`, and
`NuGetAuditSuppress` apply, and the vulnerability data of the audit sources
adds to the package metadata. In All Projects a vulnerability counts when any
project referencing the package reports it. See
[vulnerability sources](sources.md#vulnerability-sources). The audit data can
arrive a moment after a package's versions.

Missing vulnerability metadata does not establish that a package is safe.
Review the package detail and your restore/audit results when assessing an update.

### While package data loads

The status row shows how many packages have their data and which sources
have not answered yet:

```text
⠹ loading package data 7/30 · waiting for registry.npmjs.org, crates.io · 45s
```

Each ecosystem's sources have 30 seconds to answer. Each answer restarts the
30 seconds; when none comes, Guget stops waiting, and those packages show `✗`
with `no answer within 30s`. NuGet's own limit of 15 seconds a request still
applies inside that time. When the load ends with packages Guget could not
check, the status line says why and what to do:

```text
✗ 30 of 30 packages could not be checked: no answer (registry.npmjs.org, crates.io); ctrl+r retries · l for logs
```

When an action's result came in while the load ran, the load's failure
joins it, `✓ Updated 9 packages; r restores · 6 of 17 packages not
checked; ctrl+r retries · l for logs`. To fit, the result loses its
asides first, then the count says `6 not checked`, and only then is the
result cut, after a whole word; both ways forward stay.

A reload keeps the package data of each ecosystem whose projects did not
change: the same files, dependencies, and sources. Lookups still running for
those projects go on, so stopping a command with `Esc`, or a restore that
changed nothing, does not start the wait again: the
`loading package data` count and time go on from where they were. A project
whose files changed is looked up again. `Ctrl+R` always asks every source
again, including the ones that failed.

When the load ends, Guget reads what the new versions of NuGet packages need.
This has no line of its own on the status row. It takes at most 8 of the 24
requests Guget makes to a source at once, so that your own actions do not wait
for it, and a reload ends it.

The log has one line for each source with the number of its packages that
failed and the first error. `u` on such a package says the same, for
example `✗ Cannot update C: api.nuget.org did not answer; ctrl+r retries · l
for logs`, and the detail panel shows it under `✗ lookup failed` in the same
words.

### When one source does not answer

A NuGet package can have several configured sources. When one fails and
another answers, Guget shows the versions it got, but a newer one may be
missing. The status row says so when the load ends:

```text
✗ corp did not answer: 12 packages may lack newer versions; ctrl+r retries · l for logs
```

Each of those packages shows `? corp did not answer` in the detail panel and
in the version picker, and `?` instead of `✓` in the list. The name is the
source's key in `NuGet.Config`. A source that answered with an error, such as
a refused sign-in, shows as `corp failed` with the reason.

`u` and `U` ask before they update such a package, with `Cancel` focused,
and `Ctrl+U` leaves it alone. `v` writes the version you
pick. `Ctrl+R` asks every source again.

When the source failed only for a project outside the update that shares the
version, `u` updates without asking, and the status names the source: `▲
Updated a to 2.0.0; corp did not answer; newer versions may be missing`.

[Package Source Mapping](sources.md#restrict-packages-to-sources) keeps a
source that is down from affecting packages it does not serve.

## Other ecosystems

Guget lists the projects of these ecosystems beside the .NET ones. The
[`ecosystems` setting](settings.md#ecosystems) turns them off, or chooses
some of them:

| Ecosystem | Files Guget reads | Tools |
| --- | --- | --- |
| npm | `package.json`, `pnpm-workspace.yaml`, and the lockfiles `package-lock.json`, `npm-shrinkwrap.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`, `bun.lockb`, and `deno.lock` | npm, pnpm, yarn, bun, deno |
| LibMan | `libman.json`, and client libraries copied into a .NET project's `wwwroot/lib` | libman |
| Go | `go.mod`, `go.work`, and `go.sum` | go |
| Cargo | `Cargo.toml` and `Cargo.lock` | cargo |
| Python | `pyproject.toml`, `requirements*.txt`, `*requirements.txt`, `requirements*.in`, and the lockfiles `uv.lock`, `poetry.lock`, `pdm.lock`, and pip-compile output | uv, Poetry, PDM, pip-tools, pip |
| Maven/Gradle | `pom.xml`, `build.gradle`, `build.gradle.kts`, `settings.gradle`, `settings.gradle.kts`, `libs.versions.toml`, `gradle.properties`, and `gradle.lockfile` | maven, gradle |

Guget parses these files and asks the registries over HTTP. It does not run a
package manager to read a workspace or to make an edit; it runs one only
when you [restore](#restore-other-ecosystems). It watches the files it read, so an edit made elsewhere reloads the
view; an install's own `node_modules` or virtual environment does not.

From `pyproject.toml`, Guget reads `[project]` dependencies and
optional dependencies, `[dependency-groups]`, `[build-system]` requirements,
`[tool.uv]` dev dependencies, and `[tool.poetry]` dependencies and groups. A
Hatch project, or any other whose dependencies sit in `[project]`, is listed
with the tool `pip` unless a `uv.lock`, `poetry.lock`, or `pdm.lock` sits
beside it.

Libraries copied into `wwwroot/lib` of a .NET project without a `libman.json`
appear as vendored LibMan libraries. Almost every ASP.NET project has them, so
Guget shows them only when the workspace already has projects of an ecosystem
other than NuGet. Their version comes from the library files.

### Projects and sections

When the workspace has more than one ecosystem, the Projects panel groups
projects by ecosystem in this order: NuGet, npm, LibMan, Go, Cargo, Python,
Maven/Gradle. A rule names each ecosystem and counts its projects. A
workspace root, such as an npm or pnpm workspace, a Cargo or uv workspace, a
`go.work`, a Gradle build, or a Maven aggregator POM, is followed by its
members, drawn as a tree. A project's second line shows its tool and number of
packages, such as `npm · 10 packages`. A .NET project shows its target
frameworks instead of the tool, such as `net8.0 · 7 packages`; when the panel is
too narrow, the count shortens to `net8.0 · 7` and then goes. A member shows its
folder instead of the tool when the folder differs from its name. A LibMan
project counts its packages and vendored libraries, such as `3 packages · 2
vendored`.
A project whose lockfile no longer fits its manifest adds `lockfile behind`;
`r` brings it up to date.

With All Projects selected, the package list has one section per ecosystem.
When more than one ecosystem has rows, each section starts with a rule that
shows its row count and how many rows show `▲`, `✗`, `~`, `⇑`, and `↑`. The
sort order applies within each section. All Projects merges identical
declarations: the same package, range, installed version, and
source in several projects is one row, and the detail panel lists the
projects. Select a project to see only its dependencies.

### Show one ecosystem

| Key | Action |
| --- | --- |
| `e` | Show only the next ecosystem. |
| `E` | Show only the previous ecosystem. |

The keys cycle through all ecosystems and each one the workspace has, and
filter both lists. All Projects stays in the list. The right end of the status
row shows the choice, for example `e/E show  all  [npm]  Go`. When the status
needs the room, it shortens to `e/E ‹npm› 2/4`. The Projects panel title also
shows a filter in effect, such as `Projects [npm]`. In a workspace with one
ecosystem, the keys do nothing and the strip is hidden.

### Read the package list

The Package column shows a tag after the name of a dependency that is not an
ordinary runtime dependency. The Requested column shows the declared range.
When the version comes from a shared entry, it shows that entry's value and a
tag. A vendored library shows the version found in its files, or `?`.
When a requirement written as a bare version, such as Cargo's `1.5.4`, or a
range, such as npm's `^5.3.3`, is installed at a newer version than it names,
the column shows both: `1.5.4 → 1.13.2`, `^5.3.3 → 5.9.3`. A narrow column
cuts the request and keeps the installed version: `1.0.1… → 1.0.229`.

| Tag | Column | Meaning |
| --- | --- | --- |
| `dev` | Package | Development and tests only. |
| `peer` | Package | Expected from the consumer (npm peer dependencies). |
| `opt` | Package | Optional, or a Python extra. |
| `build` | Package | Build tooling or a plugin. |
| `only` | Package | Compile time only, such as Gradle `compileOnly` or Maven `provided`. |
| `ind` | Package | Listed for another dependency (Go `// indirect`). |
| `bom` | Package | A BOM or platform that aligns other versions. |
| `mgd` | Package | Sets the version others use, such as `dependencyManagement` or `[workspace.dependencies]`. |
| `par` | Package | The parent POM. |
| `cat` | Requested | From a version catalog: a pnpm, yarn, or bun catalog, or a Gradle version catalog. |
| `prop` | Requested | From a Maven property, `gradle.properties`, or a build-script variable. |
| `ws` | Requested | Inherited from the workspace, such as Cargo's `workspace = true`. |
| `ovr` | Requested | Set by an npm override or a yarn resolution. |
| `ro` | Requested | Read-only: Guget cannot edit this version. |
| `lock` | Package | The lockfile is behind the requested version, or a lockfile move waits for `r`. The row describes the requested version; `r` restores, which updates the lockfile. Shown in yellow, after any other Package tag. |

The Available column shows the version `u` writes, the newest the project and
its other packages can use, yellow when it is newer than the installed version.
When the latest stable version is newer still, because the project's platform cannot use it, it
follows in parentheses: `18.3.1 (19.3.1)` means `u` goes to 18.3.1 and the
latest stable version is 19.3.1, which needs a newer Node.js than the project's
`engines.node`. Once 18.3.1 is installed, Requested shows `^18.2.0 → 18.3.1`
and Available only `(19.3.1)`. `-` means no version qualifies.

The Source column shows a short name for a public registry, such as `npmjs`,
`goproxy`, `crates.io`, `pypi`, `central`, `google`, or `gradle`, and the host
for any other registry. It shows `-` for a dependency with no registry, such
as a link to another project or a path or git dependency, and `vendored` for
a copied library. A LibMan library shows its provider: `cdnjs`, `jsdelivr`,
`unpkg`, or the provider name.

Rows of other ecosystems use these markers. A row shows the first that
applies, in this order:

| Marker | Meaning |
| --- | --- |
| `⠋` (spinner) | Package data is loading. |
| `▲` | A known vulnerability affects the installed version. An informational advisory, such as an unmaintained crate, does not set it. |
| `✗` | The registry could not answer for the package. The detail panel shows the error. |
| `⇑` | A newer version exists that the project's platform cannot use, that another installed package or a project sharing the version keeps `u` below, or, for Go, a newer major version. `v` can pick it. On a [read-only row](#read-only-rows), no key writes it. |
| `↑` | A newer version the project can use exists. `u` writes it. |
| `~` | The installed version is deprecated, yanked, or retracted. |
| `!` | No update is available, and the project's platform, such as its `rust-version` or Python version, cannot use the installed version. The detail panel says so. npm only warns about `engines.node`, so an npm row does not get `!`. |
| `?` | Nothing says whether the row is current: a vendored library whose files name no version, or whose folder names no npm package, a version in use that no source lists while every listed version is older, or a package no source lists a version of. The detail panel shows `not checked`, `not listed`, or `no source lists a version`. |
| `-` | Nothing to compare: a link to another project in the workspace, or a declaration without its own version, such as one a BOM manages. |
| `✓` | Up to date. |

The installed version comes from the lockfile. When the range asks for a
newer version than the lockfile has, as after `u` or an edit made outside
Guget, the row follows the manifest, as a NuGet row does before a restore.
Its marker, its place in the list, and its vulnerabilities are those of the
requested version, which the next restore installs. The package name is
followed by the yellow `lock` tag until `r` restores the project, which
updates the lockfile.

The detail panel's files show the range beside the manifest and the installed
version beside the lockfile, as in `package-lock.json  4.0.5 behind  then r`.
When that installed version has known vulnerabilities, the panel says how many
it has until the lockfile is updated. An update inside the declared range that
waits for `r` shows `on r`; see
[lockfiles follow a restore](#lockfiles-follow-a-restore).

### Read-only rows

Guget cannot edit some declarations. Their names are dim, the Requested
column shows `ro`, and the detail panel shows the reason. A newer version shows
as `⇑` with the version in parentheses, as no key writes it. An All Projects
row is read-only when every declaration in it is.
Examples are an npm `workspace:` link; a git, file, or URL dependency; a
range with no single version to rewrite, such as `>=4.17.0 || ^3.0.0`; a Cargo path
dependency; a Go module replaced with `replace`; a Gradle plugin applied from
the build classpath; and a vendored library. `u` and `v` on such a row report `▲ Not updated:` or `▲ No version picker:`, the reason, and the way
forward, for example `▲ Not updated: read-only, "github:stevemao/left-pad"
does not name a registry version; edit src/client/package.json to change it`.
`t` and `n` still work, since they only read.

A LibMan library copied into `wwwroot/lib`, or one `libman.json` names with
no version, is the exception: `u` checks its files against cdnjs, jsDelivr,
and unpkg, then asks, with Cancel selected, before it adds the library to
`libman.json` as it is. `v` does the same at the version you pick. It works
on one row at a time: `Ctrl+U` and `U` skip these rows. See
[bring a copied library under LibMan](ecosystems/libman.md#bring-a-copied-library-under-libman).

`d` removes a read-only declaration when deleting its line needs no version:
an npm, Cargo, or Python git, path, or URL dependency, or a range. For the
others, such as a workspace link, a replaced Go module, or a vendored library,
`d` reports `▲ Not removed:` and the reason.

### Update a package in another ecosystem

| Key | Scope and version |
| --- | --- |
| `u` | The newest version the project can use, for the selected project, past the range and across major versions if need be. From All Projects, for every project in the row. Under the `stable` [update target](settings.md#other-ecosystems), the latest stable version. |
| `U` | The same, for every declaration of the package in that ecosystem, in every project and every section, such as `dependencies` and `devDependencies`. |
| `Ctrl+U` | Every outdated package shown, as `u`, after one question. See [update every package shown](#update-every-package-shown). |

What the project can use follows the ecosystem's own check: npm compares a
version's `engines.node` with the project's, Cargo its `rust-version`, Python
its `Requires-Python` with the project's oldest Python, Go the module's `go`
line with the project's, and Maven and Gradle the Java release the artifact was
built for with the project's. `u`
rewrites the range in its own style: `^4.18.0` becomes `^5.3.0`, `>=2.0`
becomes `>=3.1.0`, and an exact version stays exact. For npm, `u` stops at
the `latest` dist-tag. A pinned range, such as
`~4.1.0`, `18.x`, `~=1.4`, or `>=2.0,<3`, holds `u` inside it: `~4.1.0`
becomes `~4.1.2`, and going past it asks first, as for an exact pin (see
[Update a package](#update-a-package)). A pip constraints file (`-c`) still
limits `u`, since pip refuses any version it rules out. When Guget cannot
rewrite a range for the new version, such as Python's `>=2.0,<3` for 3.1,
the key refuses and says to edit the range by hand; `v` picks a version that
fits. A Go module stays on its major version, since a newer major is another
module path.

When the only newer version is one the project cannot use, `u` writes nothing
and points to `v`, for example `Nothing newer for react; v shows the versions
this project can use`. The detail panel then marks the latest stable version
with what cannot use it, as in `! not net6.0`, and its files show no change.
`v` still writes that version when you pick it, and the status line then says
what cannot use it, for example `▲ Updated Microsoft.EntityFrameworkCore to
11.0.1 (1 file); net6.0 cannot use 11.0.1`.

After an update the cursor keeps its row, as it does for a NuGet package. When
the updated package moves down a list sorted by status, the next package comes
under the cursor.

Each declaration moves to its own target. `U` never writes one project's
target into another project, and it skips a declaration already at or past
its target, so it never lowers a version. The status line counts
those as `already newer`.

A version that comes from a shared entry, such as a catalog, a property, or
`[workspace.dependencies]`, is changed in that entry. That moves every
declaration that uses it. The detail panel names the
file and entry, and how many declarations share it, as in `3 uses`.

Guget leaves out versions the package manager would refuse:

- npm: versions younger than the minimum release age (npm
  `min-release-age`, pnpm and bun `minimumReleaseAge`, yarn
  `npmMinimalAgeGate`), unless the package is exempt.
- Go: retracted versions and versions in an `exclude` directive. A newer
  major version published under a new module path, such as `/v3`, appears
  under **New major version** but is never offered, because moving to it
  changes imports.

When the version `u` takes is inside the declared range and the project's
lockfile records the package, the update is the package manager's own
one-package move in the lockfile, and the manifest stays as it is. Guget
writes that move into the lockfile itself. When it leaves the lockfile to
the package manager, `u` writes nothing: the move waits for the
project's next restore, and `r` makes it (see
[lockfiles follow a restore](#lockfiles-follow-a-restore)). The move `r`
makes then:

| Lockfile | Move |
| --- | --- |
| `Cargo.lock` | `cargo update -p NAME@INSTALLED --precise VERSION`, one per crate, before the restore |
| `uv.lock` | Part of the restore: `uv sync --upgrade-package NAME==VERSION` |
| `poetry.lock` | `poetry update NAME --lock`, one run for every waiting package, before the restore |
| `pdm.lock` | `pdm update NAME --no-sync`, for a package in the default group, one run for every waiting package, before the restore |
| `package-lock.json` | Part of the restore: `npm update NAME --no-save --no-audit --no-fund` in place of `npm install` |

npm, Poetry, and PDM take no version: they move the package to the newest
version the range allows (npm stops at the `latest` dist-tag and passes over
deprecated versions). Guget waits for such a move only when that is the
version you chose, as the last status check saw it, and edits the manifest
otherwise.

A version you pick with `v` goes into the declaration too, in every ecosystem:
picking 0.4.25 for `log = "0.4.20"` writes `log = "0.4.25"`. Only the lockfile
moves when the declaration says the version already.

Otherwise, and for pnpm, Yarn, Bun, Go, Maven, Gradle, LibMan, and pip-tools,
Guget edits the manifest, or the file holding the shared entry, and the
lockfile, and runs nothing. The status line says which key restores, for
example `✓ Updated alpha to 2.0.0 (2 files); r restores`. A `u` pressed while a
restore of the project runs, `libman restore` included, waits in the
[queue](#queued-changes).

An exact pin, such as Cargo's `=1.2.3` or Python's `===1.2.3`, moves only after
you confirm, as a NuGet pin does: `u`, `U`, and `v` ask first, from the pin's
project and from All Projects, naming every project whose pin would move. The
moved declaration stays a pin. A pin does not limit `u`: it moves to the newest
version the project can use. `Ctrl+U` leaves pins alone.

An npm exact version, such as `1.2.3`, is not a pin. npm has no pin syntax of
its own, and writes an exact version for every package under `save-exact`, so
`u` and `Ctrl+U` move it without asking, and it stays exact:
`"react": "18.2.0"` becomes `"react": "19.3.1"`. Python's `==1.2.3` is not a
pin either: `pip freeze` and the lockfile tools' exports write it for every
package. It moves the same way, `requests==2.28.0` becoming
`requests==2.34.2`.

### Add, remove, and inspect packages in another ecosystem

The keys that work on NuGet packages work the same way on other ecosystems'
projects and rows. Each asks the registries that the selected project's own
configuration names, such as `.npmrc`, `GOPROXY`, or Cargo's configuration,
with the same [privacy rule](#vulnerabilities-and-privacy) as the status
checks. When an ecosystem cannot do something, the status line says why.
For example, PyPI has no search service, so `/` looks up the exact name you
type. In npm, the package whose name is exactly what you typed comes first in
the results.

`/` searches while you type, after a pause of half a second, so part of a name
can reach the search service of the project's registries. For a private Maven
artifact in a build that also uses Maven Central, paste the whole
`group:artifact`: a query with a colon goes to no search service.

| Key | On another ecosystem's project or row |
| --- | --- |
| `/` | Searches the selected project's registries. Choose a result, the projects when you start from All Projects, a version, and the section when the project has more than one (`dependencies` or `devDependencies`, for example). Guget writes the declaration the way the package manager would and reports `✓ Added left-pad 1.3.0 (2 files); r restores`. A package the project has in another section [moves or is declared twice](#add-a-package), by ecosystem. |
| `v` | Lists the versions the registry publishes, newest first, with `pre` for prereleases, `~` for deprecated, yanked, retracted, or unlisted versions and Go's `+incompatible` ones that `go get` passes over (the legend says which the list has), `current` for the installed one, and the publication age. `Enter` or `u` writes the chosen version into the selected project's declarations, in every section, `U` into every declaration of the package in that ecosystem. The range keeps its style: `^18.2.0` becomes `^19.0.0`. |
| `d` | Asks for confirmation, then deletes the selected row's declaration from the selected project, leaving its other sections, or from every project of that ecosystem in All Projects. Shared entries, such as a catalog entry or a version property, stay while other declarations use them. |
| `t` | Shows what the installed version declares, grouped by section, with conditions such as markers or targets. |
| `T` | Draws the package graph: the selected project's, or on All Projects every project's, with the projects as the first column. `u` there fixes the vulnerable transitive package under the cursor. A project without a current lockfile or restore gets the graph Guget resolves itself, marked `approximate`. A line that would close a cycle is not drawn; the packages on it are marked `↺`. See [browse dependencies](#browse-dependencies-and-release-notes) for its keys. |
| `n` | Shows the GitHub releases of the package's repository. A package whose repository is not on GitHub reports where its repository or registry page is instead. |
| `s` | Lists every ecosystem's sources: the name, the URL with any credentials removed, the scope it serves, where it is configured, and `[auth]` when Guget found credentials for it. |

The detail panel adds the package's description, authors, license,
repository, and homepage once the registry answers. Guget asks once per
package and keeps the answer, as it keeps NuGet's package metadata: a reload,
including `Ctrl+R`, asks again for a package whose lookup failed, and for
every package once the registries the projects use have changed.

In a workspace with more than one ecosystem, `/` from All Projects or from a
.NET project starts with NuGet, or with the ecosystem the `e` filter shows.
The overlay title lists the ecosystems, such as `NuGet [npm] Go`, and `Tab`
or `Shift+Tab` searches the next or previous one. With a project of another
ecosystem selected, `/` searches that ecosystem only and adds to that
project.

LibMan and Cargo manifests name where each package comes from. When the
ecosystem searched offers more than one such source, the overlay title
lists them after `from`, such as `from [cdnjs] jsdelivr unpkg`, and the
footer shows `^s source`. `Ctrl+S` moves to the next source and searches
it. The first is the manifest's default source. The version list and the
add then use the chosen source: the versions it publishes, a subtitle such
as `bootstrap · from jsdelivr`, and a declaration that names the source,
such as a LibMan `provider` field or a Cargo `registry = "name"`. The status
line says where the package came from: `✓ Added bootstrap 5.3.3 from
jsdelivr (1 file)`. From All Projects, a project that cannot use the chosen
source cannot be chosen as a target. Other ecosystems pick their registries
from their configuration, so their search has no source choice.

Adding, removing, and choosing a version with `v` change the manifest and
the lockfile and run nothing, as `u` does: see
[lockfiles follow a restore](#lockfiles-follow-a-restore). The status line
then says which key restores, which installs the packages and updates a
lockfile Guget left behind, or, for LibMan, restores the library files. The pages for
[npm](ecosystems/npm.md), [LibMan](ecosystems/libman.md),
[Go](ecosystems/go.md), [Cargo](ecosystems/cargo.md),
[Python](ecosystems/python.md), and [Maven/Gradle](ecosystems/maven.md)
describe what each writes.

### Restore other ecosystems

`r` with another ecosystem's project selected makes it ready to build with
the package manager's own install, as `dotnet restore` does for a .NET
project. `R`, or `r` with All Projects selected, restores every project
Guget can, whatever `e` shows. Members of a workspace share their root's
install, so the command runs once in the root's directory.

| Project | Command |
| --- | --- |
| npm, pnpm, Yarn, Bun | `npm install`, `pnpm install`, `yarn install`, or `bun install`, chosen by the lockfile (npm without one; `bun install --no-save` for `package-lock.json` when only Bun is on `PATH`). It fills `node_modules`, updates the lockfile, or creates it, and runs the packages' install scripts that the project allows. When lockfile moves wait, npm runs `npm update NAME... --no-save --no-audit --no-fund` in place of `npm install --no-audit --no-fund`: it installs the whole tree as `npm install` does and moves the named packages, and `--no-save` keeps `package.json` as written. A script the tool skipped is named after the success: `✓ Restored web · npm skipped esbuild's install script (allowScripts); l for logs`, and the log says how to allow it ([npm](ecosystems/npm.md#restore-and-update-the-lockfile)). A Deno project has no restore. |
| uv | `uv sync`, or `uv sync --all-packages` in a uv workspace, so the sync keeps every member's packages. Each waiting move adds `--upgrade-package NAME==VERSION`. |
| Poetry | `poetry lock` (`poetry lock --no-update` for a Poetry 1 lockfile), then `poetry install`, with `--no-root` when Poetry would find no package for the project. `poetry install` refuses a `poetry.lock` the manifest has moved past ("pyproject.toml changed significantly since poetry.lock was last generated"), so the lock comes first; it keeps every other locked version. Waiting moves run first, as `poetry update NAME... --lock`. |
| PDM | `pdm install`. Waiting moves run first, as `pdm update NAME... --no-sync`. |
| Requirements files | Only the lockfile update: the `pip-compile` or `uv pip compile` command recorded in the compiled file's header, rerun with the options Guget recognizes. Options that upgrade every pin are left out. |
| Cargo | `cargo update --workspace`, then `cargo fetch`, which downloads the crates without building them: no build script runs. Without a `Cargo.lock`, `cargo fetch` alone, which creates it. Waiting moves run first, one `cargo update -p NAME@INSTALLED --precise VERSION` per crate. |
| Go | `go mod tidy`, then `go get` for a module guget added that no code imports yet, then `go mod download`, which fills the module cache. A module with `vendor/modules.txt` runs `go mod vendor` instead of the download, and `go work vendor` when its workspace is vendored. |
| Maven/Gradle | `./gradlew dependencies --update-locks group:artifact,...` for the dependencies Guget edited since the last update, or `--write-locks` when there are none, when the build keeps `gradle.lockfile`. A subproject runs its own `:path:dependencies` task. Maven keeps no lockfile, so nothing runs. |
| LibMan | `libman restore`, which puts the library files the manifest names on disk and skips those already up to date. |

The npm-family and Python installs run code from the packages and the
project, as they do when you run them yourself: restore a project you trust.
Opening a workspace runs none of them.

Go commands run with `GOTOOLCHAIN=local`, so `go` never downloads the
toolchain a `go.mod` asks for. A module in a workspace runs with
`GOWORK=off`. Gradle runs `gradlew` from the build's directory, `sh gradlew`
when the file is not executable, `gradlew.bat` on Windows, or `gradle` from
`PATH` when the build has no wrapper.

There is no restore for Maven, a Deno project, requirements files Guget
found no compile command for, or libraries copied into `wwwroot/lib`
without a `libman.json`. `r` on such a project reports `Not restored:` and
the reason, such as `web has no lockfile, and Guget knows no command that
restores it`, or, for copied libraries, `Not restored: Web has no
libman.json libraries to restore`.

While commands run, the footer names the running command and the manifest,
and `Esc` stops them; see
[while a restore runs](#while-a-restore-runs). Then the status line shows
`✓ Restored web`, `✓ Restored 3 projects`, `✓ Restored Web's LibMan
libraries`, or a failure with the tool's error line, such as `✗ Restoring
web failed: npm is not installed or not on PATH`. The log panel has the
command's output. A successful restore reloads the workspace.
During a save, `r` refuses with `Not restored: wait for the save to finish,
then press r again`.

### Lockfiles follow a restore

`u`, `U`, `d`, an add (`/`), a version chosen with `v`, and `Ctrl+U` write
the manifest, or the file holding a shared entry, and
the project's lockfile, as its package manager would write it after the
edit. They run no package manager. Guget writes these lockfiles:

| Ecosystem | Lockfiles |
| --- | --- |
| npm | `package-lock.json`, `npm-shrinkwrap.json`, `pnpm-lock.yaml`, `bun.lock`, `yarn.lock`, `deno.lock` |
| Cargo | `Cargo.lock` |
| Go | `go.sum` |
| Python | `uv.lock`, `poetry.lock`, `pdm.lock`, pip-compile output |
| Gradle | `gradle.lockfile` |
| NuGet | `packages.lock.json` |

Guget never creates a lockfile. The status line ends with `; r restores`
for what only the restore does, such as `node_modules` or a .NET restore.

When Guget cannot write a lockfile the way its tool would, it leaves the
lockfile to the restore, and the log says why, as in `bun.lockb is left to
restore: binary format`. Each ecosystem's page lists those cases. That
lockfile, and every other one, stays behind until you restore the project
with `r` or `R`. The status line says so and names the key:

```text
✓ Updated alpha to 2.0.0 (1 file); lockfile behind, r restores
```

It says `R restores` when the edit touched several projects. Until the
restore, the row has the yellow `lock` tag and describes the requested
version (see [read the package list](#read-the-package-list)).

An update inside the declared range is the package manager's own lockfile
move (see [Update a package in another
ecosystem](#update-a-package-in-another-ecosystem)). Guget writes it into
the lockfile. When it leaves that lockfile to the tool, only the lockfile
would change, so Guget writes nothing at all: the move waits for the
project's next restore. The status line and the log say so:

```text
serde 1.0.200 waits for r: only Cargo.lock moves, the manifest stays; nothing ran yet
```

Until then the row has the yellow `lock` tag, and the Available column shows
`1.0.200 on r` in yellow. The detail panel shows the same beside the
lockfile:

```text
Cargo.toml  1.0.190
Cargo.lock  1.0.193 → 1.0.200 on r
```

The footer's `r/R` hint adds how many moves wait: `· 1 move waits`, or
`· 2 moves wait`. A later `u` on the same package replaces its waiting
move. A reload drops a move the lockfile already has, or whose package or
range is gone.

`r` and `R` bring the lockfile up to date and make every waiting move, once
per project, or once per lockfile for workspace members. npm and uv make the
moves inside the restore command itself; Cargo, Poetry, and PDM run the
moves first, then the restore. The table in
[restore other ecosystems](#restore-other-ecosystems) lists the commands,
and the log names the moves: `Makes the lockfile moves that waited for r:
serde 1.0.200 in Cargo.lock`. A restore that succeeds clears the moves. A
restore that fails, or that you stop with `Esc`, keeps them waiting, so `r`
again retries them.

When npm overrode a package's peer requirement to install, as it may when
`react` moves across a major version, the restore says so after its success:

```text
✓ Restored web · npm warns: @tanstack/react-query needs peer react@^18.0.0 (+1 more); l for logs
```

The log adds that a later `npm install` may refuse the tree (`ERESOLVE`)
until the packages agree.

A package change on a project waits in the [queue](#queued-changes) while a
restore of that project runs. An edit of another project is written at
once.

#### Quit while moves wait

Waiting moves are not kept between sessions. When moves wait, `q` asks
first:

```text
Quit with 1 lockfile move not made?
react 19.3.1  web/package-lock.json
r or R makes them. Quitting drops them; the manifests stay as written.
```

It lists up to three moves, then how many more. `Cancel` has the focus, so
`Enter` alone keeps Guget open. `←`, `→`, and `Tab` move between `Cancel`
and `Quit`, `y` quits, and `Esc`, `n`, or `q` cancels. Quitting drops the
moves and logs them, for example `Quit with 1 lockfile move not made: react
19.3.1 (web/package-lock.json)`. `q` asks the same way while
changes wait in the [queue](#queued-changes). `Ctrl+C` quits at once, without
the question, and so does `q` when nothing waits.

### Footer keys

The footer shows the keys of the focused panel, the same in every ecosystem:

| Focus | Keys |
| --- | --- |
| Projects | `tab/↑↓` nav, `enter` packages, `^r` reload, `r/R`, `T` deps, `/` add, `?` help, `q` quit |
| Packages | `tab/↑↓` nav, `u/U` update/all, `^u` all packages, `v` version, `d` remove, `o/O` sort/dir, `t/T` deps, `n` notes, `r/R`, `^r` reload, `/` add, `?` help, `q` quit |
| Detail | `tab` focus, `esc` back, `↑↓` scroll, `u/U` update/all, `v` version, `n` notes, `^r` reload, `r/R`, `?` help, `q` quit |

The `r/R` label is `restore/all` whatever is selected: in every ecosystem,
`r` restores the selection and `R` every project.

While a command runs, `q quit` becomes `esc stop · q quit`.

The key hints take one row whatever the focus, so the panels do not resize.
Hints that do not fit are left out, in this order: `o/O`, `n`, `t/T`, `T`,
`^r`, the navigation keys and `enter`, `/`, `d`, `v`, and `^u`. `?` help, which
lists every key, and `esc` and `q` always stay.

When a narrow Projects panel cannot show a project's whole name, it drops the
file extension, then keeps the last dot-separated part of the name whole and
shortens the start: `Shop.Api.Tests` shows as `S…Tests` beside `Sho…Api`.

With a project outside NuGet in the workspace, `?` describes each key once,
in words that cover every ecosystem, adds `e` and `E`, and adds a **Tags**
section with the tag legend.

### Vulnerabilities and privacy

Once the projects load, Guget asks each dependency's registry for its
versions, using the registry and credentials the project's configuration
names, such as `.npmrc`, `GOPROXY`, Cargo's configuration, pip and uv index
settings, or Maven `settings.xml` mirrors. It looks up each vendored library's
folder name in the npm registry configured for the project, to learn whether
a package has that name. The folder name reaches cdnjs, jsDelivr, or unpkg
only when you press `u` on its row. To find a Maven or Gradle artifact's versions, Guget
asks the repositories the project declares, then Maven Central, or the Gradle
Plugin Portal for a plugin. A POM that redefines the `central` repository
replaces Maven Central.

npm advisories come from the registry's bulk advisory endpoint. Advisories
for other ecosystems, and for npm when that endpoint fails, come from the
public [OSV](https://osv.dev) database at `api.osv.dev`. Copies of one
advisory in several databases, such as a RustSec advisory and its GitHub copy,
are shown once, and withdrawn advisories are left out.

RustSec also publishes informational advisories, for a crate that is
unmaintained, unsound, or the subject of a notice. As in `cargo audit`, they
are warnings, not vulnerabilities: they do not set the `▲` marker or count as
vulnerabilities. The detail panel counts them apart, as
`! 1 warning`, labelled by kind, such as `unmaintained`, below any
vulnerabilities.

Guget sends OSV a package's name and installed version only when it knows
the package came from the ecosystem's public registry. A package from a
private registry is never sent.

The version picker asks about one package, when you open it. Guget sends OSV the
package's name with no version, and compares the affected ranges in the answer
with the versions itself. That is one request, or up to five for a package with
many advisories. For npm it sends the name and all listed versions to the
registry's advisory endpoint in one request, and asks OSV only when that fails
and the package is public. Guget keeps the answer until you reload. The rules
in the table hold here too, except that the package needs no installed version.

| Ecosystem | Sent to OSV | Never sent |
| --- | --- | --- |
| npm | Packages from `registry.npmjs.org` or `registry.yarnpkg.com`. A scoped package is not sent when you have credentials for that registry, because it may be private. | Packages from any other registry, mirrors included. |
| LibMan | cdnjs, jsDelivr, and unpkg libraries, under their npm names. Vendored libraries only after the npm registry confirms a package by that name. | Filesystem libraries, and jsDelivr `gh/` libraries. |
| Go | Public modules: not private, and checked against `sum.golang.org` or served by `proxy.golang.org`, whichever proxy Guget fetched them through. | Modules matching `GOPRIVATE`, `GONOSUMDB`, or `GONOPROXY`; modules from another proxy when `GOSUMDB` is off or names your own checksum database; workspace and replaced modules. |
| Cargo | crates.io crates with a version in `Cargo.lock`. | Crates from another registry or from a replaced crates.io source; path and git dependencies. |
| Python | PyPI packages with a version that a lockfile or an exact `==` requirement gives, when PyPI is the only index the project installs that package from. | Every package that could come from another index, unless the lockfile records PyPI as its source. |
| Maven/Gradle | Artifacts that Maven Central, Google's Maven repository, or the Gradle Plugin Portal answered for, with a plain resolved version. | Artifacts found only in another repository, and Gradle plugins. |

NuGet packages are never sent to OSV; their vulnerability data comes from
your NuGet sources. The package name in the detail panel links to the
package's public page only for a package from the public registry.

When Guget does not check a package's advisories, the detail panel shows
`? vulnerabilities not checked` and the reason, such as
`registry.example.com is not PyPI`. The row's marker does not change, so a
`✓` row can still be unchecked. An npm dependency without a lockfile has no
installed version to check, and its detail panel says nothing about it.

### Versions the picker checks

The advisory check covers every version in the list. The compatibility check
does not always. A version it did not judge has no `incompat` color, which does
not mean the project can use it.

| Ecosystem | Judged by | Versions judged |
| --- | --- | --- |
| npm | `engines.node`, a warning only | All |
| Go | The `go` line of the version's `go.mod` | Those judged for the Available column, and up to 32 more, newest first |
| Cargo | `rust-version` | All that state one |
| Python | `Requires-Python` | All that state one |
| Maven/Gradle | The Java release the version was built for | Newer than the installed one, reading up to 24 |
| LibMan | Nothing. Its libraries are files with no platform requirement. | None |
