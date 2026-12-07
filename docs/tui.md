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
`a`, `A`, `Ctrl+U`, `Ctrl+A`, `d`, `t`, `v`, and `n` act on the package it
shows, as they do in the list.

**Below 100 columns the package list has priority.** Two panels show at a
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
| `u` | The update target for the selected project. |
| `U` | Apply the selected package's update target across projects. |
| `a` | The `stable` target for the selected project: the newest stable version, whatever its frameworks. |
| `A` | Apply the selected package's `stable` target across projects. |
| `Ctrl+U` | Update every outdated package the list shows to its update target. See [update every package shown](#update-every-package-shown). |
| `Ctrl+A` | The same, to the latest stable version. |

Each press updates the selected row, and the selection stays at the same
list position. With the default sort, an updated row moves down and the next
outdated package takes its place. Holding `u` therefore updates the list row
after row. A row the key cannot update stops this: a pinned reference asks for
confirmation, and a `[deps]` row or a failed save reports why in the status
line. Move past that row to continue. When `u` stops on a row it has nothing
for while the list has other updates, the status line counts them, past the
end of a section too: `xunit is up to date · 20 more updates below`. To
update them all at once, use [`Ctrl+U`](#update-every-package-shown).

An update that edits the manifest shows on its row at once; the package
manager brings the lockfile along afterwards (see
[lockfiles after an edit](#lockfiles-after-an-edit)), and you can update the
next package meanwhile. An update that moves the lockfile alone ends when the
package manager does, a second or more after the key. When a lockfile
command ends, the cursor stays on the package it is on, even if that
package moves, so the next key acts on the package you are
looking at. Holding `u`, or pressing it again on the package being updated,
keeps the list position instead and walks on to the next package. An update
that waited in the [queue](#queued-changes) leaves the cursor on the package
it is on too.

A `[deps]` row needs another package updated first. The status sort lists that
package just above the first row that needs it, in either direction. Holding
`u` therefore updates it before them. The other sorts do not do this. A
`[deps]` row still stops the key when the package it needs has no row in the
list or no update of its own.

Package details load after the list opens and can change its order. Until you
select a row, the selection stays on the top row. After that it follows the
package you selected.

Guget makes one package change at a time. A press that arrives while a save
or reload runs does nothing.

The update target follows the [`update-target` setting](settings.md#update-target).
The default, `compatible-stable`, is the newest stable version every affected
framework can use. `a` and `A` always choose what `dotnet package update`
would, the `stable` setting.

A reference on a prerelease, such as `11.0.0-preview.6`, follows these rules:

- Under `compatible-stable` and `stable`, it is offered newer prereleases
  until a stable version newer than it is listed. From then on it is offered
  the newest stable version.
- Under `compatible`, it is offered the newest version, prereleases included.

No update goes below the version in use, and the Available column never shows
an older version. When nothing newer qualifies, the status line says one of
these:

- The package is already at the target.
- An installed version is newer than the target.
- No version qualifies, with `v to choose a version`.

A pinned reference, such as `[13.0.1]`, moves only after you confirm, from a
selected project and from All Projects alike, with `u`, `U`, `a`, `A`, or
`v`. The question names every project whose pin would move and shows each
pin as its project writes it. `Cancel` comes first and has the focus, so
`Enter` alone leaves the pin; press `y`, or `→` then `Enter`, to move it. The
moved reference stays a pin. `Ctrl+U` and `Ctrl+A` leave pins alone.

A range narrowed on purpose, such as NuGet's `1.2.*` or `[1.0,2.0)`, npm's
`~5.4.2` or `18.x`, or Python's `~=1.4`, is pinned by its range. The CLI's
[pinned ranges](cli.md#pinned-ranges) list every form. `u` stays inside it,
with no question: `~5.4.2` becomes `~5.4.5`. Going past it asks the same
question: `a`, `A`, `U`, or `v` to a version past it, and `u` when nothing
newer is inside it. The Requested column tags the row `pin`, and the detail
panel's **Pinned range** section names the version past it and the key that
goes there. The rewrite keeps the range's form: `~5.4.2` becomes `~7.0.2` and `1.2.*`
becomes `2.1.*`. A range with an explicit upper bound, such as
`>=3.0.0 <3.3.0` or `[1.0,2.0)`, cannot move past itself: the key says to
edit it by hand. `Ctrl+U` and `Ctrl+A` move a pinned range only inside it.

To see which setting is active, press `?`: the Settings section of the help
names it and what it chooses. The footer reads `u/U update/all projects ·
a/A stable/all projects` under every setting, with a project or All Projects
selected: `U` and `A` apply the selected package in all projects.

When All Projects is selected, lowercase quick-update keys also operate across
projects.

On All Projects, `u`, `U`, and `Ctrl+U` give each project its own newest
version that its frameworks can use. When a test project targets `net6.0` and
the app targets `net8.0`, one package can move to 7.0.20 in the test project
and to 9.0.23 in the app. The row then shows an update while any project has
one, the Available column shows the newest of those versions (and still does
once each project is at its own), and the detail's
**Project versions** lists each project's target after `→`. A version that
several projects share, such as one in `Directory.Packages.props`, gets the
newest version every one of those projects can use. Latest stable and explicit
picker choices can require newer frameworks; restore and test each affected
project.
When a project uses a version its frameworks cannot use, the detail panel adds
**Installed version not usable**. The row is marked `!` when no update is
available.
The version picker opens on the update target.

A shared file such as `Directory.Packages.props` can hold the version for
projects with different NuGet sources. Guget then refuses a version that the
sources of some of those projects lack, and writes nothing. The status line
names the file and the projects, for example `▲ Not updated: Polly 8.5.0 is not
available from the NuGet sources of every project sharing
Directory.Packages.props (App.csproj, Worker.csproj)`.

The Available column shows the update target first. When the latest stable
version (the `a` choice) differs, it follows in parentheses:

| Setting | Available shows |
| --- | --- |
| `compatible-stable` | Newest compatible stable version, then the newest stable one if a framework cannot use it. |
| `compatible` | Newest compatible version, prereleases included, then the newest stable one if different. |
| `stable` | Newest stable version only. |

For example, `11.12.0 (12.2.0)` under `compatible-stable` means `u` goes to
11.12.0 and `a` goes to 12.2.0, which a target framework cannot use. When the
package is already at 11.12.0, its marker is `✓`, Available shows only
`(12.2.0)`, since `u` has nothing to install, and the detail panel adds
**Newer version not offered** to explain the parenthesized version.
`- (12.2.0)` means no version qualifies as the update target. A version older
than the one in use is never shown: its place holds `-`, or the parentheses
are left out. In a narrow
column the parenthesized version shortens to `(...)`; select the row to read
it in the detail panel.

A long request, such as a version range or a prerelease, is cut with `...` in
the Requested column when the panel cannot fit it beside Available. Select a
project and the row: the detail panel shows it in full under **Requested**.
With All Projects selected, **Project versions** lists every project's request.

The detail panel's **Updating** says what `u` and `a` write and names every
file that changes, for example `Press u to rewrite 12.0.1 to 13.0.4 in 2
files: Shop.Api.csproj, Shop.Api.Tests.csproj.` When the update moves an
exact pin, it adds that the key asks first, with Cancel focused. When the
package manager moves the package inside its range in the lockfile alone
(see [Update a package in another
ecosystem](#update-a-package-in-another-ecosystem)), it names the lockfile
and says the manifest keeps its range, for example `Press u to update
package-lock.json to 5.9.3; package.json stays ^5.3.3.`

With All Projects selected, the update target never lowers any project's
version, and prereleases count when the most recent version in use was
requested as a prerelease.

An available version marked `[deps]` needs a dependency changed first. The
detail panel's **Update requirements** lists the affected projects, required
dependency versions, and their current requests. Update those dependencies,
then press `u` again. The marker uses known direct dependency metadata; restore
still validates the full dependency graph. Choosing a version with `v` or `a`
can override this check.

A requested version marked `pin` is an explicit exact-version pin such as
`[13.0.1]`. This is separate from a dependency requirement. All Projects shows
pins beside each affected project's version in the detail panel.

The saved package state refreshes before the next change becomes available.
The footer shows `saving...` only for a save that takes longer than 80 ms. A
shorter save shows just its result.
You can continue navigating while saving, reloading, or fetching package information.

### Update every package shown

`Ctrl+U` updates every package the list shows that has an update, to the
update target, as `u` would. `Ctrl+A` updates each to the latest stable
version, as `a` would. They follow what the list shows: All Projects or the
selected project, and the ecosystem [`e` shows](#show-one-ecosystem). Both
work in every ecosystem, and from the Projects panel too.

One question comes first, with `Cancel` focused, so `Enter` alone changes
nothing. It counts the packages per ecosystem and says what it skips. When
the list already knows that some moves cross a major version, as `u` may in
every ecosystem, or that a target does not support a project's framework, a
line says how many; Guget looks nothing up to say so:

```text
Update 25 packages?
NuGet 6 · npm 11 · Go 4 · Cargo 3 · Python 1
to the latest stable version, in All Projects
12 of 25 are major updates · 2 do not support net8.0
Skipped: 3 pinned, 2 read-only
```

Press `y`, or move to `Update` with the arrow keys or `Tab` and press
`Enter`. Exact pins and read-only rows are skipped, and a pinned range moves
only inside itself and counts as pinned when nothing newer is inside it: a
pin moves only with `u`, `a`, `U`, or `A`, which ask first. A package still loading is skipped
too.

The run then plans every package at once and writes each project's edits
in one transaction; projects that share a file, such as a pnpm catalog or a
`Directory.Packages.props`, write together. A failed write leaves that
project's files as they were and the other projects' edits in place. A
package whose edit overlaps another package's in the same file is left for
the next press.

An update inside the declared range is the package manager's own lockfile
move, as with `u`. The run makes each lockfile's moves in one tool run
where the tool takes several packages (`npm update a b`, `uv lock
--upgrade-package` for each, `poetry update a b`, `pdm update a b`), and
one after another where it takes one (`cargo update --precise`). The
running line shows the command, its folder, and its step among the runs,
then the packages of that run, such as `ctrl+u 2/3 · vite, react`. A key
pressed meanwhile is answered on that line, such as `ctrl+u is already
running; esc stops it`; when the line cannot hold both, the packages' names
give way to the answer. A run that fails does not stop the others. The workspace reloads once, at the
end. A manifest edit in another ecosystem brings its lockfile along at the
end of the run, before that reload: one lockfile-only command per lockfile,
as after `u` (see [lockfiles after an edit](#lockfiles-after-an-edit)).
Nothing restores: `node_modules`, an environment, or a .NET project's
restore waits for `r`.

The run is one entry of the log, with every file it saved and every command
it ran under it. When it ends, the status line has one summary, the
packages that failed or were not updated and why, and the one key that
brings the edits along:

```text
✓ Updated 24 packages (NuGet 6 · npm 11 · Go 4 · Cargo 3) in 14s · skipped 3 pinned, 2 read-only; R restores
✗ Updated 22 of 24 packages (NuGet 6 · npm 9 · Go 4 · Cargo 3) in 9s · 2 failed: axios, vite (npm update failed in web/package-lock.json) · l for logs
```

A narrow status row keeps what to press next and drops the rest in turn,
which the log keeps: why each package failed, the counts per ecosystem, the
time, the names that failed, then what was skipped down to its count, so
`2 failed: express, typescript` outlasts `(NuGet 4 · Go 5)`. A failure of
more than three packages keeps its first reason while it fits instead, as
`10 failed: npm is not installed or not on PATH`.
At 80 columns the first line reads `✓ Updated 24 packages · skipped 5; R
restores`.

`Esc` stops the running command, and the runs not started yet do not
start; the summary names their packages and the lockfiles not brought
along, once, as `stopped: 4 not updated (vite, react, axios, serde), 1
lockfile not updated (web/package-lock.json)`. The edits stay saved. A
lockfile update that fails is named the same way, with the tool's error,
and its packages still count as updated. `Esc` while the edits are written lets the writes
finish and keeps the tool runs from starting.

### Queued changes

Guget saves one package change at a time, and a save and the reload after it
take milliseconds. A change you press during one waits in a queue: `u`, `a`,
`U`, `A`, `d` (after you confirm), and an add. A lockfile update does not
hold changes back: they are saved at once, and their lockfiles follow (see
[lockfiles after an edit](#lockfiles-after-an-edit)). A change does wait
while a command works on its own project and could undo it: a restore (`r`
or `R`) of the project, a lockfile command that may rewrite its manifest
(`go mod tidy` rewrites `go.mod`), or `Ctrl+U` and `Ctrl+A`. Changes to
other projects go ahead of it meanwhile. The row of a queued change turns
with the spinner, and the detail panel's **Queued** says what it waits for.
The status row shows the queue after the work it waits for, for example:

```text
⠋ npm install · package-lock.json · 4s · queued: vite, react-dom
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

1. Select the destination project and press `/`.
2. Type a package name and wait for results.
3. Select a result and press `Enter`.
4. Choose a version and press `Enter` or click Add.
5. If prompted, choose the project file or shared props location.
6. Restore the affected project with `r`.

To add a package of another ecosystem, see [Add, remove, and inspect packages
in another ecosystem](#add-remove-and-inspect-packages-in-another-ecosystem).

When starting from All Projects, a project picker lets you choose destinations.
Use `Space` to toggle a project, `a` to toggle all, and `Enter` to confirm. You
cannot select a project that already uses that version or is marked
incompatible.

Search follows the [NuGet sources](sources.md#how-guget-finds-configuration)
of the selected project. From All Projects it offers what any project's sources
have, so an add can still be refused for one destination: `▲ Not added:
App.csproj may not use source nuget.org for Serilog 4.0.0; see its NuGet
configuration`. Nothing is written; choose a version from a source that
project lists, or change its NuGet configuration.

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

With a shared props file selected, `d` removes a `PackageReference` that file
holds. It refuses, before asking, a row the file only versions (`▲ Not removed:
Directory.Packages.props only sets Polly's version; remove its reference from
a project`) and a `GlobalPackageReference`, which is removed from All Projects.

When Guget refuses or fails to save a change, the status line starts with
`▲ Save failed`, `▲ Not added`, `▲ Not updated`, or `▲ Not removed` and gives
the reason. If the
line is cut short, it says `(l for logs)`: press `l` to read the whole message,
which wraps in the log panel.

A status line too long for the row is cut in its middle, marked with `…`, so
it keeps what to do next: the key that brings an edit along (`; r restores`),
the file to edit, and `l for logs`.

## Global, private-asset, and download-only packages

A package from a [`GlobalPackageReference`](project-support.md#global-package-references)
appears in every project that imports its file. The detail panel shows
**Global reference** for it, and All Projects marks each project's version
`global`. Updating it changes the shared file for all of those projects.
Removing it from one project is refused, because the reference is not that
project's own.

For a reference with `PrivateAssets`, the detail panel shows **Private assets**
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

After a NuGet update, add, or remove, the status line ends with `; r restores`,
and the right of the status row keeps a reminder, `1 edited file not restored ·
r`, until a restore that covers the edit succeeds. When the edited file feeds
other projects too, such as a shared `Directory.Packages.props` with one
project selected, both say `R`, which restores them all. A run that takes
under a second states no time.
If a reload fails while a file is being saved, you can keep browsing the previous
view. Finish or repair the save, then reload successfully before making changes.
After a restore failure, open logs with `l` and inspect the message before retrying. See [restore troubleshooting](troubleshooting.md#restore-failed-after-an-edit).

### While a restore runs

A restore, a lockfile update, or `libman restore` runs while you keep
browsing. The footer says which command runs on what, the step when there are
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
✗ web timed out after 20s (tool-timeout setting) · restored 2 projects · l for logs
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
pending. `q` and `Ctrl+C` quit, which stops the commands too. `Esc` never
quits: with nothing running, it clears the status row. While a command runs,
the key row ends with `esc stop · q quit` from the first second, at every
width.

Each command has a time limit of 10 minutes, set by the `tool-timeout`
[setting](settings.md#keys). A command that passes it is stopped the same
way, the status line says, for example, `✗ Updating package-lock.json timed
out after 10m (tool-timeout setting); l for logs`, and the log names the
command, the setting, and the command's last output. To allow longer, run
`guget config set tool-timeout 30m`. A command that fails adds the error line of its output, for example
`✗ Updating Cargo.lock failed (failed to get regex as a dependency); l for
logs`. The commands get no input, so a tool that asks a question fails
instead of waiting for an answer you cannot give.

## Browse dependencies and release notes

Select a package and press `t` for its declared dependency tree. To see a full
transitive graph, first select an individual project, then press `T`. This shows
the project's graph, rather than only the selected package's dependencies.
A .NET project's graph comes from the `project.assets.json` its last restore
wrote, so it needs a restore first; `r` restores it. In a project with several
target frameworks, a package only some of them resolve is marked with their
names, and paths that differ between frameworks are listed under each. Other
ecosystems read the graph from the lockfile or their tool (`go mod graph`, the
Maven dependency plugin). When the selected package is also required by
another package, the paths to it are listed above the tree. While the tool
runs, the tree's loading line names it, the project, and how long it has run,
for example `⠋ go mod graph · api/go.mod · 3s · esc to stop`; a long
command is shortened to its first words. A tool
that runs past the [tool timeout](settings.md) is stopped, and the tree says
so.

Once the tree shows, `T` checks the project's transitive packages for
vulnerabilities in the background, through the project's own registries, so a
private package is never named to a public service. Each vulnerable one is
marked `▲` in the tree and listed above it with its severity, the path that
brings it in, and its fix plan, best first: a lockfile move, an update of the
package that requires it, the same past its range (labelled `major`), then an
override. Each fix moves the package as little as fixes it: the lowest fixed
version in its minor, then major, version (`override System.Text.Json 8.0.0 →
8.0.5`), and a later major only when no other is fixed. The first fix the package manager can make is marked with the
command that applies it, such as `guget update System.Text.Json --file
src/Shop.Api/Shop.Api.csproj`, which runs as printed from the workspace's
folder; a long command goes on lines of its own instead of being cut. A fix
it cannot make says why. A fix that would change a version several
projects share, such as a central version in `Directory.Packages.props`,
names the update to make there instead: `update AutoMapper to 17.0.0 (major)
in Directory.Packages.props (u or v on its row)`. Planning the fixes runs at most one MSBuild
evaluation per project, however many packages are vulnerable. See [fix a
vulnerable transitive package](cli.md#fix-a-vulnerable-transitive-package)
for what each ecosystem supports.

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
| `Esc` | Stop every running command and clear queued changes. With nothing running, leave the full-screen log, or go back from a focused package detail to the package list, else clear the status row. Closes an overlay; use `Esc` in search. `Esc` never quits. |
| `q` / `Ctrl+C` | Quit, stopping any running command. `q` also closes most overlays; `Ctrl+C` quits from any screen. |

Below 20 terminal rows, the log panel does not fit beside the package panels,
so the first `l` shows the log full screen and the second, or `Esc`, hides it.
Use the arrow keys to scroll.

### Logs

The log panel is the session's history: what you did, what Guget ran, what
did not work, and what is still running. Each entry starts with the time of
day.

A key that runs commands, such as `R`, `r`, or an update that updates a
lockfile, is one entry: the time it started, the key, what it does, how long
it took, and how it ended. The commands it ran are listed under it, each with
its folder, duration and outcome, and a command that failed shows its last
lines of output, up to 40, under it. Paths inside the workspace are written
relative to it. `T` is one entry too, `T  dependency tree Shop.Api.csproj`,
with the commands it ran under it and what it found; on a project that is
not restored it ends with the one line that says to press `r`, not with
dotnet's output.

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
reload a `Ctrl+U` or `Ctrl+A` run causes, and those up to 5 seconds after
it, are one line, `reloaded (ctrl+u changes)`, with a count. When a
package source cannot answer, one `WARN` line names the source, how many
packages it could not check, and why; it is not repeated until the source
answers again or you press `Ctrl+R`.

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
`catppuccin-latte`, `nord`, `tokyo-night`, `everforest`, and `gruvbox`.

The `auto` theme uses the terminal's `COLORFGBG` setting when available and
defaults to dark otherwise. Select `--theme auto-light` for a light terminal
that does not provide that setting.

To keep a theme, sort order, or other preference without passing flags, save
it in your [settings file](settings.md), for example with
`guget config set theme dracula`. The help overlay's Settings section shows
the active update target and the `guget config` and `GUGET_<KEY>` ways to
change a setting.

## Read package status

| Marker | Meaning |
| --- | --- |
| `⠋` (spinner) | Metadata is loading, or the package's update is being saved. |
| `✗` | Metadata lookup failed, or the projects referencing the package use NuGet sources with no version of it in common. The detail panel says which: **No version for every project** lists those projects. |
| `▲` | A known vulnerability is reported for an installed version. |
| `~` | The source marks an installed version deprecated. |
| `!` | No update is available, and the source lists an installed version without support for a target framework of its project. The detail panel shows **Installed version not usable**, and `v` marks the versions that are usable. |
| `?` | No source lists the version in use, and every version it lists is older, as for a mistyped `99.0.0`. The detail panel shows **Not listed**, and `u` or `a` on it says `Polly 99.0.0 is not listed by any source; v picks a version`. |
| `↑` | An update to the update target is available. |
| `⇑` | A newer stable version (`a`) is beyond the update target (`u`). For NuGet it is one some target framework cannot use; for npm or Cargo it is a newer major outside the requested range. In every ecosystem it can be one past a pinned range, which `u` stays inside. |
| `✓` | No update is available under the update target. A newer version that a framework cannot use does not count; Available shows it in parentheses and the detail panel shows **Newer version not offered**. |

A row shows one marker. The first that applies wins, in this order: `.`, `▲`,
`✗`, `↑` or `⇑`, `~`, `!`, `?`, `✓`. So a deprecated package with an update shows
`↑`.

The help overlay (`?`) repeats these markers and the Available convention under
**Package list**.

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
✗ 30 of 30 packages could not be checked: sources unreachable (registry.npmjs.org, crates.io); ctrl+r retries · l for logs
```

When an action's result came in while the load ran, the load's failure
joins it, `✓ Updated 9 packages; r restores · 6 of 17 packages not
checked; ctrl+r retries · l for logs`. To fit, the result loses its
asides first, then the count says `6 not checked`, and only then is the
result cut, after a whole word; both ways forward stay.

A reload keeps the package data of each ecosystem whose projects did not
change: the same files, dependencies, and sources. Lookups still running for
those projects go on, so stopping a command with `Esc`, or a lockfile update
that changed nothing, does not start the wait again: the
`loading package data` count and time go on from where they were. A project
whose files changed is looked up again. `Ctrl+R` always asks every source
again, including the ones that failed.

The log has one line for each source with the number of its packages that
failed and the first error. `u` or `a` on such a package says the same, for
example `✗ Cannot update C: api.nuget.org did not answer; ctrl+r retries · l
for logs`, and the detail panel shows it under **Lookup failed** in the same
words.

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
package manager to read a workspace; it runs one only when you
[restore](#restore-other-ecosystems), or to bring a lockfile along after an
edit. It watches the files it read, so an edit made elsewhere reloads the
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
packages, such as `npm · 10 packages`. A member shows its folder instead of
the tool when the folder differs from its name. A LibMan project counts its
packages and vendored libraries, such as `3 packages · 2 vendored`.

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
| `lock` | Package | The lockfile is behind the requested version. The row describes the requested version; `r` restores, which updates the lockfile. Shown in yellow, after any other Package tag. |

The Available column shows the newest version the project can use, which
`u` writes, yellow when it is newer than the installed version. When the
latest stable version is newer still, because the project's platform cannot
use it, it follows in parentheses: `18.3.1 (19.3.1)` means `u` goes to 18.3.1
and `a` goes to 19.3.1, which needs a newer Node.js than the project's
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
| `✗` | The registry could not answer for the package. The detail panel shows the error. |
| `▲` | A known vulnerability affects the installed version. An informational advisory, such as an unmaintained crate, does not set it. |
| `?` | Nothing says whether the row is current: a vendored library whose files name no version, or whose folder names no npm package, or a version in use that no source lists while every listed version is older. The detail panel shows **Not checked** or **Not listed**. |
| `~` | The installed version is deprecated, yanked, or retracted. |
| `⇑` | A newer version exists that the project's platform cannot use, or, for Go, a newer major version. `a` writes it. |
| `↑` | A newer version the project can use exists. `u` writes it. |
| `-` | Nothing to compare: a link to another project in the workspace, or a declaration without its own version, such as one a BOM manages. |
| `✓` | Up to date. |

The installed version comes from the lockfile. When the range asks for a
newer version than the lockfile has, as after `u` or an edit made outside
Guget, the row follows the manifest, as a NuGet row does before a restore.
Its marker, its place in the list, and its vulnerabilities are those of the
requested version, which the next lockfile update installs. The package name
is followed by the yellow `lock` tag until the lockfile is updated: after an
edit outside Guget, `r` does it.

The detail panel then starts with **Lockfile behind**: the version the
lockfile still has, the command `r` runs, and, when that installed version
has known vulnerabilities, how many it has until the lockfile is updated.
**Vulnerabilities in** names the requested version. The detail panel shows
the range under **Requested**, and the lockfile's version under **Installed**
when the project has a lockfile.

### Read-only rows

Guget cannot edit some declarations. Their names are dim, the Requested
column shows `ro`, and the detail panel shows **Read-only** and the reason.
Examples are an npm `workspace:` link; a git, file, or URL dependency; a
range with no single version to rewrite, such as `>=4.17.0 || ^3.0.0`; a Cargo path
dependency; a Go module replaced with `replace`; a Gradle plugin applied from
the build classpath; and a vendored library. `u`, `a`, and `v` on such a row
report `▲ Not updated:` or `▲ No version picker:`, the reason, and the way
forward, for example `▲ Not updated: read-only, "github:stevemao/left-pad"
does not name a registry version; edit src/client/package.json to change it`.
`t` and `n` still work, since they only read.

`d` removes a read-only declaration when deleting its line needs no version:
an npm, Cargo, or Python git, path, or URL dependency, or a range. For the
others, such as a workspace link, a replaced Go module, or a vendored library,
`d` reports `▲ Not removed:` and the reason.

### Update a package in another ecosystem

| Key | Scope and version |
| --- | --- |
| `u` | The newest version the project can use, for the selected project, past the range and across major versions if need be. From All Projects, for every project in the row. Under the `stable` [update target](settings.md#other-ecosystems), the latest stable version, as `a` writes. |
| `U` | The same, for every declaration of the package in that ecosystem with the same kind, such as `devDependencies`, across projects. |
| `a` | The latest stable version, whatever the project's platform can use, for the selected project or every project in the row. |
| `A` | The latest stable version for every declaration, as `U` chooses them. |
| `Ctrl+U` / `Ctrl+A` | Every outdated package shown, as `u` / `a`, after one question. See [update every package shown](#update-every-package-shown). |

What the project can use follows the ecosystem's own check: npm compares a
version's `engines.node` with the project's, Cargo its `rust-version`, and
Python its `Requires-Python` with the project's oldest Python. `u` and `a`
rewrite the range in its own style: `^4.18.0` becomes `^5.3.0`, `>=2.0`
becomes `>=3.1.0`, and an exact version stays exact. Past the range, npm's
`u` stops at the `latest` dist-tag, as `a` does. A pinned range, such as
`~4.1.0`, `18.x`, `~=1.4`, or `>=2.0,<3`, holds `u` inside it: `~4.1.0`
becomes `~4.1.2`, and going past it asks first, as for an exact pin (see
[Update a package](#update-a-package)). A pip constraints file (`-c`) still
limits `u`, since pip refuses any version it rules out. When Guget cannot
rewrite a range for the new version, such as Python's `>=2.0,<3` for 3.1,
the key refuses and says to edit the range by hand; `v` picks a version that
fits. A Go module stays on its major version, since a newer major is another
module path.

When the only newer version is one the project cannot use, `u` writes nothing
and says so, for example `Nothing newer that this project can use; a updates
react to 19.3.1`. The detail panel then shows **Newer version not offered**
and why.

After an update the cursor keeps its row, as it does for a NuGet package. When
the updated package moves down a list sorted by status, the next package comes
under the cursor. An update that moves a lockfile alone ends later, so the
cursor stays on its package unless you hold `u` (see
[Update a package](#update-a-package)).

Each declaration moves to its own target. `U` and `A` never write one
project's target into another project, and they skip a declaration already at
or past its target, so they never lower a version. The status line counts
those as `already newer`.

A version that comes from a shared entry, such as a catalog, a property, or
`[workspace.dependencies]`, is changed in that entry. That moves every
declaration that uses it. The detail panel's **Defined in** names the file
and entry, and says how many declarations share it.

Guget leaves out versions the package manager would refuse:

- npm: versions younger than the configured minimum release age (npm
  `min-release-age`, pnpm and bun `minimumReleaseAge`, yarn
  `npmMinimalAgeGate`), unless the package is exempt.
- Go: retracted versions and versions in an `exclude` directive. A newer
  major version published under a new module path, such as `/v3`, appears
  under **New major version** but is never offered, because moving to it
  changes imports.

When the new version is inside the declared range and the project's
lockfile records the package, `u` and `a` move the lockfile alone, with the
package manager's own one-package update, and leave the manifest as it is:

| Lockfile | Command |
| --- | --- |
| `Cargo.lock` | `cargo update -p NAME@INSTALLED --precise VERSION` |
| `uv.lock` | `uv lock --upgrade-package NAME==VERSION` |
| `poetry.lock` | `poetry update NAME --lock` |
| `pdm.lock` | `pdm update NAME --no-sync`, for a package in the default group |
| `package-lock.json` | `npm update NAME --package-lock-only --ignore-scripts --no-save --no-audit --no-fund` |

npm, Poetry, and PDM take no version: they move the package to the newest
version the range allows (npm stops at the `latest` dist-tag and passes over
deprecated versions). Guget runs them only when that is the version you
chose, as the last status check saw it, and edits the manifest otherwise.
The command runs like a lockfile update: the footer shows it, `Esc` stops
it, and the status line then says, for example,
`✓ Updated serde to 1.0.200 in Cargo.lock`.

Otherwise, and for pnpm, Yarn, Bun, Go, Maven, Gradle, LibMan, and
pip-tools, Guget edits the manifest, or the file holding the shared entry,
then brings the lockfile along, as described in
[lockfiles after an edit](#lockfiles-after-an-edit). The status line then
says how to restore, for example `✓ Updated react to 18.3.1 (1 file);
r restores`. A `u` or `a` pressed while `libman restore` or a restore of the
project runs waits in the [queue](#queued-changes); one pressed while a
lockfile update runs is saved at once, and its lockfile follows. When the command that moves the lockfile fails,
the status line names the package and the tool's error, for example
`✗ serde not updated: cargo update failed (failed to get regex as a
dependency); l for logs`.

An exact pin, such as Cargo's `=1.2.3` or Python's `===1.2.3`, moves only
after you confirm, as a NuGet pin does: `u`, `U`, `a`, `A`, and `v` ask
first, from the pin's project and from All Projects, naming every project
whose pin would move. The moved declaration stays a pin. A pin does not
limit `u`: it moves to the newest version, as `a` does. `Ctrl+U` and
`Ctrl+A` leave pins alone.

An npm exact version, such as `1.2.3`, is not a pin. npm has no pin syntax of
its own, and writes an exact version for every package under `save-exact`, so
`u`, `a`, `Ctrl+U`, and `Ctrl+A` move it without asking, and it stays exact:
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

| Key | On another ecosystem's project or row |
| --- | --- |
| `/` | Searches the selected project's registries. Choose a result, a version, the section to add it to when the project has more than one (`dependencies` or `devDependencies`, for example), and, from All Projects, the projects. Guget writes the declaration the way the package manager would and reports `✓ Added left-pad 1.3.0 (1 file); r restores`. |
| `v` | Lists the versions the registry publishes, newest first, with `pre` for prereleases, `~` for deprecated or yanked versions, `current` for the installed one, and the publication age. `Enter` or `u` writes the chosen version into the selected row's declarations, `U` into every declaration of the package in that ecosystem. The range keeps its style: `^18.2.0` becomes `^19.0.0`. |
| `d` | Asks for confirmation, then deletes the declaration from the selected project, or from every project of that ecosystem in All Projects. Shared entries, such as a catalog entry or a version property, stay while other declarations use them. |
| `t` | Shows what the installed version declares, grouped by section, with conditions such as markers or targets. |
| `T` | Shows the selected project's resolved dependency graph as a tree, read from its lockfile or from the package manager's read-only graph command. A package already shown is marked `(above)` instead of repeated, so cycles stay finite. |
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

Adding and removing bring the lockfile along in the same action, as `u`
does: see [lockfiles after an edit](#lockfiles-after-an-edit). The status
line then says which key restores, which installs the packages, or, for
LibMan, which restores the library files: `r restores Web's LibMan
libraries`. Choosing a version with `v` brings the lockfile along too. The pages for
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
| npm, pnpm, Yarn, Bun | `npm install`, `pnpm install`, `yarn install`, or `bun install`, chosen by the lockfile (npm without one). It fills `node_modules`, updates the lockfile, or creates it, and runs the packages' install scripts that the project allows. A script the tool skipped is named after the success: `✓ Restored web · npm skipped esbuild's install script (allowScripts); l for logs`, and the log says how to allow it ([npm](ecosystems/npm.md#restore-and-update-the-lockfile)). A Deno project has no restore. |
| uv | `uv sync`, or `uv sync --all-packages` in a uv workspace, so the sync keeps every member's packages. |
| Poetry | `poetry install`, with `--no-root` when Poetry would find no package for the project. |
| PDM | `pdm install` |
| Requirements files | Only the lockfile update: the `pip-compile` or `uv pip compile` command recorded in the compiled file's header, rerun with the options Guget recognizes. Options that upgrade every pin are left out. |
| Cargo | `cargo update --workspace`, then `cargo fetch`, which downloads the crates without building them: no build script runs. Without a `Cargo.lock`, `cargo fetch` alone, which creates it. |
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
or the lockfile for a lockfile update, and `Esc` stops them; see
[while a restore runs](#while-a-restore-runs). Then the status line shows
`✓ Restored web`, `✓ Restored 3 projects`, `✓ Restored Web's LibMan
libraries`, or a failure such as `✗ Restoring web failed; l for logs`.
When the tool is missing, it says `✗ Could not restore` with the project,
followed by `npm is not installed or not on PATH`, for example. The log
panel has the command's output. A successful restore reloads the workspace.
During a save, `r` refuses with `Not restored: wait for the save to finish,
then press r again`.

### Lockfiles after an edit

When an add (`/`), a removal (`d`), or `u`, `a`, `U`, `A`, `v`, `Ctrl+U`, or
`Ctrl+A` change another ecosystem's manifest, Guget writes the edit and shows
it at once, then brings that project's lockfile along in the background, with
the package manager's lockfile-only command, as `guget add`, `update`, and
`remove` do. The keys keep working while it runs, and you can make the next
change: it is saved at once too. The changes made while a lockfile command
runs wait for it, then come along together: each lockfile's moves run as one
command where the tool takes several packages (`npm update alpha beta`), and
each lockfile is updated once for all of them. Five quick `u` presses in one
project run the package manager twice: once for the first change, and once
for the four after it. The rows whose lockfile is waiting or being updated
turn with the spinner, keep the yellow `lock` tag until the lockfile catches
up, and the detail panel says **Updating the lockfile**. The log entry of
each run says which changes it brought along, for example `Brings the
lockfile along for bravo, charlie and delta`, and its status says
`✓ Updated package-lock.json for bravo, charlie and delta`; a change that ran
alone says `✓ Updated react to 19.3.1 (2 files)`, counting the lockfile.

The lockfile-only commands of npm, pnpm, Yarn 1 and 2+, Bun, Cargo, uv, and
Poetry in the table below never write the manifests, so a change can be
saved while one runs. `go mod tidy` and `go get` rewrite `go.mod`, and PDM and
pip-compile were not checked, so a change to such a project waits for its
command in the [queue](#queued-changes). `r` or `R` pressed while a lockfile
update runs starts once it ends.

The lockfile command runs no install scripts and fills no `node_modules` or environment; `r` does
that. Some package managers still load code the project provides to
resolve: pnpm loads the project's `.pnpmfile.cjs`, and the `yarn` on
`PATH` hands the command to the Yarn release that `yarnPath` in
`.yarnrc.yml` (or `yarn-path` in a Yarn 1 `.yarnrc`) names. Guget cannot
leave them out without writing a lockfile the tool would not write, so the
detail panel's **Updating** text names them, for example `pnpm runs the
project's .pnpmfile.cjs to do it`. Opening the workspace still runs none
of them. `Ctrl+U` and `Ctrl+A` run it once per lockfile, at the end of the run,
before the one reload; they start once no lockfile command runs or waits. A .NET project keeps its own flow: the edit waits for
`r`, and nothing runs on its own.

| Lockfile | Command |
| --- | --- |
| `package-lock.json`, `npm-shrinkwrap.json` | `npm install --package-lock-only --ignore-scripts --no-audit --no-fund` |
| `pnpm-lock.yaml` | `pnpm install --lockfile-only` |
| `yarn.lock` (yarn 2 and later) | `yarn install --mode=update-lockfile` |
| `yarn.lock` (yarn 1) | `yarn install --ignore-scripts`. Yarn 1 has no lockfile-only mode, so this also fills `node_modules`. |
| `bun.lock`, `bun.lockb` | `bun install --lockfile-only` |
| `go.sum` | `go mod tidy`, then `go get` for a module guget added that no code imports yet, then `go mod vendor` or `go work vendor` when the module vendors. |
| `Cargo.lock` | `cargo update --workspace` |
| `uv.lock` | `uv lock` |
| `poetry.lock` | `poetry lock`, or `poetry lock --no-update` for a Poetry 1 lockfile. |
| `pdm.lock` | `pdm lock --update-reuse` |
| A requirements file compiled from a `.in` file | The recorded `pip-compile` or `uv pip compile` command, as `r` runs it. |

Gradle's lock update runs the build script and LibMan's restore writes the
library files, so neither runs after an edit; `r` runs them. A project
without a lockfile gets none until `r` restores it. npm, pnpm and Yarn run without
their audit, update-check and telemetry requests; see
[npm](ecosystems/npm.md#restore-and-update-the-lockfile).

The footer shows the command, `Esc` stops it, and the edit stays saved
either way; `Esc` also keeps the lockfile updates that wait from starting,
and the log names their packages. When the command fails, the status line
says so after the edit, for example `✗ react saved, lockfile not updated:
pnpm install failed; l for logs`, or after a removal `✗ left-pad removed,
lockfile not updated: npm install failed; l for logs`. A run that brought
several changes along names each package: `✗ bravo and charlie saved,
lockfile not updated: npm install failed; l for logs`.

### Footer keys

The footer shows the keys that work on the selection. When another
ecosystem's project or row is selected, or the workspace has no .NET projects,
it shows:

| Focus | Keys |
| --- | --- |
| Projects | `tab/↑↓` nav, `enter` packages, `^r` reload, `r/R`, `T` deps, `/` add, `?` help, `q` quit |
| Packages | `u/U` update/all projects, `a/A` stable/all projects, `^u/^a` update shown, `v` version, `d` remove, `o/O` sort/dir, `t/T` deps, `n` notes, `r/R`, `^r` reload, `/` add, `?` help, `q` quit |
| Detail | `tab` focus, `↑↓` scroll, `v` version, `n` notes, `^r` reload, `r/R`, `?` help, `q` quit |

The `r/R` label is `restore/all` whatever is selected: in every ecosystem,
`r` restores the selection and `R` every project.

While a command runs, `q quit` becomes `esc stop · q quit`.

On a NuGet selection, the footer is the one described above for NuGet. The
footer keeps one height, that of the panel with the most hints, as you move
between panels and rows, so the panels do not resize. In a workspace with
several ecosystems, that is the height of the NuGet footer; hints that do not
fit are left out, and `?` help always stays. A terminal under 24 rows has no
room to spare: there the footer takes only the rows the focused panel's hints
need, at most three, and the panels grow or shrink by a row or two as the
focus moves.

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
a package has that name. To find a Maven or Gradle artifact's versions, Guget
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
vulnerabilities. The detail panel lists them under **Warnings**, labelled by
kind, such as `unmaintained`, below any **Vulnerabilities**.

Guget sends OSV a package's name and installed version only when it knows
the package came from the ecosystem's public registry. A package from a
private registry is never sent.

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
**Vulnerabilities not checked** and the reason, such as `Not checked:
registry.example.com is not PyPI`. The row's marker does not change, so a
`✓` row can still be unchecked. An npm dependency without a lockfile has no
installed version to check, and its detail panel says nothing about it.
