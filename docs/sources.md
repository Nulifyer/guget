# Use public and private package sources

Inspect the sources Guget sees for your workspace:

```bash
guget sources --project ./src --format json
```

In the TUI, press `s` to open the sources panel. Source names are the names used
by `search --source`.

This page covers NuGet sources. The other ecosystems use the registries their
own configuration names, such as `.npmrc`, `.cargo/config.toml`, `GOPROXY`
and `GOPRIVATE`, pip's index settings, and Maven's
`settings.xml`. `guget sources` and the TUI's `s` panel list those
registries too; see [other ecosystems' registries](#other-ecosystems-registries).

## Configure a public source

Put a `NuGet.Config` in the workspace directory:

```xml
<?xml version="1.0" encoding="utf-8"?>
<configuration>
  <packageSources>
    <clear />
    <add key="nuget.org" value="https://api.nuget.org/v3/index.json" />
  </packageSources>
</configuration>
```

`<clear />` excludes package sources inherited from parent directories and from
user or machine configuration. It only affects `<packageSources>`. Credentials,
disabled sources, and Package Source Mapping from those files still apply, as
they do for `dotnet restore`. Use `sources` to check the effective Guget view
after changes.

Search that source by its configured name:

```bash
guget search Newtonsoft.Json --project ./src --source nuget.org --format json --timeout 30s
```

HTTP(S) sources need NuGet V3 metadata endpoints for browsing and search. Some sources
support restore but omit optional metadata such as release notes or vulnerability
information. Guget does not support NuGet V2 feeds. A source that answers with
XML, or with a service index that has no V3 resources, gets an error that says
so; use the source's V3 service index, a URL ending in `index.json`.

## Use a private source

Add the source's NuGet V3 service-index URL using the name you want to select:

```xml
<configuration>
  <packageSources>
    <clear />
    <add key="company" value="https://packages.example.com/nuget/v3/index.json" />
    <add key="nuget.org" value="https://api.nuget.org/v3/index.json" />
  </packageSources>
</configuration>
```

Replace the example URL with your source's URL. Guget reads the same credentials
as `dotnet restore`, in this order:

1. An environment variable named `NuGetPackageSourceCredentials_<source name>`
   with the value `Username=<user>;Password=<token>`. The name must match the
   source key exactly, including case on Linux.
2. A `<packageSourceCredentials>` entry for the source in any NuGet
   configuration file, including your user configuration.
3. Credential providers, after the source answers 401 or 403.

When a source redirects a request to another host, such as the storage behind
a feed, that host gets the credentials only if it answers 401, as with
`dotnet restore`.

Keep tokens out of committed files by referencing environment variables from
the configuration. NuGet expands `%NAME%` in every value on all platforms.
`$NAME` is not expanded, and an undefined `%NAME%` stays as written:

```xml
<packageSourceCredentials>
  <company>
    <add key="Username" value="%FEED_USER%" />
    <add key="ClearTextPassword" value="%FEED_TOKEN%" />
  </company>
</packageSourceCredentials>
```

An entry needs both a username and a password, or restore rejects the whole
file. Guget does the same and reports the file. Encrypted `Password` values,
which `dotnet nuget add source` writes on Windows, work only on Windows and
only for the user who encrypted them. Keep passwords and tokens out of command
output you share.

Check metadata access separately from restore:

```bash
guget search Contoso.Core --project ./src --source company --format json --timeout 30s
guget restore --project ./src --file App/App.csproj --interactive
```

The interactive restore command can prompt for authentication. Successful restore
does not establish that Guget's metadata lookup can access the source. For 401/403
errors, see [authentication troubleshooting](troubleshooting.md#private-source-authentication-fails).

When a source fails, Guget names it by its key, warns once for it, and keeps
the other sources' answers. A command or a TUI load asks a source whose service
index failed only once, so a source that does not answer costs one 15-second
request limit. A package that only the failed source may supply is reported as
`source company failed`, not as not found.

Credential providers, such as the Azure Artifacts Credential Provider, run
without prompting. When a provider needs you to sign in, pass `--interactive`
to `list`, `show`, `search`, `add`, or `update`:

```bash
guget search Contoso.Core --project ./src --source company --interactive
```

The provider prints a device code and a sign-in URL on stderr, as
`dotnet restore --interactive` does, and Guget waits until you finish or
`--timeout` passes. Providers cache the token, so later commands need no
prompt until it expires. In the TUI, providers never prompt.

## Azure DevOps feeds

An Azure DevOps feed can have nuget.org as an upstream source. The feed's own
search is slow then, so Guget searches the feed's packages and nuget.org
directly at the same time, and asks the feed about each package found:

- The version shown is the newest one the feed serves, even when nuget.org has
  a newer one.
- A package the feed does not have is left out.
- The download count, and the description when the feed has none, come from
  nuget.org.

nuget.org gets the query without the feed's credentials. A query that package
source mapping names with a pattern other than `*`, such as `Contoso.Secret`
under `Contoso.*`, is not sent to nuget.org. The feed looks it up as an exact
package ID and searches the packages it already holds.

Guget updates only to versions the configured feed serves. A feed can take
hours to pick up a new release from nuget.org, so the TUI also shows the
versions nuget.org has published since the feed's newest one:

- The detail panel says `2.0.0-rc.7 on nuget.org`, `not on corp yet`.
- The version picker lists them as `nuget.org only`. They cannot be selected
  until the feed serves them.

Guget asks nuget.org about a package only when the feed says it took that
package from nuget.org, or when nuget.org's own search found it. Names of
packages published to the feed itself stay private. Press `Ctrl+R` to ask
again.

## Use a proxy

Guget uses the `http_proxy` setting in the `<config>` section of your user
NuGet configuration, as NuGet does, and otherwise the `HTTP_PROXY`,
`HTTPS_PROXY`, and `NO_PROXY` environment variables:

```xml
<configuration>
  <config>
    <add key="http_proxy" value="http://proxy.example.com:8080" />
    <add key="no_proxy" value="*.example.com,localhost" />
  </config>
</configuration>
```

NuGet reads these settings from user configuration files only, not from a
`NuGet.Config` in the workspace or from machine-wide files. `no_proxy` entries
are wildcards matched against the scheme, host, and port of each request.
`http_proxy.user` and `http_proxy.password` apply only on Windows, where the
password is encrypted for the current user. On other platforms NuGet ignores
them too, and Guget warns; put the credentials in the proxy URL instead.

Guget does not support `<clientCertificates>`. It warns for each source that
has one and sends requests to it without a client certificate.

## Restrict packages to sources

Package Source Mapping associates package ID patterns with configured source
names. For example, send `Contoso.*` to a company source and other packages to
nuget.org:

```xml
<configuration>
  <packageSources>
    <clear />
    <add key="company" value="https://packages.example.com/nuget/v3/index.json" />
    <add key="nuget.org" value="https://api.nuget.org/v3/index.json" />
  </packageSources>
  <packageSourceMapping>
    <packageSource key="company">
      <package pattern="Contoso.*" />
    </packageSource>
    <packageSource key="nuget.org">
      <package pattern="*" />
    </packageSource>
  </packageSourceMapping>
</configuration>
```

An exact ID wins over a prefix, and a longer prefix wins over a shorter pattern
or `*`. A `*` ends a prefix wherever it appears, so `Contoso*` and `Contoso.*`
are both prefixes. A mapping entry for a source in a closer configuration file
replaces the entry for that source in files further away. If mapping is
configured and nothing matches a package, Guget has no eligible metadata source
for it. Correct the mapping or source availability rather
than expecting fallback to an unrelated source.

Inspect `patterns` in `guget sources --format json` output for the workspace.
Public-source enrichment is available only when the public source is configured
and eligible for the package. A missing vulnerability notice does not establish
complete audit coverage.

## Vulnerability sources

Guget reports the vulnerabilities that restore's NuGet audit reports. Besides
the vulnerabilities in a source's package metadata, it downloads the
vulnerability data that the `<auditSources>` in NuGet.Config publish:

```xml
<configuration>
  <auditSources>
    <clear />
    <add key="nuget.org" value="https://api.nuget.org/v3/index.json" />
  </auditSources>
</configuration>
```

Audit sources merge across configuration files like package sources, and
`disabledPackageSources` and `packageSourceCredentials` apply to them. With no
audit sources, Guget uses the vulnerability data of the package sources, as
restore does. A source that publishes none adds nothing. An audit source that
publishes none gets a warning, like NU1905 in restore.

The download is the source's whole vulnerability database, a few files that
Guget caches for 30 minutes. It sends no package names, so package source
mapping does not restrict it, as in restore. A private package's name still
goes only to the sources its mapping allows.

Each project's `NuGetAudit`, `NuGetAuditLevel`, and `NuGetAuditSuppress`
settings then apply; see
[find outdated, vulnerable, and deprecated packages](cli.md#find-outdated-vulnerable-and-deprecated-packages).
Guget does not read `NuGetAuditMode`: `list --include-transitive` checks
transitive rows whatever it says.

## Use a local or UNC source

A directory source can coexist with a metadata source:

```xml
<configuration>
  <packageSources>
    <clear />
    <add key="local" value="./packages" />
    <add key="nuget.org" value="https://api.nuget.org/v3/index.json" />
  </packageSources>
</configuration>
```

Relative directory paths resolve from the configuration file. Local directories
and UNC shares appear as `restore-only`. They can supply restore packages but
cannot supply Guget's search or version metadata. This is expected for a local
source, even when restore succeeds.

A package that only local sources supply has no version metadata, so Guget cannot
find its update target. `list --outdated` warns about it and exits 7, or exits 3
when no package in the listing has metadata. `update` without `--version` exits 3. Use
`update --version` to write a version that only a local source has.

## How Guget finds configuration

Guget resolves sources for each project the way `dotnet restore` does, so the
sources list can differ from `dotnet nuget list source` run elsewhere:

- It searches from the project's directory up to the filesystem root and reads
  one file per directory: the first of `nuget.config`, `NuGet.config`, and
  `NuGet.Config`. On Linux other spellings, such as `nuGet.config` or
  `NUGET.CONFIG`, are ignored, as `dotnet` ignores them. On Windows and macOS
  any spelling is read, because their filesystems ignore case by default. A
  `.nuget/NuGet.Config` folder file is not read.
- It then reads the user configuration (`~/.nuget/NuGet/NuGet.Config`, or
  `%APPDATA%\NuGet\NuGet.Config` on Windows, with `DOTNET_CLI_HOME` replacing
  the home directory), additional `*.config` files in the `config` folder next
  to it, and machine-wide files in `NuGet/Config`.
- If the user configuration does not exist, nuget.org is included, because
  `dotnet` creates that file with nuget.org on first use.
- For a source name defined in several files, the file closest to the project
  wins.
- `RestoreSources` in the project or `Directory.Build.props` replaces the
  configured sources, and `RestoreAdditionalProjectSources` adds to them. Guget
  reads these properties without running MSBuild, so it skips conditional
  property groups and entries that use other MSBuild properties.

When projects in the workspace resolve different sources, the sources list
shows all of them, with each source's mapped patterns from every project.
Versions and updates still come from each project's own configuration, as
`dotnet restore` resolves each project alone: a project only gets a package from
a source its own configuration lists and, under its own mapping, maps the
package to. `list` and `update` assess each project separately. The
TUI shows a package's versions only when every project referencing it can
use them, offers search results from the selected project's sources (from any
project's sources in All Projects), and refuses an add when the version comes
from a source the target project cannot use. A version written to a shared
file such as `Directory.Packages.props` must be available from the sources of
every project that takes the package's version from it; see
[update](cli.md#preview-and-apply-an-update).

## Other ecosystems' registries

```bash
guget sources --project ./src --ecosystem npm --format json
guget search zod --project ./src --ecosystem npm --format json
```

For npm, LibMan, Go, Cargo, Python, and Maven/Gradle projects, Guget reads
the registry configuration the package manager reads, and uses the same
registries and credentials to assess, search, list versions, and check a
version before `add`. Each row names the ecosystem, the registry's scope
(an npm scope such as `@corp/*`, or `GOPRIVATE=corp.example/*`), whether it
is the public registry, whether Guget found credentials, and the file or
environment variable that configures it. Credentials themselves are never
shown.

Guget finds credentials where each tool finds them:

- **npm, pnpm, yarn, and bun:** `.npmrc` tokens and passwords (including
  npm's global npmrc), `.yarnrc.yml` for yarn 4, and `bunfig.toml` for bun,
  with `${NAME}` expanded; an unset variable gives no credential. pnpm 11
  and later also read `auth.ini`, the global `config.yaml`,
  `pnpm_config_*` variables, and a `tokenHelper` set in a user-level file.
- **Go:** user names and passwords in a `GOPROXY` URL, and `GOAUTH`
  (`netrc` by default, `git`, or a command).
- **Cargo:** the credential providers Cargo would ask: `cargo:token`
  (`CARGO_REGISTRIES_<NAME>_TOKEN`, `$CARGO_HOME/credentials.toml`, `token`
  in `[registries.<name>]`), `cargo:token-from-stdout`, and provider
  programs. Guget runs a provider program only when it is set in
  `$CARGO_HOME/config.toml` or a `CARGO_*` variable, never from a project's
  own `.cargo/config.toml`. Cargo's built-in OS keyring providers are not
  read.
- **Python:** the index URL, uv's `UV_INDEX_<NAME>_*` variables and
  credential store, Poetry's `POETRY_HTTP_BASIC_<NAME>_*` variables and
  `auth.toml`, PDM's configuration, `.netrc`, and the `keyring` command when
  the tool's settings say to use it.
- **Maven:** `<server>` entries in `~/.m2/settings.xml` and the Maven
  installation's `conf/settings.xml`, matched by repository or mirror ID,
  with `${env.NAME}` expanded. Passwords encrypted with Maven 3's
  `settings-security.xml` are decrypted; Maven 4's encrypted format is not,
  and Guget warns and asks without credentials.
- **Gradle:** the repository's `credentials { }` block or
  `credentials(PasswordCredentials::class)`, with values from literals,
  environment variables, `ORG_GRADLE_PROJECT_*`, or `gradle.properties`.

Credentials go only to their own registry, never to a public registry, and
never across a redirect to another host.

LibMan and Cargo manifests also name where each package comes from: a LibMan
provider (`cdnjs`, `jsdelivr`, or `unpkg`) or a Cargo registry (`crates-io`
for crates.io). `search --source` and `add --source` choose one of those, as
`Ctrl+S` does in the TUI's search; see
[search configured sources](cli.md#search-configured-sources). The other
ecosystems choose a registry from their configuration alone.

A private package's name never reaches a public service. Guget asks only the
registry the package comes from, and checks advisories for public packages
only. The pages for each ecosystem say which files and variables Guget
reads: [npm](ecosystems/npm.md), [LibMan](ecosystems/libman.md),
[Go](ecosystems/go.md), [Cargo](ecosystems/cargo.md),
[Python](ecosystems/python.md), and [Maven/Gradle](ecosystems/maven.md).

## Refresh source information

Press `Ctrl+R` in the TUI after changing source configuration, especially files
outside the opened directory. A reload asks the sources again for packages
whose lookup failed, and for every package when the sources changed, in every
ecosystem. CLI commands reread configuration on each run.

See [project support](project-support.md) for shared configuration and
[troubleshooting](troubleshooting.md) for missing sources or metadata.
