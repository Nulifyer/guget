# Manage Python packages

Guget manages the packages a Python project declares in `pyproject.toml` or
in pip requirements files. It reads manifests, lockfiles, and the tools'
configuration itself, and asks package indexes over HTTP. It runs uv,
Poetry, PDM, or pip-compile only to restore a project, which also updates
its lockfile.

## Which tool Guget follows

Each project belongs to one tool. The tool decides where Guget looks for
packages, how it writes a new dependency, and which command updates the
lockfile:

| The project has | Tool |
| --- | --- |
| `uv.lock` beside `pyproject.toml`, or membership in a uv workspace | uv |
| `poetry.lock` | Poetry |
| `pdm.lock` | PDM |
| no lockfile, but a `[tool.uv]` table | uv |
| no lockfile, but a `[tool.poetry]` table | Poetry |
| no lockfile, but a `[tool.pdm]` table with settings other than `build` or `version` | PDM |
| anything else | pip |
| a `requirements.in` with a compiled `requirements.txt` beside it | pip-tools, or uv when the file's header shows `uv pip compile` |
| no lockfile, and a `requirements*.txt` that `pip-compile` compiled from the `pyproject.toml` | pip-tools |
| a requirements file on its own | pip |

A lockfile wins over a `[tool.*]` table. Guget does not read Pipenv's
`Pipfile`.

## Files Guget reads

