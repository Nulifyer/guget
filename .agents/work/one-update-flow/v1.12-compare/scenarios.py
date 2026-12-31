"""The workspaces and commands. Each S(...) is one scenario:

group, id, title, files, old command, new command (today's docs), and options:
  same=...   what the new binary gets as "the same command" (default: the old command; None skips it)
  net=False  run offline against the loopback feeds of feed.py
  restore=False  do not run dotnet restore on the workspace first
  doc=...    the row or sentence of docs/upgrading.md the scenario checks
Commands run with sh in the workspace root, with guget on the PATH.
"""
SC = []


def S(group, id, title, files, old, new=None, **kw):
    assert not any(s["id"] == id for s in SC), id
    SC.append(dict(group=group, id=id, title=title, files=files, old=old, new=new, **kw))


def proj(refs="", tfm="net10.0", props="", items="", sdk="Microsoft.NET.Sdk"):
    """refs: lines 'Id Version' or 'Id' or raw XML."""
    out = []
    for r in filter(None, (l.strip() for l in refs.splitlines())):
        if r.startswith("<"):
            out.append("    " + r)
        else:
            id, _, v = r.partition(" ")
            out.append(f'    <PackageReference Include="{id}"' + (f' Version="{v}"' if v else "") + " />")
    tag = ("TargetFrameworks" if ";" in tfm else "TargetFramework")
    return (f'<Project Sdk="{sdk}">\n  <PropertyGroup>\n    <{tag}>{tfm}</{tag}>\n{props}  </PropertyGroup>\n'
            f'  <ItemGroup>\n' + "\n".join(out) + f'\n  </ItemGroup>\n{items}</Project>\n')


def ref(path):
    return f'  <ItemGroup>\n    <ProjectReference Include="{path}" />\n  </ItemGroup>\n'


def central(pins, extra="", props=""):
    lines = "\n".join(f'    <PackageVersion Include="{a}" Version="{b}" />' for a, b in (l.split(" ", 1) for l in pins.strip().splitlines()))
    return ("<Project>\n  <PropertyGroup>\n    <ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>\n"
            f"{props}  </PropertyGroup>\n  <ItemGroup>\n{lines}\n{extra}  </ItemGroup>\n</Project>\n")


def buildprops(body):
    return f"<Project>\n{body}</Project>\n"


def config(*sources):
    """sources: feed names of feed.py, 'down', or 'folder'."""
    lines = []
    for s in sources:
        url = "/w/feeds/folder" if s == "folder" else f"http://127.0.0.1:8099/{s}/index.json"
        extra = "" if s == "folder" else ' protocolVersion="3" allowInsecureConnections="true"'
        lines.append(f'    <add key="{s}" value="{url}"{extra} />')
    return ('<?xml version="1.0" encoding="utf-8"?>\n<configuration>\n  <packageSources>\n    <clear />\n'
            + "\n".join(lines) + "\n  </packageSources>\n</configuration>\n")


def off(files, *sources):
    return {"nuget.config": config(*(sources or ("main",))), **files}


APP, LIB = "App/App.csproj", "Lib/Lib.csproj"
DPP, DBP = "Directory.Packages.props", "Directory.Build.props"
J = " --format json"
LOOP = ("for p in $(guget list --outdated --format '{{.package}}' | sort -u); do "
        "guget update \"$p\" --latest --all || echo \"exit $? for $p\"; done")

# ---------------------------------------------------------------- C. baseline shapes
SL = "Microsoft.SourceLink.GitHub"
LOCK = "    <RestorePackagesWithLockFile>true</RestorePackagesWithLockFile>\n"
SHAPES = {
    "plain": ("Serilog", "4.0.0", {APP: proj("Serilog 3.1.1\nNewtonsoft.Json 13.0.1")}),
    "cpm": ("Serilog", "4.0.0", {DPP: central("Serilog 3.1.1\nNewtonsoft.Json 13.0.1"),
                                 APP: proj("Serilog\nNewtonsoft.Json"), LIB: proj("Serilog")}),
    "property": ("Serilog", "4.0.0", {DBP: buildprops("  <PropertyGroup>\n    <SerilogVersion>3.1.1</SerilogVersion>\n  </PropertyGroup>\n"),
                                      APP: proj("Serilog $(SerilogVersion)\nNewtonsoft.Json 13.0.1")}),
    "override": ("Serilog", "4.0.0", {DPP: central("Serilog 3.1.1\nNewtonsoft.Json 13.0.1"),
                                      APP: proj('<PackageReference Include="Serilog" VersionOverride="3.0.1" />\nNewtonsoft.Json'), LIB: proj("Serilog")}),
    "multitfm": ("Microsoft.Extensions.Logging", "10.0.5", {APP: proj(
        "Serilog 3.1.1\n"
        "<PackageReference Include=\"Microsoft.Extensions.Logging\" Version=\"8.0.0\" Condition=\"'$(TargetFramework)' == 'net8.0'\" />\n"
        "<PackageReference Include=\"Microsoft.Extensions.Logging\" Version=\"10.0.0\" Condition=\"'$(TargetFramework)' == 'net10.0'\" />",
        tfm="net8.0;net10.0")}),
    "exact": ("Serilog", "4.0.0", {APP: proj("Serilog [3.1.1]\nNewtonsoft.Json 13.0.1")}),
    "float": ("Serilog", "4.0.0", {APP: proj("Serilog 3.*\nNewtonsoft.Json 13.0.1")}),
    "lock": ("Serilog", "4.0.0", {APP: proj("Serilog 3.1.1\nNewtonsoft.Json 13.0.1", props=LOCK)}),
    "linked": ("Serilog", "4.1.0", {APP: proj("Serilog 4.0.0\nNewtonsoft.Json 13.0.1", items=ref("../Lib/Lib.csproj")), LIB: proj("Serilog 3.1.1")}),
    "metadata": (SL, "10.0.200", {APP: proj(
        f'<PackageReference Include="{SL}" Version="8.0.0" PrivateAssets="all" IncludeAssets="runtime; build; native; contentfiles; analyzers" />\n'
        '<PackageReference Include="Serilog">\n<Version>3.1.1</Version>\n<PrivateAssets>all</PrivateAssets>\n</PackageReference>')}),
    "global": (SL, "10.0.200", {DPP: central("Serilog 3.1.1", extra=f'    <GlobalPackageReference Include="{SL}" Version="8.0.0" />\n'), APP: proj("Serilog")}),
}
for n, (P, V, files) in SHAPES.items():
    def c(id, title, old, new=None, **kw):
        S("C", f"C-{n}-{id}", title, files, old, new, **kw)
    c("list", "list", "guget list")
    c("list-json", "list, JSON", "guget list" + J)
    c("outdated", "list --outdated", "guget list --outdated")
    c("outdated-json", "list --outdated, JSON", "guget list --outdated" + J)
    c("update-dry", "update PACKAGE, dry run", f"guget update {P} --latest --all --dry-run", f"guget update {P} --dry-run")
    c("update-dry-json", "update PACKAGE, dry run, JSON", f"guget update {P} --latest --all --dry-run" + J, f"guget update {P} --dry-run" + J)
    c("update", "update PACKAGE", f"guget update {P} --latest --all", f"guget update {P}")
    c("update-json", "update PACKAGE, JSON", f"guget update {P} --latest --all" + J, f"guget update {P}" + J)
    c("update-file", "update PACKAGE --file App", f"guget update {P} --latest --file {APP}" + J, f"guget update {P} --file {APP}" + J)
    c("update-version", "update PACKAGE --version", f"guget update {P} --version {V} --all" + J, f"guget update {P} --version {V}" + J)
    c("bulk-dry", "bulk update, dry run", "guget update --all --dry-run" + J, "guget update --dry-run" + J)
    c("bulk", "bulk update (a v1.12.0 script loops over list)", LOOP, "guget update")
    c("add-dry", "add, dry run", f"guget add Dapper --version 2.1.66 --file {APP} --dry-run", f"guget add Dapper --file {APP} --dry-run")
    c("add", "add, JSON", f"guget add Dapper --version 2.1.66 --file {APP}" + J, f"guget add Dapper --file {APP}" + J)
    c("remove-dry", "remove, dry run", f"guget remove {P} --all --dry-run", f"guget remove {P} --dry-run")
    c("remove", "remove, JSON", f"guget remove {P} --all" + J, f"guget remove {P}" + J)

