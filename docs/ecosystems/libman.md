# Manage client-side libraries with LibMan

Guget manages the client-side libraries of .NET web projects: the libraries a
LibMan manifest (`libman.json`) restores from cdnjs, jsDelivr, unpkg, or the
file system, and the libraries copied into `wwwroot/lib` with no manifest, as
the ASP.NET Core templates do for Bootstrap and jQuery.

Guget edits `libman.json` itself and leaves downloading the library files to
`libman restore`, which it runs when you ask it to restore. See
[restore library files](#restore-library-files).

## Files Guget reads

| File | What Guget reads |
| --- | --- |
| `libman.json` | `defaultProvider`, `defaultDestination`, and each library's `library`, `provider`, `destination`, `files`, and `fileMappings`. Comments and trailing commas are allowed, as LibMan allows them. |
| `.csproj`, `.fsproj`, `.vbproj` | Marks a folder whose `wwwroot/lib` may hold copied libraries. |
| `wwwroot/lib/*` | Each folder that no `libman.json` destination covers is a vendored library. |
| `.npmrc` | The npm registry used for unpkg, jsDelivr, and vendored libraries. See [npm](npm.md). |

A library's files go where LibMan puts them:

- `defaultDestination` may use `[Name]` and `[Version]`, as LibMan 3.0
  allows: `wwwroot/lib/[Name]` puts jquery in `wwwroot/lib/jquery`. `[Name]`
  is the part of the name after its last `/`, so `@microsoft/signalr` goes to
  `wwwroot/lib/signalr`. LibMan does not expand them in a library's own
  `destination`, and neither does Guget.
- Each `fileMappings` entry copies the files below its `root` (all of them,
  or those its `files` name) into its own `destination`, or into the
  library's when it names none.
- `files` copies those files into the library's destination. With neither
  `files` nor `fileMappings`, every file of the library goes there.

Every one of these folders belongs to the library, so none of them is listed
as a vendored library.

Each library is a package of kind `library`. Its requested and installed
version are the version after the `@` in `"library": "jquery@3.7.1"`, because
`libman.json` pins every library to one version. A library's source is its
provider, or the `defaultProvider` when it names none.

A vendored library is a folder in `wwwroot/lib`, such as
`wwwroot/lib/jquery`. Guget reads its version from the license banner at the
top of its files, such as `/*! jQuery v3.7.1 */`. It looks at `<name>.js`
first, then other unminified JavaScript, then minified JavaScript, then CSS.
A vendored library has the kind `vendored`, and a project with only vendored
libraries has the tool `none`. Guget lists vendored libraries only when the
workspace also has projects of an ecosystem other than NuGet, or when you
pass `--ecosystem libman`.

## Sources and privacy

Each provider is a source. `guget sources --ecosystem libman` and the TUI's
`s` panel list the `defaultProvider` first, then each provider a library
names, with the filesystem provider last.

| Provider | Versions | Search | Update checks |
| --- | --- | --- | --- |
| `cdnjs` | `api.cdnjs.com` | cdnjs's search | `api.cdnjs.com` |
| `jsdelivr` | `data.jsdelivr.com` | npm search at `registry.npmjs.org` | the npm registry `.npmrc` names |
| `jsdelivr`, `gh/owner/repo` | the repository's tags, from `data.jsdelivr.com` | none | `data.jsdelivr.com` |
| `unpkg` | the npm registry `.npmrc` names | npm search at `registry.npmjs.org` | the npm registry `.npmrc` names |
| `filesystem` | none | none | none |

LibMan itself always asks `registry.npmjs.org` for unpkg libraries. Guget asks
the registry your `.npmrc` names instead, so an npm mirror works. The CDNs
need no credentials.

The list of files in one version of a library comes from the provider, at
the addresses LibMan uses: `api.cdnjs.com`, `data.jsdelivr.com`, and
`unpkg.com`. Guget asks for it when an update has files to check and when a
remove has files to delete. See [update a library](#update-a-library) and
[remove a library](#remove-a-library).

Advisories name npm packages. A cdnjs library is checked under the npm
package cdnjs says it publishes the library from (its `autoupdate` source),
such as `@fortawesome/fontawesome-free` for `font-awesome`. When cdnjs takes
the library from a git repository instead, Guget uses a built-in list of
common names that differ (`twitter-bootstrap` is `bootstrap`), or else the
cdnjs name.

cdnjs, jsDelivr, and unpkg serve public packages, so their library names may
reach public services. A vendored folder's name could be private. Guget asks
only the npm registry your `.npmrc` names about it, and sends it to a public
advisory service only after npm's public registry confirms a package by that
name. It reaches cdnjs, jsDelivr, and unpkg only when you ask Guget to add
that folder to `libman.json`: `u` on its row, or `guget add` naming it. See
[bring a copied library under LibMan](#bring-a-copied-library-under-libman).
Opening the project never sends it to them. Filesystem libraries are local
files and are never sent anywhere.

jsDelivr serves only public GitHub repositories, so a `gh/` library's name is
public by the time LibMan can restore it. It is never sent to an advisory
service, since none covers GitHub repositories. When jsDelivr cannot find the
repository, because the name is wrong or the repository is private, it
answers 404, or 500 or 502 with "Couldn't fetch versions". Guget reports each as
"jsDelivr has no GitHub repository", not as a fault to retry. See
[vulnerabilities and privacy](../tui.md#vulnerabilities-and-privacy) for the
advisory rules.

## Search for a library

```bash
guget search bootstrap --project ./src --ecosystem libman --format json
```

Guget searches one provider: the project's `defaultProvider` unless you
choose another source, as Visual Studio's Add Client-Side Library dialog
does. For cdnjs it uses cdnjs's search. For jsDelivr and unpkg, which serve
npm packages, it uses the npm registry's search at `registry.npmjs.org`. A
library whose name matches your query exactly comes first. A project whose
`defaultProvider` is `filesystem`, or that has none, searches cdnjs.

Without `--ecosystem`, `search` and `add` take a name of npm's form, such as
`@popperjs/core`, to the `libman.json` when the workspace has no npm project,
also beside .NET projects. Any other name beside a .NET project is NuGet's
unless `--ecosystem libman` or `--file` says otherwise. cdnjs has no scoped
names: where `defaultProvider` is `cdnjs`, pass `--source jsdelivr` or
`--source unpkg` for one.

In the TUI, press `/` to search and add.

## Add a library

```bash
guget add bootstrap --version 5.3.3 --source unpkg --project ./src --file Web/libman.json --dry-run
```

Each provider is a source: `cdnjs`, `jsdelivr`, or `unpkg`. `--source` and
the TUI's source choice pick one; without one, Guget uses the
`defaultProvider`, or cdnjs when there is none. The version list Guget checks
the version against comes from the same provider. The `filesystem` provider
is not offered, because a filesystem library is a local path that no search
finds. Add one with `libman install <path> --provider filesystem`.

Every LibMan library has the same kind, `library`, so `--kind` has one
choice.

Guget writes the entry that `libman install bootstrap@5.3.3 --provider unpkg
--destination wwwroot/lib/bootstrap` writes, at the end of `libraries`:

```json
{
  "provider": "unpkg",
  "library": "bootstrap@5.3.3",
  "destination": "wwwroot/lib/bootstrap"
}
```

- `provider` is left out when it is the `defaultProvider`. When the file has
  no `defaultProvider`, Guget adds one set to the provider you chose and
  leaves `provider` out, as `libman install` does.
- `destination` is left out when the file has a `defaultDestination`, so the
  files go into that folder, as `libman install` without `--destination`
  does. Otherwise Guget follows the destinations already in the file: when
  `jquery` goes to `wwwroot/lib/jquery/`, `bootstrap` goes to
  `wwwroot/lib/bootstrap/`, trailing slash included. With no pattern to
  follow, it is `wwwroot/lib/<name>`, or `lib/<name>` when the project has no
  `wwwroot` folder. A scoped name loses its `@`: `@microsoft/signalr` goes
  to `wwwroot/lib/microsoft/signalr`.
- `files` is left out, so `libman restore` fetches every file of the library.

To download the files in the same step, pass `--restore`, or press `r` in the
TUI afterward. See [restore library files](#restore-library-files).

Guget keeps the rest of the file as it is: indentation, line endings,
comments, and entries written on one line. `libman install` would rewrite the
whole file with two-space indentation and drop comments.

Guget refuses to add a library already in `libman.json`, from any provider:
LibMan allows one definition of each library and fails with `LIB019`
otherwise. To add a library to a project that has no `libman.json`, run
`libman init` in its folder first. The exception is a library already copied
into `wwwroot/lib`: `add` then adds that copy, as the next section describes,
and creates `libman.json`.

## Bring a copied library under LibMan

The ASP.NET Core MVC and Razor Pages templates copy Bootstrap, jQuery,
jQuery Validation, and jQuery Unobtrusive Validation into `wwwroot/lib` with
no `libman.json`. Guget lists them as vendored and read-only. It can add each
one to `libman.json` as it is, so that it becomes an ordinary library that
`u` updates.

In the TUI, select the vendored row and press `u`. The detail panel says
what `u` will do before you press it. In the CLI, name the library and the
project's `libman.json`, even when the file does not exist yet:

```bash
guget add jquery --ecosystem libman --project ./src --file Web/libman.json --dry-run
```

`guget update jquery` does not change a copy. It exits 4 and prints that command.

Guget then:

1. Takes the folder's name as the library's name, and the version from the
   license banner, such as `/*! jQuery v3.7.1 */`. When no file has a banner,
   choose the version with `v` in the TUI, or pass `--version` to the CLI.
2. Asks cdnjs, jsDelivr, and unpkg for the files of that library at that
   version. The provider whose layout has every file in the folder wins. When
   more than one does, the `defaultProvider` wins, then cdnjs, jsDelivr, and
   unpkg in that order. The templates' `bootstrap/dist/css/...` is npm's
   layout, which jsDelivr and unpkg serve and cdnjs does not.
3. Checks that each file is the provider's, byte for byte. It compares the
   hashes jsDelivr, unpkg, and cdnjs publish, and downloads a file only when
   there is no hash or the hash does not match. A difference in line endings
   alone (CRLF or LF) is ignored, and the result says which files had it.
   A licence or notice file at the top of the folder (`LICENSE`,
   `LICENCE`, `LICENSE-MIT`, `COPYING`, or `NOTICE`, alone or with `.txt`
   or `.md`) that differs is left
   out of `files` instead, so LibMan never writes it and it stays as it is;
   the result says so. The templates ship jQuery's and Bootstrap's licence
   files changed: an added blank line, and an older copyright line.
4. Asks before writing, with Cancel selected: "Add jquery 3.7.1 to
   libman.json from jsdelivr? The files stay as they are." The CLI's
   `--dry-run` shows the change without writing it.
5. Adds an entry whose `files` names exactly the files in the folder, so a
   later `libman restore` adds nothing and changes nothing:

```json
{
  "version": "1.0",
  "defaultProvider": "jsdelivr",
  "libraries": [
    {
      "library": "jquery@3.7.1",
      "destination": "wwwroot/lib/jquery",
      "files": [
        "LICENSE.txt",
        "dist/jquery.js",
        "dist/jquery.min.js",
        "dist/jquery.min.map"
      ]
    }
  ]
}
```

When the project has no `libman.json`, Guget creates it as shown, with the
chosen provider as `defaultProvider`. In an existing file, the entry follows
the file's layout and the same rules as
[add a library](#add-a-library), with `destination` always set to the
folder.

Guget refuses, and changes nothing, when:

- No provider has a library of that name at that version. The folder may
  have been renamed, or the library has another name on the CDNs: press `/`
  to search for it.
- The folder has files that no provider's version has, such as a hand-made
  bundle or two libraries in one folder. Guget names the files.
- A file other than a licence file differs from the provider's copy. Adding
  the library would let a later restore overwrite the edit, so Guget names
  the edited files instead.
- `libman.json` already defines a library of that name.
- A provider that would decide the choice could not be asked: none
  answered, or the one that would come first did not. Guget says
  "couldn't ask every provider"; try again when it answers.

Adopting contacts the CDNs with the folder's name, so Guget does it only for
the row you choose: `Ctrl+U`, `U`, and `guget update` never adopt.

## A library with no version

A `libman.json` entry such as `"library": "jquery"` names no version.
Guget reads the installed files' banner and shows that version. Press `u` to
write it into the entry, as `"jquery@3.7.1"`, after checking that the
installed files are that version's, unedited. Here licence files get no
exception: any file that differs, a licence file included, stops it. `guget add jquery` with the
same `--file` does the same. When no installed file has a banner, choose the
version with `v` or `--version`.

## Remove a library

```bash
guget remove jquery --project ./src --file Web/libman.json --dry-run
```

Guget does what `libman uninstall` does. It deletes the library's entry and
leaves `"libraries": []` when it was the last one. It also deletes the
library's files, and then each folder that deleting them leaves empty, up to
the folder that holds `libman.json`. A file in the destination that the
library did not install, such as one you added, stays, and so does its
folder.

The files are the ones LibMan installs for the entry: its `files` and
`fileMappings` in its destinations, or every file of the library. When the
entry names only files and no globs, Guget needs nothing else. Otherwise it
asks the provider for the list of files in that version, as LibMan does. If
the provider cannot answer, Guget removes nothing and says why; try again
when the provider is reachable. When none of the library's destination
folders exists, there is nothing to delete and no provider is asked.

The deleted files are part of the same change as the `libman.json` edit:
`--dry-run` lists each of them, and if one cannot be deleted, Guget puts back
everything it changed.

A vendored library has no entry to remove. Guget refuses and asks you to
delete its folder, `wwwroot/lib/<name>`.

## Update a library

`u` and `guget update` rewrite `"jquery@3.6.0"` to `"jquery@3.7.1"` and
change nothing else, as `libman update jquery --to 3.7.1` does. They move the
library to its latest stable version:

- cdnjs: the version cdnjs marks as current, which `libman update` also
  installs.
- jsDelivr and unpkg: npm's `latest` tag.

When the entry names files in `files` or `fileMappings`, the new version must
have each of them, as `libman update` requires. Otherwise LibMan refuses the
update with `LIB018`, and Guget refuses it too, naming the missing files and
some of the files the version does have, starting with any that have the
same file name. A glob that matches nothing is not an error, as in LibMan.
Guget gets the version's file list from the provider. It fetches the list
for the latest version while it checks for updates, so `u` does not
wait for it. If the provider cannot answer, Guget does not update the
library.

A jsDelivr GitHub library (`gh/owner/repo@tag`) updates the same way. Its
versions are the repository's tags, as jsDelivr's data API lists them, and
`u` moves it to the newest tag that is not a prerelease.

To choose another version, press `v` in the TUI or run
`guget show jquery --versions --ecosystem libman`. Versions are listed
newest first, following npm's version rules, with prereleases marked.
Versions npm cannot read, such as cdnjs's `1.2.3.4`, come last. A
jsDelivr library's versions come from jsDelivr, with npm's deprecation
messages added when the npm registry answers.

Guget and LibMan disagree on one kind of prerelease. LibMan compares
prerelease tags as text, so it ranks `2.0.0-beta.9` above
`2.0.0-beta.10`. Guget compares the number as a number, as npm and SemVer do,
so `beta.10` is newer.

## Restore library files

LibMan has no lockfile. An edit changes `libman.json` only and runs
nothing; the library files follow when you restore, the way `dotnet restore`
follows a NuGet edit. The TUI's status line ends with `; r restores`, and the
CLI's `lockfilesBehind` lists the project with an empty `lockfile`. The
restore runs:

```bash
libman restore
```

in the folder that holds `libman.json`. `guget add --restore`,
`guget update --restore`, `guget restore`, and the TUI's `r` run it. It needs
the `libman` command on your `PATH`: `dotnet tool install -g
Microsoft.Web.LibraryManager.Cli`. LibMan downloads every library that is
missing or out of date, not only the one you changed. A project with only
vendored libraries has nothing to restore.

`libman restore` does not delete files. A remove deletes the library's files
itself; see [remove a library](#remove-a-library). An update leaves the old
version's files where they are, and when the destination does not change,
`libman restore` writes the new version over them. Guget does not check that
the files on disk match `libman.json`.

## Dependency trees

A LibMan library is a set of files and depends on nothing, so `t` in the TUI
shows no dependencies. `T` and `--include-transitive` list the project's
libraries and vendored libraries, each with its version and no children.

## Limits

- Filesystem libraries can be removed, but not searched, added, updated, or
  listed with versions.
- jsDelivr GitHub libraries cannot be searched; add one with `libman install
  gh/owner/repo@tag --provider jsdelivr`.
- Guget creates `libman.json` only when it adds a copied library to it.

## Troubleshooting

**Guget warns that it couldn't read `libman.json`.** The file is not valid
JSON, even allowing comments and trailing commas. `libman restore` reports
the same problem.

**`libman restore` fails with `LIB022`.** The file has no
`"version"`. LibMan requires one; add `"version": "3.0"`. Guget does not add
it.

**`libman restore` fails with `LIB019`.** The file defines a library twice.
Remove one entry. Guget refuses to add a second one.

**A removed library still shows as vendored.** Files that the library did
not install, or that an older version installed, are still in
`wwwroot/lib`. Delete the folder.

**Guget refuses an update, saying the version does not have a file.** The
library's `files` or `fileMappings` name a file that the new version does
not have, often because it moved. Change the entry to the file's new path
and update again, or choose another version.

**A vendored library shows `?`.** Its files have no banner Guget can read, or
npm has no package with its folder's name. Press `v` to choose its version
and add it to `libman.json`. See
[bring a copied library under LibMan](#bring-a-copied-library-under-libman).

**Guget refuses to add a copied library.** The refusal names the files that
stop it. Files that no provider has usually mean a renamed folder or a
bundle; files that differ mean someone edited them. Either way, a
`libman restore` would not give back what is in the folder.

**unpkg or jsDelivr updates fail but `libman restore` works.** Guget asks the
npm registry your `.npmrc` names, and LibMan asks `registry.npmjs.org`. Check
that your registry serves the package.