| File | What Guget reads |
| --- | --- |
| `pyproject.toml` | `[project]` `name`, `requires-python`, `dependencies`, and `optional-dependencies`; `[dependency-groups]`; `[build-system]` `requires`; `[tool.uv]` `dev-dependencies`, `sources`, `workspace`, `index` (with each index's `ignore-error-codes`), `index-url`, `extra-index-url`, `index-strategy`, `keyring-provider`, `exclude-newer`, `exclude-newer-package`, `default-groups`, and `add-bounds`; `[tool.poetry]` `dependencies` (with `python`), `group.<name>.dependencies`, `dev-dependencies`, and `source`; `[tool.pdm]` `dev-dependencies`, `source`, and `resolution.respect-source-order`; `[tool.setuptools.dynamic]` requirement files. |
| `requirements*.txt`, `*requirements.txt`, and the same names ending in `.in` | Requirement lines, `-i`/`--index-url`, `--extra-index-url`, `-r`/`--requirement`, `-c`/`--constraint`, and `${VAR}` references. See [Included files and constraints](#included-files-and-constraints). |
| Files named by `-r` and `-c` | Whatever their names, as part of the file that includes them. |
| `uv.lock`, `poetry.lock`, `pdm.lock` | The installed version of each package, which index served it (uv and Poetry record this), and the dependency graph. |
| A compiled `requirements.txt` beside a `.in` | The pinned versions, the `# via` lines, and the command in its header. |
| A requirements file `pip-compile` compiled from `pyproject.toml` | The same. Its header names the input, or names none when `pip-compile` took its default (the first of `requirements.in`, `setup.py`, `pyproject.toml`, `setup.cfg` beside it). Output from `setup.py` or `setup.cfg` counts only when the `pyproject.toml` has a `[project]` table. |
| `uv.toml` | Beside the project and at the workspace root, then `UV_CONFIG_FILE`, the user's (`$XDG_CONFIG_HOME/uv/uv.toml`, or `~/.config/uv/uv.toml`), and the system's (`/etc/xdg/uv/uv.toml`, `/etc/uv/uv.toml`). On Windows, `%APPDATA%\uv\uv.toml` and `%ProgramData%\uv\uv.toml`. |
| `.netrc` | `NETRC`, else `~/.netrc`, else `~/_netrc`, for every tool. |
| uv's credentials store | The `credentials.toml` that `uv auth login` writes: in `UV_CREDENTIALS_DIR`, or in `credentials` under uv's data directory (`$XDG_DATA_HOME/uv` or `~/.local/share/uv`; `%APPDATA%\uv` on Windows). uv projects only. |
| Poetry's `config.toml` and `auth.toml` | In `POETRY_CONFIG_DIR`, or Poetry's directory: `$XDG_CONFIG_HOME/pypoetry` or `~/.config/pypoetry` on Linux, `~/Library/Application Support/pypoetry` on macOS, and `%APPDATA%\pypoetry` on Windows. The `http-basic` entries and `keyring.enabled`. |
| PDM's `pdm.toml` and `config.toml` | The project's `pdm.toml` (and the older `.pdm.toml`), then `PDM_CONFIG_FILE` or the user's `config.toml` (`$XDG_CONFIG_HOME/pdm` or `~/.config/pdm` on Linux, `~/Library/Application Support/pdm` on macOS, `%LOCALAPPDATA%\pdm\pdm` on Windows). The `[pypi]` settings and `[pypi.<name>]` sources. |
| `pip.conf` (`pip.ini` on Windows) | The files pip reads, in pip's order: `/etc/xdg/pip/pip.conf`, `/etc/pip.conf`, `~/.pip/pip.conf`, `~/.config/pip/pip.conf` (or under `$XDG_CONFIG_HOME`), `$VIRTUAL_ENV/pip.conf`, then `PIP_CONFIG_FILE`. A `PIP_CONFIG_FILE` that exists replaces the user files, as in pip. Guget reads `index-url`, `extra-index-url`, `keyring-provider`, and `uploaded-prior-to`. |

A `pyproject.toml` without another lockfile takes its only compiled
output as its lockfile, or the one that selects no extras. Each other
output, and every output of a project with `uv.lock`, `poetry.lock`, or
`pdm.lock`, stays a project of its own: an edit of `pyproject.toml` writes
it too, and restoring the `pyproject.toml` reruns its command.

Each dependency's kind is where it is declared: `dependencies`, `optional`
for an extra, `build-system`, or the name of its dependency group, such as
`dev` or `lint`. Poetry's `[tool.poetry.dev-dependencies]` and uv's
`[tool.uv.dev-dependencies]` have the kind `dev`.

A `build-system` requirement is in no lockfile: each build installs the
newest version it allows. Guget treats the project as being at that version,
also for vulnerabilities. `hatchling>=1.20` is therefore not outdated, and
updating every package leaves it as written. `setuptools==70.0.0`, which
keeps the newest version out, updates like any other package.

Guget matches names the way Python tools do, by PEP 503: `Zope.Interface`,
`zope_interface`, and `zope-interface` are one package.

A uv workspace root lists its members in `[tool.uv.workspace]` `members`,
with `exclude` leaving folders out. Members share the root's `uv.lock`. A
dependency written as `{ workspace = true }` in `[tool.uv.sources]` is
another member; Guget shows its version but does not look it up in an
index.

Path, git, and URL dependencies are listed, but Guget does not look them up
or change their versions.

### Included files and constraints

A requirements file can include others, and Guget reads them as pip does:

- `-r FILE` (or `--requirement FILE`) adds FILE's requirements to the
  project. Each one belongs to the file that declares it: Guget changes or
  removes it in that file, and shows that file as its owner.
- `-c FILE` (or `--constraint FILE`) narrows the versions of requirements
  that name the same package. A constraint is not a dependency: a package
  only in a constraints file is not listed. Everything a constraints file
  includes is a constraint too.
- A relative path is relative to the file that names it. A file is read
  once. A file that includes one already being read is a cycle, which Guget
  reports and skips. A file that is missing is reported, and Guget watches
  for it to appear.
- Index options apply to the whole project, whichever file sets them: the
  last `-i` wins, and every `--extra-index-url` adds an index.
- `u` offers the newest version that fits both the requirement and its
  constraints. Guget refuses an update that a constraint rules out, and
  names the constraint. `guget add` refuses a package that an included file
  already lists, and names that file.
- An included file whose name Guget recognizes, such as
  `requirements-dev.txt`, is also a project of its own.

## Sources and authentication

`guget sources --ecosystem pypi` and the TUI's `s` panel list the indexes a
project uses, PyPI first. Each row says which packages the tool takes from
it, whether Guget found credentials, and the file or environment variable
that names it.

Each tool searches its indexes differently, and Guget follows the project's
tool:

- **pip** uses one primary index, which is the file's `-i`, then
  `PIP_INDEX_URL`, then `index-url` in `pip.conf`, then PyPI. It adds every
  extra index from `--extra-index-url`, `PIP_EXTRA_INDEX_URL`, or
  `extra-index-url` in `pip.conf`. pip asks all of them for every package.
- **uv** searches `UV_INDEX`, `UV_EXTRA_INDEX_URL`, the `[[tool.uv.index]]`
  entries (and `[[index]]` in `uv.toml`), and `extra-index-url` first. It
  searches the default index last: `UV_DEFAULT_INDEX`, `UV_INDEX_URL`, an
  index marked `default = true`, `index-url`, or PyPI. uv takes each package
  from the first index that has it. With `index-strategy` (or
  `UV_INDEX_STRATEGY`) set to `unsafe-first-match` or `unsafe-best-match`,
  uv searches every index instead. An index marked `explicit = true` serves
  only the packages that name it in `[tool.uv.sources]`. An index with
  `format = "flat"` is a page of links to files, which Guget reads once and
  filters by package name. An index's `ignore-error-codes` lists the
  statuses that mean the index does not have a package; Guget then moves on
  to the next index, as uv does.
- **Poetry** uses its primary `[[tool.poetry.source]]` entries, or PyPI when
  there are none, then its supplemental sources. An explicit source serves
  only the packages that name it with `source = "..."`.
- **PDM** uses the source named `pypi` (or `PDM_PYPI_URL`, or PyPI) and
  every other `[[tool.pdm.source]]`, then adds the `[pypi.<name>]` sources
  of `pdm.toml` and the user's `config.toml`, unless
  `pypi.ignore_stored_index` is set. A source with the same name in several
  places takes each setting from the first place that sets it. A source
  with `include_packages` serves only the packages that match its patterns;
  one with `exclude_packages` serves every package but those. `${VAR}` in a
  source URL is read from the environment, and `${PROJECT_ROOT}` is the
  project's folder. A `find_links` source is read like uv's flat index.

pip, PDM, and uv's unsafe strategies take each package from whichever
index has the best version, so a package on PyPI with the same name as
your private one can replace it (dependency confusion). Guget marks the
private indexes of such a project in `sources` with "searched together with
PyPI (dependency confusion risk)". Use uv's default strategy, Poetry's
sources, or PDM's `include_packages` or `respect-source-order = true` (in
`[tool.pdm.resolution]`) to tie private packages to their index.

Guget finds an index's credentials where the project's tool finds them,
and uses the first it finds:

1. **The index URL**, as in `https://user:token@pypi.example.com/simple`. A
   requirements file can keep the token out of the file with
   `${PIP_TOKEN}`.
2. **uv:** `UV_INDEX_<NAME>_USERNAME` and `UV_INDEX_<NAME>_PASSWORD` for an
   index with a name. `<NAME>` is the name in upper case, with every
   character other than a letter or digit replaced by `_`: the index
   `corp.private` reads `UV_INDEX_CORP_PRIVATE_PASSWORD`.
3. **Poetry:** `http-basic.<name>` for a source with that name.
   `POETRY_HTTP_BASIC_<NAME>_USERNAME` and `_PASSWORD` come first, with
   `<NAME>` in upper case and `-` replaced by `_`. Then `auth.toml`, then
   `config.toml`, in Poetry's configuration directory. An entry with a
   username and no password leaves the password to the keyring.
4. **PDM:** the source's `username` and `password`, from
   `[[tool.pdm.source]]`, `pdm.toml`, or the user's `config.toml`, and
   `PDM_PYPI_USERNAME` and `PDM_PYPI_PASSWORD` for the source named `pypi`.
5. The rest, in each tool's order:
   - **uv:** `.netrc`, then the store `uv auth login` writes, then the
     keyring when `keyring-provider = "subprocess"` (or
     `UV_KEYRING_PROVIDER`). uv asks the keyring only for an index with a
     username, or one marked `authenticate = "always"`.
   - **pip:** `.netrc`, then the keyring. With `keyring-provider` (or
     `PIP_KEYRING_PROVIDER`) set to `import` or `subprocess`, Guget asks it
     before the first request. With the default, `auto`, Guget asks it only
     after the index answers 401, as pip does. `disabled` turns it off.
   - **Poetry:** the keyring, under `poetry-repository-<name>`, then
     `.netrc`. `keyring.enabled = false` (or `POETRY_KEYRING_ENABLED`) turns
     the keyring off.
   - **PDM:** the keyring, under `pdm-pypi-<name>`, then `.netrc`.

   `.netrc` means the `machine` entry for the index's host, without its
   port, or else the `default` entry. Guget reads `NETRC`, then
   `~/.netrc`, then `~/_netrc`.

The keyring is the `keyring` command on your `PATH`, which Guget runs as
`keyring get`, with the arguments each tool uses. Guget waits 15 seconds
for it at most, reuses its answer for 15 minutes, and never logs it. A
keyring that is missing, locked, or slow counts as no credentials.

An index counts as authenticated in `sources` only when Guget found a
password or token for it. A username alone does not count. With pip's
default `auto` provider, an index whose password is only in the keyring
shows as authenticated after it first answers 401.

Guget sends credentials only to the host of the index they belong to. A
file that the index serves from another host gets only that host's own
`.netrc` `machine` entry, never the index's credentials or the `default`
entry. `sources` shows whether credentials were found, never the
credentials, and errors never include them.

Indexes must speak the simple repository API. Guget asks for the JSON form
(PEP 691) and reads the HTML form (PEP 503) when that is all an index
offers.

### Keep private packages private

A private package's name never reaches PyPI or the OSV advisory service
because of Guget:

- A package locked to a private index, or pinned to one in the manifest, is
  looked up on that index alone.
- When the project can install from a private index and PyPI, and the
  lockfile does not say which one served a declared package, Guget asks the
  indexes in your tool's order and stops at the first that has it, as uv's
  default strategy and Poetry do. Where pip, PDM, or uv's `unsafe-*`
  strategies search every index, Guget asks the private indexes first,
  combines the ones that have the package, and asks PyPI only when none of
  them does.
- Search, and looking up a package the project does not declare yet, ask
  private indexes first. PyPI is asked only when no private index has the
  package.
- The PyTorch index (`download.pytorch.org` and `download-r2.pytorch.org`)
  is public, not private. A package it carries is still looked up on PyPI,
  and the versions of both are combined. The index answers 403 for a
  project it does not carry; when Guget sent no credentials, it reads that
  as "not on this index" and moves on.
- Advisories are checked only for a package known to come from PyPI: the
  lockfile says PyPI served it, or PyPI is the only index the project uses.
  A package no lockfile or pin has is checked at the newest version its
  requirement allows. Every other row says why it was not checked.
- Only a package known to come from PyPI gets a pypi.org link.

## Search for a package

```bash
guget search requests --project ./src --ecosystem pypi --format json
```

In the TUI, press `/` to search and add.

PyPI has no search API, so Guget looks up your query as an exact package
name. It asks the project's indexes, private ones first, and shows the
package from the first index that has it, or nothing. A query that is not a
package name, such as `http client`, is refused. Type the package's full
name.

## Show versions and details

`guget show requests --versions --ecosystem pypi` and the TUI's `v` list a
package's versions newest first, with prereleases marked.

- Yanked versions (PEP 592) are left out, as pip and uv leave them out of a
  new install. A yanked version the project pins with `==` or has installed
  stays, marked with the yank reason.
- The publication date is the index's upload time (PEP 700). An index that
  answers in HTML gives none.
- A project whose index marks it archived, deprecated, or quarantined (PEP
  792) is marked deprecated.

For a package on PyPI, the description, authors, license, home page, and
repository come from PyPI's JSON API. For a package on another index, they
come from the core metadata of the newest release (PEP 658), when the index
publishes it. The repository is where release notes come from.

## Add a package

```bash
guget add requests --version 2.32.3 --project ./src --file pyproject.toml
guget add pytest --version 8.3.3 --kind dev --project ./src --file pyproject.toml
guget add pysocks --version 1.7.1 --kind optional:socks --project ./src --file pyproject.toml
```

`--kind` is `dependencies` (the default), `dev`, the name of a dependency
group, or `optional:<extra>` for an extra. A requirements file takes
`dependencies` only. Guget creates a group or extra that does not exist yet
and names it on stderr. It refuses a new name that reads as a fixed one, such
as `dependancies` or `devDependencies`.

Without `--version`, `add` in a uv, Poetry, or PDM project passes over a
version whose requirements conflict with the ones you declare: with
`click>=8.0,<8.1`, `flask` stops at 2.2.5. It does not check pip projects.
A `pyproject.toml` with no lockfile and no `[tool.uv]`, `[tool.poetry]`, or
`[tool.pdm]` table counts as pip.

Guget writes what the project's tool writes for the same command:

| Tool | Command it matches | What Guget writes |
| --- | --- | --- |
| uv | `uv add requests` | `"requests>=2.32.3"` in `[project]` `dependencies` |
| uv | `uv add --dev pytest` | `"pytest>=8.3.3"` in `[dependency-groups]` `dev` |
| uv | `uv add --optional socks pysocks` | `"pysocks>=1.7.1"` in `[project.optional-dependencies]` `socks` |
| Poetry, with `[project]` dependencies | `poetry add requests` | `"requests (>=2.32.3,<3.0.0)"` in `[project]` `dependencies` |
| Poetry, without them | `poetry add requests` | `requests = "^2.32.3"` in `[tool.poetry.dependencies]` |
| Poetry | `poetry add --group lint ruff` | `"ruff (>=0.6.9,<0.7.0)"` in `[dependency-groups]` `lint`, or `ruff = "^0.6.9"` in `[tool.poetry.group.lint.dependencies]` when the file already uses Poetry's groups and has no `[dependency-groups]` |
| PDM, pip | (none for pip) | `"requests>=2.32.3"` in the same places as uv |
| requirements file | (none) | `requests==2.32.3` |

Details that follow the tools:

- **Names.** uv and Poetry write the normalized name: `uv add Flask_Login`
  writes `flask-login`. Guget does the same for them. For PDM, pip, and
  requirements files, Guget keeps the name as you typed it.
- **uv's `add-bounds`.** When `add-bounds` is set in `[tool.uv]`, `uv.toml`,
  or `UV_ADD_BOUNDS`, Guget writes the bound uv writes: `major` gives
  `>=2.32.3,<3.0.0`, `minor` gives `>=2.32.3,<2.33.0`, and `exact` gives
  `==2.32.3`.
- **uv's `--dev`** goes to `[tool.uv.dev-dependencies]` when the file has it
  and has no `[dependency-groups]` `dev`, as uv does.
- **Order.** In a sorted list, uv puts the new requirement in order, and so
  does Guget. Otherwise it goes at the end. uv writes the list one
  requirement a line. Poetry appends to the list as written. uv puts a new
  group in order when the existing groups are sorted; Poetry adds it last.
- **New tables** go where the tool puts them: after the table they belong
  under, or at the end of the file.
- **Requirements files.** The operator is `==`, unless every versioned line
  uses `>=` or `~=`, which Guget then uses too. The line goes in alphabetical
  order when the file is sorted, above any comments that lead into the next
  line, and otherwise after the last requirement.

Guget keeps the rest of the file as written: comments, quoting, indentation,
and Windows line endings. uv rewrites a file with Windows line endings to
Unix ones; Guget does not.

Guget refuses to add a package when:

- the section already declares it, under any spelling of its name;
- you add an extra to a Poetry project that declares its dependencies in
  `[tool.poetry]`. Poetry adds extras only to
  `[project.optional-dependencies]`;
- the project has no `[project]` table and its tool is not Poetry;
- the target is written in a form Guget cannot add to, such as an inline
  table.

## Remove a package

```bash
guget remove requests --project ./src --file pyproject.toml
```

In the TUI, press `d`. Guget removes the one declaration you chose, the way
`uv remove` and `poetry remove` remove it:

- **uv.** The requirement leaves its list, and a comment above it stays
  with the next item. When no other declaration uses the package, its
  `[tool.uv.sources]` entry goes too, and an empty sources table is
  deleted.
- **Poetry.** The key or list item goes. A Poetry group, or a
  `[dependency-groups]` list, left empty is deleted, with any
  `include-group` that named it. A `[tool.poetry.dependencies]` key that
  refined a `[project]` dependency goes with it. An empty main dependency
  list stays as `[]`.
- **Requirements files.** The line goes, with its continuation lines.
  Comment lines around it stay.

`uv remove` and `poetry remove` remove every declaration of the package in
the section; Guget removes the one you chose, so a package declared twice
under different markers keeps its other declaration.

## Update a package

`u`, `v`, and `guget update` change the version and keep the requirement's
style: `>=2.31` becomes `>=2.32.3`, `==2.31.0` becomes `==2.32.3`, `~=2.31`
becomes `~=2.32.3`, and Poetry's `^2.31` becomes `^2.32.3`. Guget can rewrite
a requirement with one lower bound or pin (`==`, `>=`, `~=`, `^`, `~`, or a
bare Poetry version) and any upper bounds and exclusions beside it, when the
new version still fits them, a wildcard such as `==2.*`, and a lone `===`
pin that names a version. It cannot rewrite `>`, `<` alone, or `===` beside
other clauses. A
local version such as `2.0+cpu` is written only after `==` or `===`, as
PEP 440 allows.

Guget follows PEP 440 as pip's `packaging` library 26 reads it, and as uv
and Poetry choose versions:

- `u` offers the newest final release the project's Python can install,
  past the requirement and across major versions, keeping its style:
  `>=2.0` becomes `>=3.1.0`. A constraints file (`-c`) still limits it,
  because pip refuses any version it rules out. Inside the requirement, with a uv, Poetry, or PDM
  lockfile, `u` is the tool's own update: Guget writes the lockfile and
  the manifest stays as it is.
  A requirement written at a prerelease, such as `>=3.0.0b1`, takes newer prereleases
  until a final release newer than it is published. Other requirements
  take prereleases only when no final release fits that Guget could offer.
  A package that has published only prereleases offers its newest
  prerelease, as pip installs it, even when the requirement names no
  version. `u` never offers a yanked version.
- When the only final release that fits is yanked, `u` offers the
  prerelease, as uv and Poetry pick. pip finds nothing there, because it
  rules out prereleases before it drops yanked versions. Guget does not
  follow pip in this case, whatever the project's tool.
- `==2.31.0` is an ordinary version, not a pin: `pip freeze`, `uv export`,
  and `poetry export` write it for every package. `u`, `Ctrl+U`, and
  `guget update --all` move it without asking, and it keeps its `==`.
  `guget list` reports it with `locked` and `held` both `false`. Write
  `===` to pin a version on purpose.
- A requirement narrowed on purpose is pinned by its range: `~=1.4.2`,
  `~=1.4`, `==1.4.*`, any upper bound such as `<2` or `>=1.2,<2`, and
  Poetry's `~1.2` and `1.2.*`. `u` stays inside it and keeps its form:
  `~=1.4.2` becomes `~=1.4.9`, and `>=1.2,<2` becomes `>=1.9.0,<2`. Going
  past it asks first, as for `===`, and keeps its form: `~=1.4.2` becomes
  `~=2.1.0`, `~=1.4` becomes `~=2.1`, and `==1.4.*` becomes `==2.1.*`. An
  upper bound cannot move past itself; edit it by hand. `Ctrl+U`
  and `guget update --all` move it only inside it. See
  [pinned ranges](../cli.md#pinned-ranges).
- `===2.31.0`, PEP 440's arbitrary equality, is a pin written on purpose.
  It does not hold `u` back either, but `u`, `U`, and `v` ask before
  they move it, from All Projects too, and the moved pin keeps its `===`.
  `Ctrl+U` and `guget update --all` leave it where it is.
  `guget update PACKAGE` asks before it moves one, with `--file` too. Where
  nobody can answer it writes nothing, exits 4, and lists the pin in
  `alsoUpdates`. `--dry-run` plans the move and exits 0. Pass
  `--include-pinned` to say yes in advance. See
  [exact pins](../cli.md#exact-pins).
- `u` also leaves out versions that cannot install on the project's oldest
  Python: the lower bound of `requires-python` in `[project]`, or of
  Poetry's `python` dependency. A version qualifies when one of its files
  has no `Requires-Python` or one that admits that Python. Indexes give
  `Requires-Python` in both the JSON and HTML forms. In
  `guget list --metadata`, `updateTargetCompatibility` is `compatible` when
  the update target's `Requires-Python` admits that Python, and `null` when
  the version states none or the project gives no Python.
- In a project with a uv, Poetry, or PDM lockfile, `u` also leaves out
  versions the rest of the project rules out. See
  [What the rest of the project allows](#what-the-rest-of-the-project-allows).
- The latest stable version is the newest final release that is not yanked,
  whatever the requirement, the project's Python, and the rest of the
  project. A requirement written at a prerelease follows prereleases as for
  `u`.
- With `update-target` set to `stable`, `u` writes the latest stable
  version. See [update target](../settings.md#update-target).
- An installed version that was yanked is marked deprecated, with the
  reason.

### What the rest of the project allows

uv, Poetry, and PDM resolve everything a project declares together, and
refuse an update that no set of versions fits. Guget reads what the newer
versions and the locked packages require, and checks an update against them
before it offers it:

| The update | What `u` does |
| --- | --- |
| needs a version of another package that your own range rules out: flask 3.0.3 needs `click>=8.1.3`, and the project has `click>=8.0,<8.1` | offers the newest flask that the range allows, or nothing |
| goes past what a locked package allows, and no newer version of that package allows more: sphinx-rtd-theme needs `docutils<0.22` | offers the newest docutils it allows, or nothing |
| goes past a range that the project, or another member of the uv workspace, pins the same package to: `ruff~=0.13.1` in one member and `ruff>=0.13` in another | offers the newest ruff inside the range, or nothing |
| needs a package moved that can move: the project has `click==8.0.4` | marks the row `[deps]` and asks to update that package too |

`Ctrl+U` and `guget update --all` move both packages in the last case, and
`--all` prints a line for each update they leave out:

```text
flask (pypi) left unchanged in app: click >=8.0,<8.1 allows flask <2.3.3 only (pyproject.toml)
```

`guget update flask` asks to update that package too, as `u` does; see
[packages that must move too](../cli.md#packages-that-must-move-too).
`v` and `--version` write the version anyway.

Guget leaves out only what is certain. A requirement for some platforms or
extras, a package that `override-dependencies`, `dependency-metadata`, or
PDM's `resolution.overrides` replaces, a project with uv `conflicts`, and a
package whose index does not give its requirements never hold an update
back. Nor does a conflict that runs through several packages. The tool then
decides during the restore, and Guget reports what it refused. pip
requirements files are not checked, because pip resolves them only when it
installs.

A project can refuse releases newer than a date, and Guget leaves those
versions out of what `u` offers and out of the version list, as the tool
does:

- **uv:** `exclude-newer` in `[tool.uv]` or `uv.toml`, or
  `UV_EXCLUDE_NEWER`. It takes a timestamp such as `2026-01-01T00:00:00Z`,
  a date, or an age such as `1 week` or `P7D`. `exclude-newer-package` sets
  a cutoff for one package, or exempts it with `false`.
- **pip:** `uploaded-prior-to` in `pip.conf`, or `PIP_UPLOADED_PRIOR_TO`. It
  takes a date, a timestamp, or `P<n>D`.

A version counts when one of its files was uploaded before the cutoff. A
file with no upload time does not count, so an index that answers in HTML
offers no versions while a cutoff applies.

Advisories come from OSV, for PyPI packages the lockfile pins. The version
picker (`v`) asks OSV about any package known to come from PyPI, by name. See
[Keep private packages private](#keep-private-packages-private).

## Restore and update the lockfile

`r` in the TUI, `guget restore`, and `--restore` on `add`, `update`, and
`remove` sync a `pyproject.toml` project the way its tool's users do, in the
folder that holds the lockfile:

| Tool | Command |
| --- | --- |
| uv | `uv sync`, or `uv sync --all-packages` in a uv workspace, so the sync keeps every member's packages |
| Poetry | `poetry lock`, then `poetry install`, with `--no-root` when the project has no package Poetry would install: no `packages` setting and no module named after the project in its folder or `src/`. Plain `poetry install` fails there after installing the dependencies. `package-mode = false` needs no option. A Poetry 1 lockfile gets `poetry lock --no-update`. |
| PDM | `pdm install` |

Each locks first when the lockfile is missing or behind the manifest, then
installs into the project's environment, building packages that need it,
so restore only a project you trust. Poetry runs its own `poetry lock`
first, which keeps every other locked version, because `poetry install`
refuses a `poetry.lock` the manifest has moved past ("pyproject.toml changed
significantly since poetry.lock was last generated"). Opening a project
runs nothing.

A project with requirements files only, or a `pyproject.toml` whose
lockfile is pip-compile output, gets its lockfile update: the
`pip-compile` or `uv pip compile` command in the compiled file's header,
run in the folder it ran in, with the input and output as written. Guget
reruns it with upgrade options such as `--upgrade` left out, so it
keeps the other pinned versions. It refuses a header that names other files
or options it does not know, because anyone can edit that text. A
requirements file Guget found no compile command for has no restore.

Guget edits manifests itself and runs nothing after an edit. An add, a
removal, or an update, in the TUI or with `guget add`, `update`, or
`remove`, writes the lockfile too, byte for byte as the tool would write it
after the edit:

| Lockfile | Written as |
| --- | --- |
| `uv.lock` | `uv lock` 0.14, as revision 5 |
| `poetry.lock` | `poetry lock` 2, or `poetry lock --no-update` of the Poetry 1.1 to 1.8 that wrote it, keeping the header's Poetry version |
| `pdm.lock` | `pdm lock --update-reuse` 2, as lock version 4.6.0 |
| a pip-tools `.txt` | `pip-compile` 7, run on its `.in` file or `pyproject.toml` |

Guget asks the project's index and runs no tool. `u` inside the
requirement is the tool's own move and changes only the lockfile: `uv lock
--upgrade-package NAME==VERSION`, `poetry update NAME --lock`, or `pdm
update NAME --no-sync`. The environment waits for `r`. Guget never creates
a lockfile that is not there.

When you pick a version with `v` or `--version`, the lockfile takes exactly
that version, even below the locked one. With `idna>=3.6` locked at 3.22,
`guget update idna --version 3.7` writes `idna>=3.7` and locks 3.7. A
requirement that says the version already, `>=3.7` or `==3.*`, stays, as it
does in a Poetry or PDM project when the version is the one the tool's own
update would choose. The
lockfile is the one `uv lock --upgrade-package idna==3.7`, `poetry add
idna==3.7 --lock`, `pdm add idna==3.7 --no-sync`, or `pip-compile
--upgrade-package idna==3.7` writes, except that the requirement stays a
range and does not become `==3.7`. A later `uv lock`, `poetry lock`, `pdm
lock --update-reuse`, or `pip-compile` keeps 3.7.

A package that only other packages require takes the version in the lockfile
alone, when they all allow it. Otherwise uv and PDM get an override
(`override-dependencies`, `[tool.pdm.resolution.overrides]`), and Guget leaves
their lockfile to the restore. Poetry has no override, so Guget refuses.

When a locked package needs a newer version than the one you pick, Guget
leaves the lockfile to the restore and says which: `pdm.lock is left to
restore: lib needs idna >=3.8; restore may keep idna 3.22, which >=3.7
admits`.

Old entries of the lockfile can conflict with an edit, as when a new version
needs a newer release of a locked package. Guget then moves the entries that
do not fit, to the versions the tool's own command above moves them to, and
keeps the others. The log names them: `uv.lock: old entries removed to
resolve: idna, urllib3`. It says nothing when no old entry was in the way, also
when `uv.lock` moves other packages along with the edit.

Guget resolves `uv.lock` again the way uv does, in each fork the lock records
(`resolution-markers`). It leaves `uv.lock` to the restore when the
resolution would split further, or when no versions fit.

For the other three, Guget writes only changes that keep the same packages in
the lockfile. New version ranges, markers, and extras nobody asks for do not
stand in the way. It leaves the lockfile to the restore when:

- an edit brings in a package the lockfile does not have, or drops one it has,
  other than the package you add or remove
- a package that has to move is asked for with extras (`httpx[socks]`) in
  `poetry.lock` or `pdm.lock`
- a package that has to move, or its new version, asks for a pre-release
  (`>=0.43.0dev0`, `==0.46b0`), or the lockfile holds a pre-release while old
  entries are in the way. An upper bound such as `<2.0a0` is fine, unless
  Guget must choose a version and the index has a pre-release in that range
- a package gets a marker made of several conditions, or one Guget cannot
  merge with what other packages say about it
- in `poetry.lock`, a new version requires one package twice for different
  Pythons the project supports, or changes a range written with `~=`, `>`,
  `<=`, or `==1.*`. Before Poetry 2.5 this goes for `!=` too
- in a lockfile of Poetry 1.1 or 1.2, a new version requires other version
  ranges of the same packages, or an added package requires anything. For
  Poetry 1.3 and 1.4 this goes for a version you pick. In any lockfile of
  Poetry 1, it goes for requirements with a marker
- the tool finds no versions either. `pip-compile` keeps an old pin unless
  the conflict names it, so it can fail where the other tools move a package
- in `poetry.lock` or `pdm.lock`, a removed package leaves behind one that
  something else still needs.

All four are left when the version you move to does not run on every Python
the project supports, or when Guget cannot tell which single index the project uses.

It also leaves lockfiles it does not write:

- `uv.lock` older than revision 2, or with `[manifest]`, `[options]`
  other than `exclude-newer`, workspace members, or git, URL, or path
  sources
- `poetry.lock` other than lock version 2.1 of Poetry 2, 2.0 of Poetry 1.3
  to 1.8, or 1.1 of Poetry 1.1 and 1.2; behind the manifest, its Python
  requirement included; with Windows line endings; of Poetry 1 with
  `[project]` dependencies; with a first wheel for a version locked from
  its sdist; and of lock version 1.1, names as the index displays them
  (`PyYAML`) or a pick past a yanked release, which Poetry 1.1 and 1.2
  write differently
- `pdm.lock` older than lock version 4.5.0, with a strategy other than
  `inherit_metadata` alone, locked for several targets, with no recorded
  groups or with a locked group the edit removes, or a change to a
  package locked with extras. A lock of some groups keeps them: an edit
  in another group changes only its `content_hash`.
- pip-compile output with line annotations, or header options other than
  the input, `--output-file`, `--resolver=backtracking`,
  `--generate-hashes`, and, for `pyproject.toml`, `--extra` and
  `--all-extras`; a removal from one that lists packages pip-compile calls
  unsafe, or a move of `pip`, `setuptools`, or `distribute`; and `uv pip
  compile` output
- in pip-compile output, a package added with extras, a change to the
  extras a package is asked for, a removal that leaves a package pinned
  with extras, and, with hashes, a new pin whose files guget cannot list
  as pip does (a local version, files for other Pythons, no sha256)
- pip-compile output of a `pyproject.toml` whose requirements have
  markers or URLs, whose dependencies are dynamic, or that
  pip-compile reads through the build backend (no `[project]` name, or
  `setup.py` or `setup.cfg` input). An edit that leaves the `[project]`
  and `[build-system]` tables as they were leaves such output as it is.

In `pip-compile` output, a `# via` comment can name one package more than a
new `pip-compile` run would, when that package's requirement counted only
while the old file was compiled; the pins are the same.

The status line then says why, as in `pdm.lock is left to restore: pdm.lock
locks for several targets`, and the lockfile stays behind until the
restore above updates it. When the edit was inside the requirement, that
restore makes the move:

| Tool | What the restore runs |
| --- | --- |
| uv | One command, with one `--upgrade-package` per move: `uv sync --upgrade-package NAME==VERSION`. When another requirement rules a version out, once more with `NAME<=VERSION`. |
| Poetry | `poetry update NAME... --lock`, then `poetry lock` and `poetry install`. |
| PDM | `pdm update NAME... --no-sync`, for packages in the default group, then `pdm install`. |

See [lockfiles follow a restore](../tui.md#lockfiles-follow-a-restore).

## Dependency trees

`t` in the TUI lists what a version of a package declares (its
`Requires-Dist`). A requirement that an extra brings in shows the extra as
its kind, once for each extra. Its other environment markers, such as
`python_version < "3.10"`, show as its condition.

`T` and `guget list --include-transitive` read the lockfile:

- **`uv.lock`:** every package the project reaches, through its
  dependencies, every extra, and every dependency group, as `uv tree
  --all-groups` shows them. An extra a dependency asks for, such as
  `requests[socks]`, brings in that extra's dependencies. In a workspace,
  the tree starts at the member you chose.
- **`poetry.lock`** and **`pdm.lock`:** every package reached from the ones
  the project declares, following the extras each requirement asks for.
  For `poetry.lock`, that is what `poetry show --tree` shows.
- **A compiled `requirements.txt`:** the pinned packages, linked by their
  `# via` lines. A package `via -r requirements.in` is direct. `uv pip tree`
  shows a package brought in by an extra, such as PySocks from
  `requests[socks]`, at the top level; Guget shows it under `requests`, as
  the file says.

Lockfiles cover every platform, so the tree can include packages that your
machine does not install.

A project without a lockfile, such as a plain `requirements.txt`, or with one
that does not fit the manifest, gets Guget's estimate, and the title of `T`
ends in `approximate`. Versions an outdated lockfile has are kept where they
still fit. Guget resolves
the requirements itself from the index metadata, without running pip. Each
package gets the newest version that every requirement on it allows,
within the constraints files, the project's `requires-python`, and its
release-age limit. Guget then follows that version's requirements. An
extra is followed only when something asks for it. A requirement whose
marker depends on the platform is followed, so the tree covers every
platform, as a lockfile does. When requirements conflict, Guget moves the
packages that ask for them back to older versions, as the tools do, but it can
settle on another combination, and your machine's Python and platform can
change what pip installs. A lockfile, or a
requirements file compiled with `pip-compile` or `uv pip compile`, gives the
exact tree. Guget asks each project's own indexes, a private one first, so a
private package is never named to PyPI. When no declared package can be
looked up, the project has no tree, and the warning says why.

## Limits

- Pipenv projects are not read.
- `-r` and `-c` lines that name a URL are not followed.
- A constraint with an environment marker, such as
  `rich<14 ; python_version < "3.8"`, is ignored, because Guget cannot tell
  which environment applies. So is a constraint without a version, or one
  that names a URL.
- Guget reads a keyring only through the `keyring` command. It does not
  import Python's keyring library, and does not read uv's preview native
  credential store.
- When a tool searches every index, Guget combines the versions of private
  indexes but never adds PyPI's, so that a private package's name does not
  reach PyPI. It asks PyPI only when no private index has the package. The
  PyTorch index is not private, so PyPI's versions are combined with its. A
  flat index's files are not combined with other indexes either.
- Guget reads only the lower bound of `requires-python`. Poetry's upper
  bounds on `python` are ignored.
- PDM's `strategy.exclude-newer` is not read.
- `pylock.toml` (PEP 751) is not read.
- Path, git, and URL dependencies cannot be updated, but can be removed.
- Dependencies of a package version come from PyPI's JSON API or from core
  metadata (PEP 658). Guget does not download a whole distribution to read
  them, so an index without core metadata cannot show them.
- PDM and pip have no add command for Guget to match. Guget writes their
  `pyproject.toml` the way uv does, without uv's name normalization.
- Guget checks the 16 newest versions of a package against the rest of the
  project. When none of them fits, it offers none.

## Troubleshooting

**A dependency shows "is not on pypi.org".** The package comes from another
index that the project does not name. Add the index with the tool's own
setting, such as `[[tool.uv.index]]`, `[[tool.poetry.source]]`, or
`--extra-index-url` in the requirements file.

**A private index refuses access.** Check that `guget sources` marks the
index as authenticated. If it does not, Guget found no credentials for it.
Put them where the project's tool reads them (see [Sources and
authentication](#sources-and-authentication)), such as a `.netrc` entry for
the index's host. If your tool reads the password from a keyring, check
that `keyring get <service> <username>` prints it in the shell that runs
Guget, and that uv's `keyring-provider` or pip's is not `disabled`. If the
index is marked authenticated and still refuses access, the credentials are
wrong or have expired. The error says which case it is: "credentials
missing" means Guget found none, or a username without a password, and
"credentials refused" means the index rejected the ones it sent.

**An index is limiting requests.** The index answered 429, or a 403 or 503
that says it is rate-limiting. Guget waits and retries, holding its other
requests to that host meanwhile, and names the limit in the error if it
persists. Try again in a few minutes.

**An update says a constraints file rules out the version.** A `-c` file
caps the package below the version you chose. Change the constraint, or
pick a version it allows.

**An index's answer is "not a simple API page".** The URL points somewhere
other than the index's simple API. Most indexes serve it at a path ending in
`/simple/`.

**Search finds nothing.** PyPI has no search API, so Guget looks up the
exact name. Type the package's full name, such as `beautifulsoup4`.

**`t` says the index does not publish metadata.** The index has no PEP 658
core metadata for that version. Upgrade the index server, or read the
package's dependencies on its own page.

**The tree is `approximate`, or says the lockfile is out of date.** The
lockfile is missing or does not fit the manifest. Run `uv lock`, `poetry lock`, or
`pdm lock`, or compile your `requirements.in` with `pip-compile` or `uv pip
compile`.

**`uv lock --locked` or `poetry check --lock` fails after a change.** Guget
left the lockfile to the restore, and the status line said why. Run
`guget restore --file <manifest>`, or the tool's lock command.