# ---------------------------------------------------------------- B. the four cases of the ledger finding
for id, title, files, cmd, rec, kw in [
    ("range-top", "bounded range with nothing newer inside", {APP: proj("Polly [7.2.4,8.0.0)")}, "Polly --latest --all", "Polly", {}),
    ("range-inside", "bounded range with newer inside and newer past it", {APP: proj("Polly [7.0.0,8.0.0)")}, "Polly --latest --all", "Polly", {}),
    ("range-pinned", "the same range with --include-pinned", {APP: proj("Polly [7.0.0,8.0.0)")}, "Polly --latest --all --include-pinned", "Polly --include-pinned", {}),
    ("range-version", "--version past the range", {APP: proj("Polly [7.0.0,8.0.0)")}, "Polly --version 8.5.0 --all", "Polly --version 8.5.0", {}),
    ("range-version-inside", "--version inside the range", {APP: proj("Polly [7.0.0,8.0.0)")}, "Polly --version 7.2.3 --all", "Polly --version 7.2.3", {}),
    ("central-common", "central version with no newer version common to its projects", off(
        {DPP: central("Cmp.A 1.1.0"), APP: proj("Cmp.A"), LIB: proj("Cmp.A"), "Lib/nuget.config": config("small")}),
     "Cmp.A --latest --all", "Cmp.A", dict(net=False)),
    ("central-common-file", "the same with --file App", off(
        {DPP: central("Cmp.A 1.1.0"), APP: proj("Cmp.A"), LIB: proj("Cmp.A"), "Lib/nuget.config": config("small")}),
     f"Cmp.A --latest --file {APP}", f"Cmp.A --file {APP}", dict(net=False)),
    ("float-beside", "float beside a project that can move, --include-pinned", {APP: proj("Serilog 3.*"), LIB: proj("Serilog 3.1.1")},
     "Serilog --latest --all --include-pinned", "Serilog --include-pinned", {}),
    ("float-beside-plain", "the same without --include-pinned", {APP: proj("Serilog 3.*"), LIB: proj("Serilog 3.1.1")},
     "Serilog --latest --all", "Serilog", {}),
    ("files-lack", "several --file, one lacks the package", {APP: proj("Serilog 3.1.1"), LIB: proj("Dapper 2.1.35")},
     f"Serilog --latest --file {APP} --file {LIB}", f"Serilog --file {APP} --file {LIB}", {}),
]:
    S("B", f"B-{id}", title, files, f"guget update {cmd}" + J, f"guget update {rec}" + J, **kw)
    S("B", f"B-{id}-text", title + ", text", files, f"guget update {cmd}", f"guget update {rec}", **kw)

# ---------------------------------------------------------------- D. target frameworks
EF, LOG, HTTP, SQL = "Microsoft.EntityFrameworkCore", "Microsoft.Extensions.Logging", "Microsoft.Extensions.Http", "Microsoft.Data.SqlClient"
FW = {
    "net6": {APP: proj(f"{EF} 6.0.0\n{LOG} 6.0.0\n{HTTP} 6.0.0\n{SQL} 5.1.0\nSerilog 3.1.1\nDapper 2.1.35", tfm="net6.0")},
    "ns20": {APP: proj(f"{EF} 3.1.0\n{LOG} 6.0.0\n{HTTP} 6.0.0\n{SQL} 5.1.0\nSerilog 3.1.1\nDapper 2.1.35", tfm="netstandard2.0")},
    "net8net6": {APP: proj(f"{EF} 6.0.0\n{LOG} 6.0.0\n{HTTP} 6.0.0\n{SQL} 5.1.0\nSerilog 3.1.1\nDapper 2.1.35", tfm="net8.0;net6.0")},
    "net8": {APP: proj(f"{EF} 8.0.0\n{LOG} 8.0.0\n{HTTP} 8.0.0\n{SQL} 5.1.0\nSerilog 3.1.1\nDapper 2.1.35", tfm="net8.0")},
}
for n, files in FW.items():
    def d(id, title, old, new=None, **kw):
        S("D", f"D-{n}-{id}", title, files, old, new, **kw)
    d("outdated", "list --outdated", "guget list --outdated" + J)
    d("outdated-stable", "list --outdated --update-target stable", "guget list --outdated --update-target stable" + J)
    d("bulk", "bulk update", LOOP, "guget update")
    for p, short in ((EF, "ef"), (LOG, "logging"), (HTTP, "http"), (SQL, "sqlclient")):
        d(f"update-{short}", f"update {p}", f"guget update {p} --latest --all" + J, f"guget update {p}" + J)
        d(f"include-{short}", f"update {p}, with what it needs", f"guget update {p} --latest --all" + J, f"guget update {p} --include-needed" + J, same=None)
    d("stable-ef", f"update {EF} to the latest stable", f"guget update {EF} --latest-stable --all" + J, f"guget update {EF} --update-target stable --include-needed" + J)
ONE = {"net6": "net6.0", "ns20": "netstandard2.0", "net8net6": "net8.0;net6.0", "net8": "net8.0"}
for n, t in ONE.items():
    for p, short, v in ((EF, "ef", {"ns20": "3.1.0", "net8": "8.0.0"}.get(n, "6.0.0")), (LOG, "logging", "6.0.0"), (SQL, "sqlclient", "5.1.0")):
        S("D", f"D-{n}-alone-{short}", f"{p} as the only package of a {t} project", {APP: proj(f"{p} {v}", tfm=t)},
          f"guget update {p} --latest --all" + J, f"guget update {p}" + J)
for n, t in ONE.items():
    S("D", f"D-{n}-add-ef", f"add {EF} to a {t} project", {APP: proj("Dapper 2.1.35", tfm=t)},
      f"guget add {EF} --latest-compatible --file {APP}" + J, f"guget add {EF} --file {APP}" + J)

# ---------------------------------------------------------------- A. every row of docs/upgrading.md
P1 = {APP: proj("Serilog 3.1.1")}
P2 = {APP: proj("Serilog 3.1.1"), LIB: proj("Serilog 3.1.1")}


def A(id, title, doc, files, old, new=None, **kw):
    S("A", "A-" + id, title, files, old, new, doc=doc, **kw)


PROP = {DBP: buildprops("  <PropertyGroup>\n    <CmpVersion>1.0.0</CmpVersion>\n  </PropertyGroup>\n")}
IMPORTED = {DBP: buildprops('  <ItemGroup>\n    <PackageReference Include="Serilog" Version="3.1.1" />\n  </ItemGroup>\n'),
            APP: proj("Dapper 2.1.35"), LIB: proj()}
NPM = {**P1, "web/package.json": '{\n  "name": "web",\n  "dependencies": { "cmp-js": "^1.0.0" }\n}\n'}
NPMOFF = off({APP: proj("Cmp.A 1.0.0"), "web/package.json": '{\n  "name": "web",\n  "dependencies": {\n    "cmp-js": "1.0.0"\n  }\n}\n',
              "web/.npmrc": "registry=http://127.0.0.1:8099/npm/\n"})
T = "Update"
# top of the page
A("eco-update", "bulk update beside a package.json", "`guget update` in a .NET repository now also edits its `package.json`", NPMOFF, LOOP, "guget update", net=False)
A("eco-nuget", "the same kept to NuGet", "To keep a script on NuGet, pass `--ecosystem nuget`", NPMOFF, LOOP, "guget update --ecosystem nuget", same=None, net=False)
A("eco-env", "the same with GUGET_ECOSYSTEMS", "or `GUGET_ECOSYSTEMS=nuget`", NPMOFF, LOOP, "GUGET_ECOSYSTEMS=nuget guget update", same=None, net=False)
A("eco-list", "list beside a package.json", "Every ecosystem is on", NPMOFF, "guget list" + J, "guget list --ecosystem nuget" + J, net=False)
A("search-net", "search with only .NET projects", "It searches NuGet as before when only .NET projects are found", P1, "guget search Serilog" + J)
A("search-root", "search with a .NET project in the workspace directory", "or when the workspace directory itself has a .NET project and no other",
  off({"App.csproj": proj("Cmp.A 1.0.0"), "web/package.json": '{"name": "web"}\n'}), "guget search Cmp" + J, net=False)
A("search-mixed", "search in a mixed repository", "when several ecosystems could be meant, `search` asks, or exits 4 with no terminal", NPMOFF, "guget search Cmp" + J, "guget search Cmp --ecosystem nuget" + J, net=False)
A("search-form", "search for a name of another ecosystem's form", "is no longer sent to the NuGet sources",
  off({"App.csproj": proj("Cmp.A 1.0.0")}), "guget search org.example:cmp" + J, "guget search org.example:cmp --ecosystem nuget" + J, net=False)
A("flags", "flags of each command", "`list`, `show`, `search`, `sources`, `remove`, and `restore` take the flags they took in v1.12.0", P1,
  "for c in list show search sources add update remove restore config; do echo \"$c: $(guget help $c | grep -oE '^ +(-[a-z], )?--[a-z-]+' | grep -oE -- '--[a-z-]+' | sort -u | tr '\\n' ' ')\"; done", restore=False)
A("sources", "sources", "`sources` takes the flags it took", P1, "guget sources" + J)
A("restore", "restore --all", "`restore` takes the flags it took", P1, "guget restore --all" + J, "guget restore" + J, restore=False)
A("settings", "a settings file v1.12.0 wrote", "It keeps your settings file", {**P1, "config.toml": 'theme = "nord"\nsort = "available:desc"\nmouse = false\nupdate-check = false\nupdate-target = "stable"\n'},
  "export GUGET_CONFIG=$PWD/config.toml; guget config show" + J, restore=False)
# --latest-stable
NET8EF = {APP: proj(f"{EF} 8.0.0", tfm="net8.0")}
A("ls-gone", "update --latest-stable", "wrote the latest stable version even when the project could not use it. `update` now exits 1 with `unknown flag --latest-stable`", NET8EF, f"guget update {EF} --latest-stable --all" + J, f"guget update {EF}" + J)
A("ls-version", "one version, whatever the project can use", "`--version VERSION`", NET8EF, f"guget update {EF} --latest-stable --all" + J, f"guget update {EF} --version 11.0.1" + J, same=None)
A("ls-stable", "the direct replacement", "`--update-target stable`", NET8EF, f"guget update {EF} --latest-stable --all" + J, f"guget update {EF} --latest --update-target stable --all" + J, same=None)
# failed and now work
W = "Commands that failed and now work: "
A("work-novf", "update PACKAGE, no version flag", W + "`update PACKAGE` with no version flag", P1, "guget update Serilog --all" + J)
A("work-noscope", "update PACKAGE, no scope", W + "`update PACKAGE` and `restore` with no `--file` or `--all`", P2, "guget update Serilog --latest" + J)
A("work-restore", "restore, no scope", W + "`update PACKAGE` and `restore` with no `--file` or `--all`", P1, "guget restore" + J, restore=False)
A("work-add-one", "add with no --file, one project", W + "`add PACKAGE` with no `--file`", P1, "guget add Dapper --version 2.1.35" + J)
A("work-add-two", "add with no --file, two projects", W + "`add PACKAGE` with no `--file`", P2, "guget add Dapper --version 2.1.35" + J)
A("work-remove-one", "remove with no scope, one project", W + "`remove PACKAGE` with no `--file` or `--all`", P1, "guget remove Serilog" + J)
A("work-remove-two", "remove with no scope, two projects", W + "`remove PACKAGE` with no `--file` or `--all`", P2, "guget remove Serilog" + J)
A("work-bulk", "update with no package", W + "`update` with no package", P1, "guget update" + J)
A("work-add-novf", "add with no version flag", W + "`add PACKAGE` with no version flag, or with `--latest`", P1, f"guget add Dapper --file {APP}" + J)
A("work-add-latest", "add --latest", W + "`add PACKAGE` with no version flag, or with `--latest`", P1, f"guget add Dapper --latest --file {APP}" + J)
A("work-property", "a version a property sets", W + "`update` of a version that a property sets", SHAPES["property"][2], "guget update Serilog --latest --all" + J, "guget update Serilog" + J)
A("work-tfm", "one version per target framework", W + "`update` of a package with one version per target framework", SHAPES["multitfm"][2], f"guget update {LOG} --latest --all" + J, f"guget update {LOG}" + J)
A("work-transitive", "a vulnerable transitive package", W + "`update` of a package that no project references directly", off({APP: proj("Cmp.UsesVuln 1.0.0")}), "guget update Cmp.Vuln --latest --all" + J, "guget update Cmp.Vuln" + J, net=False)
PINS = off({DPP: central("Cmp.Top 1.0.0\nCmp.Base 1.0.0", props="    <CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled>\n"), APP: proj("Cmp.Top")})
A("work-pin", "a central version that pins a transitive package", W + "`update` of a package that no project references directly", PINS, "guget update Cmp.Base --latest --all" + J, "guget update Cmp.Base" + J, net=False)
# hold back
H = "Updates that hold back: "
NEED = off({APP: proj("Cmp.Top 1.0.0\nCmp.Base 1.0.0")})
A("hold-needs", "an update that needs another package moved", H + "An update that needs other packages moved too no longer writes the one package alone", NEED, "guget update Cmp.Top --latest --all" + J, "guget update Cmp.Top --include-needed" + J, net=False)
A("hold-float", "a floating version", H + "A floating version such as `2.8.*` stays as it is", {APP: proj("Dapper 2.0.*")}, "guget update Dapper --latest --all" + J, "guget update Dapper --include-pinned" + J)
A("hold-range", "a range with an upper bound", H + "`[7.0.0,8.0.0)` becomes `[7.7.3,8.0.0)`, where v1.12.0 wrote `8.25.0`", {APP: proj("Polly [7.0.0,8.0.0)")}, "guget update Polly --latest --all" + J, "guget update Polly" + J)
A("hold-range-npgsql", "a range with an upper bound, Npgsql", H + "`[7.0.0,8.0.0)` becomes `[7.7.3,8.0.0)`", {APP: proj("Npgsql [7.0.0,8.0.0)")}, "guget update Npgsql --latest --all" + J, "guget update Npgsql" + J)
JWT = "System.IdentityModel.Tokens.Jwt"
A("hold-range-jwt", f"a range with an upper bound, {JWT}", H + "`[7.0.0,8.0.0)` becomes `[7.7.3,8.0.0)`, where v1.12.0 wrote `8.25.0`", {APP: proj(f"{JWT} [7.0.0,8.0.0)")}, f"guget update {JWT} --latest --all" + J, f"guget update {JWT}" + J)
A("hold-dropped", "a version that dropped its build for the project's .NET", H + "A `net8.0` project gets a 10.x `Microsoft.Extensions` package where v1.12.0 offered 11.x", {APP: proj(f"{LOG} 8.0.0", tfm="net8.0")}, f"guget update {LOG} --latest --all" + J, f"guget update {LOG}" + J)
LINKFW = {APP: proj(f"{LOG} 8.0.0", items=ref("../Lib/Lib.csproj")), LIB: proj(f"{LOG} 8.0.0", tfm="net8.0")}
A("hold-linked", "projects linked by ProjectReference", H + "projects linked by `ProjectReference` move to one version they can all use", LINKFW, f"guget update {LOG} --latest --all" + J, f"guget update {LOG}" + J)
# lockfiles
K = "Lockfiles: "
LK = SHAPES["lock"][2]
A("lock-update", "update with a packages.lock.json", K + "Guget updates an existing `packages.lock.json` itself", LK, "guget update Serilog --latest --all" + J, "guget update Serilog" + J)
A("lock-add", "add with a packages.lock.json", K + "`add` and `remove` give it an `update lockfile` row in `changes` too", LK, f"guget add Dapper --version 2.1.35 --file {APP}" + J)
A("lock-remove", "remove with a packages.lock.json", K + "`add` and `remove` give it an `update lockfile` row in `changes` too", LK, "guget remove Serilog --all" + J)
A("lock-behind", "a lockfile Guget cannot write (folder feed only)", K + "A lockfile it leaves to a restore is in the new `lockfilesBehind` array", off({APP: proj("Cmp.A 1.0.0", props=LOCK)}, "folder"), "guget update Cmp.A --version 1.1.0 --all" + J, net=False)
# update table
U = "Update: "
PINONE = {APP: proj("Serilog [3.1.1]"), LIB: proj("Serilog 3.1.1")}
A("up-pin-all", "--all with an exact pin in one project", U + "`--all` with an exact pin such as `[1.0.0]` in one project", PINONE, "guget update Serilog --latest --all" + J, "guget update Serilog --all --include-pinned" + J)
A("up-pin-all-file", "the other project alone", U + "`--file` updates the other projects alone", PINONE, f"guget update Serilog --latest --file {LIB}" + J)
A("up-pin-dry", "--dry-run --file for an exact pin", U + "`--dry-run --file` for a project with an exact pin", PINONE, f"guget update Serilog --latest --dry-run --file {APP}" + J)
A("up-pin-file", "--file for an exact pin, no dry run", U + "`--dry-run --file` for a project with an exact pin", PINONE, f"guget update Serilog --latest --file {APP}" + J)
A("up-prop", "a version from an MSBuild property", U + "A version from an MSBuild property", off({**PROP, APP: proj("Cmp.A $(CmpVersion)")}), "guget update Cmp.A --latest --all" + J, "guget update Cmp.A" + J, net=False)
SHAREDP = off({**PROP, APP: proj("Cmp.A $(CmpVersion)\nCmp.B $(CmpVersion)")})
A("up-prop-shared", "a property two packages use", U + "When other packages use it, exit 4 and those packages in `alsoUpdates`", SHAREDP, "guget update Cmp.A --latest --all" + J, "guget update Cmp.A --include-needed" + J, net=False)
A("up-prop-version", "--version with a property two packages use", U + "`--version` with a version from an MSBuild property", SHAREDP, "guget update Cmp.A --version 1.1.0 --all" + J, net=False)
A("up-files-lack", "several --file, one lacks the package", U + "Several `--file` projects, where one does not have the package", {APP: proj("Serilog 3.1.1"), LIB: proj("Dapper 2.1.35")}, f"guget update Serilog --latest --file {APP} --file {LIB}" + J)
DL = '  <ItemGroup>\n    <PackageDownload Include="Serilog" Version="[3.1.1]" />\n  </ItemGroup>\n'
DLONLY = {APP: proj("Dapper 2.1.35", items=DL)}
A("up-download", "a package that is only a PackageDownload", U + "A package a project has only as a `PackageDownload`", DLONLY, "guget update Serilog --latest --all" + J)
CPM2 = SHAPES["cpm"][2]
A("up-central-file", "--file for one of several projects that share a central version", U + "`--file` for one of several projects that share a central version", CPM2, f"guget update Serilog --latest --file {APP}" + J)
NOCOMMON = off({DPP: central("Cmp.A 1.1.0"), APP: proj("Cmp.A"), LIB: proj("Cmp.A"), "Lib/nuget.config": config("small")})
A("up-nocommon", "nothing newer that all sources have", U + "Nothing newer that the sources of every project sharing a central version have", NOCOMMON, "guget update Cmp.A --latest --all" + J, net=False)
A("up-version-same", "--version with the version the project has", U + "`--version` with the version the project has", P1, "guget update Serilog --version 3.1.1 --all" + J)
NEWEST = off({APP: proj("Cmp.A 2.0.0"), LIB: proj("Cmp.A 1.0.0")})
A("up-skipped", "skipped, with nothing newer in one project", U + "`skipped`", NEWEST, "guget update Cmp.A --latest --all" + J, net=False)
A("up-unlisted", "--version with an unlisted version", U + "`--version` with an unlisted or deprecated version", off({APP: proj("Cmp.Unl 1.0.0")}), "guget update Cmp.Unl --version 1.1.0 --all" + J, net=False)
A("up-deprecated", "--version with a deprecated version", U + "`--version` with an unlisted or deprecated version", off({APP: proj("Cmp.Depr 1.0.0")}), "guget update Cmp.Depr --version 1.1.0 --all" + J, net=False)
LINK2 = off({APP: proj("Cmp.A 1.0.0", items=ref("../Lib/Lib.csproj")), LIB: proj("Cmp.A 1.0.0")})
A("up-linked-file", "--file for a project another one references", U + "`--file` for a project that another one references", LINK2, f"guget update Cmp.A --latest --file {LIB}" + J, net=False)
A("up-linked-needs", "--file, where the linked project needs another package newer", U + "or that now needs another package newer", off({APP: proj("Cmp.Base 1.0.0", items=ref("../Lib/Lib.csproj")), LIB: proj("Cmp.Top 1.0.0")}), f"guget update Cmp.Top --latest --file {LIB}" + J, net=False)
A("up-norestore", "update without --restore", U + "`update` without `--restore`", P1, "guget update Serilog --latest --all" + J)
A("up-norestore-bulk", "bulk update without --restore", U + "`update` without `--restore`", P1, LOOP, "guget update" + J, same=None)
A("up-restore", "update with --restore", U + "`update` without `--restore`", P1, "guget update Serilog --latest --all --restore" + J)
A("up-nosource", "no source has the package", U + "No source has the package or answers", off({APP: proj("Cmp.Ghost 1.0.0")}), "guget update Cmp.Ghost --latest --all" + J, net=False, restore=False)
A("up-down", "no source answers", U + "No source has the package or answers", off({APP: proj("Cmp.A 1.0.0")}, "down"), "guget update Cmp.A --latest --all" + J, net=False, restore=False)
A("up-case", "package in changes, typed in lower case", U + "`package` in a `changes` row", P1, "guget update serilog --latest --all" + J)
# add and remove table
R = "Add and remove: "
A("rm-imported", "remove --all of a reference from an imported file", R + "`remove --all` of a reference that projects get from an imported file", IMPORTED, "guget remove Serilog --all" + J)
A("rm-imported-file", "remove --file of a reference from an imported file", R + "`remove --all` of a reference that projects get from an imported file", IMPORTED, f"guget remove Serilog --file {APP}" + J)
A("rm-global", "remove --all of a GlobalPackageReference", R + "or of a `GlobalPackageReference`", SHAPES["global"][2], f"guget remove {SL} --all" + J)
A("rm-download", "remove of a PackageDownload", R + "`remove` of a package a project has only as a `PackageDownload`", DLONLY, "guget remove Serilog --all" + J)
A("rm-download-beside", "the same beside a project with a reference", R + "`remove` of a package a project has only as a `PackageDownload`", {**DLONLY, LIB: proj("Serilog 3.1.1")}, "guget remove Serilog --all" + J)
A("rm-norestore", "remove without --restore", R + "`remove` without `--restore`", P1, "guget remove Serilog --all" + J)
A("rm-lack", "remove of a package the --file project lacks", R + "`remove` of a package the `--file` project does not have", {APP: proj("Dapper 2.1.35"), LIB: proj("Serilog 3.1.1")}, f"guget remove Serilog --file {APP}" + J)
A("rm-case", "package in changes of remove", R + "`package` in a `changes` row of `remove`", P1, "guget remove serilog --all" + J)
AO = off({APP: proj("Cmp.B 1.0.0")})
A("add-noversion", "add --version no source has", R + "`add --version` with a version no source has, or a range none is in", AO, f"guget add Cmp.A --version 9.9.9 --file {APP}" + J, net=False)
A("add-norange", "add --version with a range none is in", R + "`add --version` with a version no source has, or a range none is in", AO, f"guget add Cmp.A --version '[5.0.0,6.0.0)' --file {APP}" + J, net=False)
A("add-unlisted", "add --version unlisted", R + "`add --version` with an unlisted version", AO, f"guget add Cmp.Unl --version 1.1.0 --file {APP}" + J, net=False)
A("add-nopackage", "add --version, no source has the package", R + "`add --version` when no source answers or none has the package", AO, f"guget add Cmp.Ghost --version 1.0.0 --file {APP}" + J, net=False)
A("add-down", "add --version, no source answers", R + "`add --version` when no source answers or none has the package", off({APP: proj()}, "down"), f"guget add Cmp.A --version 1.0.0 --file {APP}" + J, net=False, restore=False)
TWO = off({APP: proj("Cmp.B 1.0.0"), LIB: proj("Cmp.B 1.0.0"), "Lib/nuget.config": config("small")})
BOTH = f" --file {APP} --file {LIB}"
A("add-one-lacks", "add to two projects, one's sources lack the version", R + "`add --version` to several projects, where the sources of one do not have the version", TWO, "guget add Cmp.A --version 2.0.0" + BOTH + J, net=False)
A("add-one-lacks-central", "the same with a shared central file", R + "except when they share a central file", off({DPP: central("Cmp.B 1.0.0"), APP: proj("Cmp.B"), LIB: proj("Cmp.B"), "Lib/nuget.config": config("small")}), "guget add Cmp.A --version 2.0.0" + BOTH + J, net=False)
A("add-folder", "add --version from a folder source", R + "`add --version` when a source is a folder and no other source has the version", off({APP: proj()}, "folder"), f"guget add Cmp.A --version 1.0.0 --file {APP}" + J, net=False)
A("add-has", "add to a project that has the package", R + "`add` to a project that has the package, itself or from an imported file", P1, f"guget add Serilog --version 4.0.0 --file {APP}" + J)
A("add-has-same", "the same at the version it has", R + "`add` to a project that has the package, itself or from an imported file", P1, f"guget add Serilog --version 3.1.1 --file {APP}" + J)
A("add-has-imported", "the same from an imported file", R + "`add` to a project that has the package, itself or from an imported file", IMPORTED, f"guget add Serilog --version 3.1.1 --file {APP}" + J)
A("add-several-has", "add to two projects, one has it", R + "`add` to several projects, where one has the package or shares another central version of it", {APP: proj("Serilog 3.1.1"), LIB: proj("Dapper 2.1.35")}, "guget add Serilog --version 4.0.0" + BOTH + J)
OUTSIDE = {"cpm/" + DPP: central("Serilog 3.1.1"), "cpm/App/App.csproj": proj("Serilog"), "cpm/Api/Api.csproj": proj(), LIB: proj()}
A("add-several-central", "add to two projects, one shares another central version", R + "or shares another central version of it", OUTSIDE, f"guget add Serilog --version 4.0.0 --file cpm/Api/Api.csproj --file {LIB}" + J)
A("add-norestore", "add without --restore", R + "`add` without `--restore`", P1, f"guget add Dapper --version 2.1.35 --file {APP}" + J)
A("add-kind", "add --kind Directory.Build.props", R + "`add --kind Directory.Build.props`", {**P2, DBP: buildprops("  <PropertyGroup>\n    <Nullable>enable</Nullable>\n  </PropertyGroup>\n")}, f"guget add Dapper --version 2.1.35 --kind Directory.Build.props --file {APP}" + J)
# list and show table
L = "List and show: "
LO = "guget list --outdated" + J
LM = "guget list --metadata" + J


def Lrow(id, title, doc, files, **kw):
    A("ls-" + id, title, L + doc, files, LM, **kw)


Lrow("range", "a bounded range and a float", "A range with an upper bound, or a float such as `1.*`", {APP: proj("Polly [7.0.0,8.0.0)\nSerilog 3.*\nDapper 2.0.*")})
Lrow("limit", "another package allows only older versions", "Another package in the project allows only older versions", off({APP: proj("Cmp.Limit 1.0.0\nCmp.A 1.0.0")}), net=False)
Lrow("linked", "linked projects, one cannot take the newest", "Projects linked by `ProjectReference`, where one cannot take the newest version", LINKFW)
Lrow("central-sources", "a central version shared by projects with different sources", "A central version shared by projects with different sources", off({DPP: central("Cmp.A 1.0.0"), APP: proj("Cmp.A"), LIB: proj("Cmp.A"), "Lib/nuget.config": config("small")}), net=False)
Lrow("tfm", "one version per target framework", "A package with one version per target framework", SHAPES["multitfm"][2])
Lrow("restored-newer", "restored at a newer version than the file asks for", "A project restored at a newer version than its file asks for", off({APP: proj("Cmp.A 1.9.0")}), net=False)
Lrow("ghost", "a new version that needs a package no source has", "A new version that needs a package version no source has", off({APP: proj("Cmp.Ghosted 1.0.0")}), net=False)
for id, title, refs in [("ghost", "a new version needs a package no source has", "Cmp.Ghosted 1.0.0"),
                        ("future", "a new version needs a version no source has, of a package the project does not have", "Cmp.Future 1.0.0"),
                        ("future-declared", "the same, of a package the project has", "Cmp.Future 1.0.0\nCmp.A 1.0.0")]:
    if id != "ghost":
        Lrow(id, title, "A new version that needs a package version no source has", off({APP: proj(refs)}), net=False)
    A(f"up-{id}", title + ", update", L + "A new version that needs a package version no source has", off({APP: proj(refs)}), f"guget update {refs.split()[0]} --latest --all" + J, f"guget update {refs.split()[0]}" + J, net=False)
    A(f"bulk-{id}", title + ", bulk update", L + "A new version that needs a package version no source has", off({APP: proj(refs)}), LOOP, "guget update", net=False)
Lrow("nosource", "a package no source has, beside one that has a source", "The row has the reason in `metadataError`", off({APP: proj("Cmp.Ghost 1.0.0\nCmp.A 1.0.0")}), net=False, restore=False)
EXPR = {APP: proj("<PackageReference Include=\"Serilog\" Version=\"$([System.String]::Concat('3.1', '.1'))\" />")}
Lrow("expression", "a version an MSBuild expression computes, not restored", "A version an MSBuild expression computes, in a project that is not restored", EXPR, restore=False)
A("ls-expression-restored", "the same after a restore", None, EXPR, LM)
Lrow("tfm-unknown", "a target framework Guget cannot read", "A target framework Guget cannot read", {APP: proj("Serilog 3.1.1", tfm="custom1.0")}, restore=False)
Lrow("audit", "vulnerability data cannot be read", "A source's vulnerability data cannot be read", off({APP: proj("Cmp.A 1.0.0")}, "auditbad"), net=False)
A("ls-audit-vulnerable", "the same with --vulnerable", L + "`--vulnerable` counts these packages in a warning", off({APP: proj("Cmp.A 1.0.0")}, "auditbad"), "guget list --vulnerable" + J, net=False)
Lrow("source-fails", "one of two sources fails", "A source fails", off({APP: proj("Cmp.A 1.0.0\nCmp.B 1.0.0")}, "main", "down"), net=False, restore=False)
Lrow("sources-fail", "every source fails", "A source fails", off({APP: proj("Cmp.A 1.0.0\nCmp.B 1.0.0")}, "down"), net=False, restore=False)
A("show", "show PACKAGE", "`show PACKAGE` prints the same rows as before", P2, "guget show Serilog" + J)
A("show-text", "show PACKAGE, text", "`show PACKAGE` prints the same rows as before", CPM2, "guget show Serilog")
A("show-none", "show of a package nothing references", "`show PACKAGE` prints the same rows as before", P1, "guget show Dapper" + J)
# JSON output
Q = "JSON output: "
A("json-owner", "owner of a version set by a property", Q + "`versionOwner` and `ownerPath` of a version set by a property name the file that defines the property", SHAPES["property"][2], "guget list" + J)
A("json-netstandard", "the implicit NETStandard.Library row", Q + "The implicit `NETStandard.Library` row of a `netstandard` project has `versionOwner`, `ownerPath`, and `referenceOwner` set to `null`", {APP: proj("Serilog 3.1.1", tfm="netstandard2.0")}, "guget list" + J)
VULN = "Newtonsoft.Json 12.0.3"
A("json-audit-level", "NuGetAuditLevel critical", Q + "`vulnerable` and `advisories` follow the project's `NuGetAuditLevel`", {APP: proj(VULN, props="    <NuGetAuditLevel>critical</NuGetAuditLevel>\n")}, LM)
A("json-audit-off", "NuGetAudit false", Q + "`NuGetAudit` and `NuGetAuditSuppress` apply the same way", {APP: proj(VULN, props="    <NuGetAudit>false</NuGetAudit>\n")}, LM)
A("json-audit-suppress", "NuGetAuditSuppress", Q + "`NuGetAudit` and `NuGetAuditSuppress` apply the same way", {APP: proj(VULN, items='  <ItemGroup>\n    <NuGetAuditSuppress Include="https://github.com/advisories/GHSA-5crp-9r3c-p9vr" />\n  </ItemGroup>\n')}, LM)
A("json-advisory", "keys of an advisory", Q + "Entries in `advisories` gained `id`, `aliases`, `title`, `range`, `fixed`, and `informational`", {APP: proj(VULN)}, "guget list --vulnerable" + J)
A("json-pins", "a row for a central transitive pin", Q + "`list` has a row for each central version that pins a transitive package", PINS, "guget list" + J, net=False)

# Keys. script(1) gives the TUI a terminal; "exit 124" means guget still ran when the time was up.
def keys(first, second=""):
    return (f"(sleep 5; printf '{first}'; sleep 3; printf '{second}'; sleep 9) | timeout 13 script -qec "
            "'stty rows 40 cols 140; guget --no-update-check' /dev/null >/dev/null 2>&1; echo \"exit $?\"")


KEYDOC = "Keys: "
KEYF = {APP: proj(f"{LOG} 8.0.0", tfm="net8.0")}
A("key-esc", "Esc in the main view", KEYDOC + "`Esc` no longer quits", KEYF, keys("\\033"))
A("key-q", "q in the main view", KEYDOC + "`q` and `Ctrl+C` quit", KEYF, keys("q"))
A("key-ctrl-c", "Ctrl+C in the main view", KEYDOC + "`q` and `Ctrl+C` quit", KEYF, keys("\\003"))
A("key-ctrl-u", "Ctrl+U, then y", KEYDOC + "`Ctrl+U` updates every outdated package the list shows", KEYF, keys("\\025", "y"))
A("key-a", "a on a package", KEYDOC + "`a` and `A` do nothing", KEYF, keys("\\ta"))
A("key-u", "u on a package", H + "A `net8.0` project gets a 10.x `Microsoft.Extensions` package where v1.12.0 offered 11.x", KEYF, keys("\\tu"))

# ---------------------------------------------------------------- E. output contract
MIX = {APP: proj("Serilog 3.1.1\nNewtonsoft.Json 12.0.3\nPolly 7.2.0"), LIB: proj("Serilog 3.1.1", tfm="netstandard2.0")}
for id, title, cmd in [
    ("list", "list, JSON", "guget list" + J),
    ("list-transitive", "list --include-transitive, JSON", "guget list --include-transitive" + J),
    ("list-transitive-metadata", "list --include-transitive --metadata, JSON", "guget list --include-transitive --metadata" + J),
    ("list-direct", "list --direct, JSON", "guget list --direct" + J),
    ("list-framework", "list --framework, JSON", "guget list --framework net10.0" + J),
    ("outdated", "list --outdated, JSON", LO),
    ("deprecated", "list --deprecated, JSON", "guget list --deprecated" + J),
    ("update-dry", "update PACKAGE --dry-run, JSON", "guget update Serilog --latest --all --dry-run" + J),
    ("list-tsv", "list, TSV", "guget list --format tsv"),
    ("outdated-tsv", "list --outdated, TSV", "guget list --outdated --format tsv"),
    ("list-table", "list, table", "guget list --format table"),
    ("list-jsonl", "list, JSON lines", "guget list --format jsonl"),
    ("template", "list with a template", "guget list --outdated --format '{{.package}} {{.updateTarget}}'"),
    ("update-tsv", "update --dry-run, TSV", "guget update Serilog --latest --all --dry-run --format tsv"),
    ("update-template", "update --dry-run with a template", "guget update Serilog --latest --all --dry-run --format '{{.operation}} {{.path}}'"),
    ("update-template-apply", "update with a template", "guget update Serilog --latest --all --format '{{.status}} {{.changed}}'"),
    ("sources", "sources, TSV", "guget sources"),
    ("err-nopackage", "update of a package nothing references", "guget update Dapper --latest --all" + J),
    ("err-badversion", "update --version that is not a version", "guget update Serilog --version nope --all" + J),
    ("err-badfile", "--file that is no project", "guget update Serilog --latest --file Nope/Nope.csproj" + J),
    ("err-badproject", "--project that does not exist", "guget list --project nope" + J),
    ("err-both", "--file with --all", f"guget update Serilog --latest --all --file {APP}" + J),
    ("err-flag", "an unknown flag", "guget list --nope"),
    ("err-command", "an unknown command", "guget nope"),
    ("err-timeout", "a timeout", "guget list --outdated --timeout 1ms" + J),
    ("err-output", "an unwritable --output", "guget list --output /nope/x.json" + J),
    ("restore-dry", "update --dry-run --restore", "guget update Serilog --latest --all --dry-run --restore" + J),
]:
    S("E", f"E-{id}", title, MIX, cmd)
S("E", "E-err-restore", "update --restore where restore fails", {APP: proj(f"{EF} 8.0.0", tfm="net8.0")}, f"guget update {EF} --version 11.0.1 --all --restore" + J)
S("E", "E-add-latest-compatible", "add --latest-compatible", P1, f"guget add Dapper --latest-compatible --file {APP}" + J)
S("E", "E-add-latest-stable", "add --latest-stable", P1, f"guget add Dapper --latest-stable --file {APP}" + J)
S("E", "E-version-lower", "update --version to an older version", P1, "guget update Serilog --version 3.0.1 --all" + J)
S("E", "E-version-unknown", "update --version to a version nuget.org does not have", P1, "guget update Serilog --version 99.0.0 --all" + J)
S("E", "E-pinned-version", "update --version of an exact pin with --include-pinned", SHAPES["exact"][2], "guget update Serilog --version 4.0.0 --all --include-pinned" + J)
S("E", "E-float-version", "update --version of a float with --include-pinned", SHAPES["float"][2], "guget update Serilog --version 4.0.0 --all --include-pinned" + J)
S("E", "E-empty", "list in a directory with no projects", {"readme.txt": "x\n"}, "guget list" + J, restore=False)
S("E", "E-unrestored", "list of a project that is not restored", MIX, "guget list" + J, restore=False)
S("E", "E-badxml", "list with a project that is not XML", {APP: "<Project", LIB: proj("Serilog 3.1.1")}, "guget list" + J, restore=False)
S("E", "E-update-current", "update of a package that is current", off({APP: proj("Cmp.A 2.0.0")}), "guget update Cmp.A --latest --all" + J, net=False)
S("E", "E-partial-source", "update when one of two sources fails", off({APP: proj("Cmp.A 1.0.0")}, "main", "down"), "guget update Cmp.A --latest --all" + J, net=False, restore=False)


# Which row of docs/upgrading.md names the difference a scenario outside group A shows.
NAMED = [
    (r"^C-.*-bulk-dry$", W + "`update` with no package"),
    (r"^E-version-unknown$", U + "`--version` with a version the sources of a project do not have"),
    (r"^C-cpm-update-file$", U + "`--file` for one of several projects that share a central version"),
    (r"^C-property-(list|outdated)", Q + "`versionOwner` and `ownerPath` of a version set by a property"),
    (r"^C-property-(update|bulk)", W + "`update` of a version that a property sets"),
    (r"^C-multitfm-(list|outdated)", Q + "`editSupported` is `true` ... for versions per target framework; " + L + "A package with one version per target framework"),
    (r"^C-multitfm-(update|bulk)", W + "`update` of a package with one version per target framework"),
    (r"^C-exact-(update|update-json|update-version|bulk)$", U + "`--all` with an exact pin such as `[1.0.0]` in one project"),
    (r"^C-float-(list|outdated)", L + "A range with an upper bound, or a float such as `1.*`"),
    (r"^C-float-update-dry", Q + "Standard error has more notes than before"),
    (r"^C-float-(update|bulk)", H + "A floating version such as `2.8.*` stays as it is"),
    (r"^C-lock-(add|remove)", K + "`add` and `remove` give it an `update lockfile` row in `changes` too"),
    (r"^C-lock-", K + "Guget updates an existing `packages.lock.json` itself"),
    (r"^C-linked-update-file$", U + "`--file` for a project that another one references"),
    (r"^C-global-remove", R + "or of a `GlobalPackageReference`"),
    (r"^B-range-(inside|pinned)", H + "A range with an upper bound moves inside the bound"),
    (r"^B-central-common", U + "Nothing newer that the sources of every project sharing a central version have"),
    (r"^B-float-beside", H + "A floating version such as `2.8.*` stays as it is"),
    (r"^B-files-lack", U + "Several `--file` projects, where one does not have the package"),
    (r"^D-.*-(update-ef|update-http|bulk|include-ef|include-http)$", H + "An update that needs other packages moved too; The update target skips a version that dropped its build for your .NET"),
    (r"^D-.*-(outdated|update-logging|update-sqlclient|include-logging|include-sqlclient|alone-logging|alone-sqlclient)$", H + "The update target skips a version that dropped its build for your .NET"),
    (r"^D-.*-stable-ef$", "`update` now exits 1 with `unknown flag --latest-stable`"),
    (r"^E-list-(tsv|jsonl)$|^E-(list|list-direct|list-transitive|list-transitive-metadata|unrestored)$", Q + "The implicit `NETStandard.Library` row"),
    (r"^E-add-latest-stable$", "The `--latest-stable` flag is gone"),
    (r"^E-update-current$", U + "`skipped`"),
    (r"^A-ls-expression-restored$", L + "A version an MSBuild expression computes"),
    (r"^B-range-(top|version)(-text)?$", H + "A range with an upper bound moves inside the bound"),
    (r"^B-range-version-inside|^E-float-version$", H + "A float or range keeps its form when it moves"),
    (r"^C-property-remove", R + "`remove` of a package whose version a property sets"),
    (r"^C-exact-update-dry", U + "`--all --dry-run` with an exact pin"),
    (r"^D-.*-outdated-stable$", Q + "`updateTargetCompatibility` can also be `dropped`"),
    (r"^D-.*-add-ef$|^E-add-latest-compatible$", W + "`add PACKAGE --latest-compatible`"),
    (r"^E-list-table$", Q + "`--format table`"),
    (r"^E-err-badversion$", Q + "An invalid `--version` now also prints a document"),
    (r"^E-err-(nopackage|timeout)$", Q + "`updateTarget` at the top of a document is `null` after a timeout"),
    (r"^E-partial-source$", U + "One source fails and another answers"),
    (r"^C-multitfm-remove|^C-exact-update-file$|^E-err-|^E-empty$|^E-badxml$", Q + "Many messages in `error` are worded differently"),
]


def named(id, doc):
    import re
    return doc or next((quote for pattern, quote in NAMED if re.search(pattern, id)), None)
