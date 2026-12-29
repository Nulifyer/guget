"""Writes the static NuGet V3 feeds (and one npm package) that feed.pl serves.

They exist for what nuget.org cannot give on demand: a second source, a source
that fails, a package no source has, unlisted and vulnerable versions. The
Cmp.* names are invented, so workspaces that use them run without a network.
"""
import io, json, os, sys, zipfile

BASE = "http://127.0.0.1:8099"
F10, F810 = ["net10.0"], ["net8.0", "net10.0"]


def p(id, version, deps=(), tfms=F810, **kw):
    return dict(id=id, version=version, deps=list(deps), tfms=tfms, **kw)


HIGH = [{"advisoryUrl": "https://github.com/advisories/GHSA-aaaa-bbbb-cccc", "severity": "2"}]
MAIN = [
    p("Cmp.A", "1.0.0"), p("Cmp.A", "1.1.0"), p("Cmp.A", "2.0.0"),
    p("Cmp.B", "1.0.0"), p("Cmp.B", "1.1.0"), p("Cmp.B", "2.0.0"),
    p("Cmp.Base", "1.0.0"), p("Cmp.Base", "2.0.0"),
    p("Cmp.Top", "1.0.0", [("Cmp.Base", "1.0.0")]), p("Cmp.Top", "2.0.0", [("Cmp.Base", "2.0.0")]),
    p("Cmp.Limit", "1.0.0", [("Cmp.A", "[1.0.0, 2.0.0)")]),
    p("Cmp.Fw", "1.0.0"), p("Cmp.Fw", "2.0.0"), p("Cmp.Fw", "3.0.0", tfms=F10),
    p("Cmp.Ghosted", "1.0.0"), p("Cmp.Ghosted", "1.5.0"), p("Cmp.Ghosted", "2.0.0", [("Cmp.Ghost", "1.0.0")]),
    p("Cmp.Future", "1.0.0"), p("Cmp.Future", "1.5.0"), p("Cmp.Future", "2.0.0", [("Cmp.A", "9.0.0")]),
    p("Cmp.Unl", "1.0.0"), p("Cmp.Unl", "1.1.0", unlisted=True),
    p("Cmp.Depr", "1.0.0"),
    p("Cmp.Depr", "1.1.0", deprecation={"message": "old", "reasons": ["Legacy"], "alternatePackage": {"id": "Cmp.A"}}),
    p("Cmp.Vuln", "1.0.0", vulnerabilities=HIGH), p("Cmp.Vuln", "1.0.1"), p("Cmp.Vuln", "2.0.0"),
    p("Cmp.UsesVuln", "1.0.0", [("Cmp.Vuln", "1.0.0")]),
]
SMALL = [x for x in MAIN if x["version"] in ("1.0.0", "1.1.0")]


def nupkg(x):
    groups = "".join('<group targetFramework="%s">%s</group>' % (t, "".join(
        f'<dependency id="{i}" version="{v}" />' for i, v in x["deps"])) for t in x["tfms"])
    spec = (f'<?xml version="1.0"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata>'
            f'<id>{x["id"]}</id><version>{x["version"]}</version><authors>cmp</authors><description>cmp</description>'
            f'<dependencies>{groups}</dependencies></metadata></package>')
    b = io.BytesIO()
    with zipfile.ZipFile(b, "w") as z:
        def put(name, text):  # fixed time, so both feeds hold the same bytes
            z.writestr(zipfile.ZipInfo(name, (2024, 1, 1, 0, 0, 0)), text)
        put(x["id"] + ".nuspec", spec)
        for t in x["tfms"]:
            put(f"lib/{t}/_._", "")
    return b.getvalue(), spec


def write(path, data):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "wb") as f:
        f.write(data if isinstance(data, bytes) else data.encode())


def feed(root, name, packages, vulnerability=None):
    url = f"{BASE}/{name}"
    res = [("RegistrationsBaseUrl/3.6.0", f"{url}/reg/"), ("PackageBaseAddress/3.0.0", f"{url}/flat/"),
           ("SearchQueryService", f"{url}/search.json")]
    if vulnerability:
        res.append(("VulnerabilityInfo/6.7.0", vulnerability))
    write(f"{root}/{name}/index.json", json.dumps(
        {"version": "3.0.0", "resources": [{"@id": u, "@type": t} for t, u in res]}))
    write(f"{root}/{name}/search.json", json.dumps({"totalHits": 0, "data": []}))
    by = {}
    for x in packages:
        by.setdefault(x["id"], []).append(x)
    for id, xs in by.items():
        low = id.lower()
        leaves = []
        for x in xs:
            v = x["version"]
            entry = {"@id": f"{url}/cat/{low}.{v}.json", "id": id, "version": v, "description": "cmp", "authors": "cmp",
                     "listed": not x.get("unlisted", False),
                     "published": "1900-01-01T00:00:00Z" if x.get("unlisted") else "2024-01-01T00:00:00Z",
                     "dependencyGroups": [{"targetFramework": t, "dependencies": [
                         {"id": i, "range": r if r[0] == "[" else f"[{r}, )"} for i, r in x["deps"]]} for t in x["tfms"]]}
            for k in ("vulnerabilities", "deprecation"):
                if k in x:
                    entry[k] = x[k]
            pkg = f"{url}/flat/{low}/{v}/{low}.{v}.nupkg"
            leaves.append({"@id": f"{url}/reg/{low}/{v}.json", "catalogEntry": entry, "packageContent": pkg})
            data, spec = nupkg(x)
            write(f"{root}/{name}/flat/{low}/{v}/{low}.{v}.nupkg", data)
            write(f"{root}/{name}/flat/{low}/{v}/{low}.nuspec", spec)
        write(f"{root}/{name}/flat/{low}/index.json", json.dumps({"versions": [x["version"] for x in xs]}))
        write(f"{root}/{name}/reg/{low}/index.json", json.dumps({"count": 1, "items": [
            {"@id": f"{url}/reg/{low}/index.json#page", "count": len(leaves), "lower": xs[0]["version"],
             "upper": xs[-1]["version"], "items": leaves}]}))


def main(root):
    feed(root, "main", MAIN)
    feed(root, "small", SMALL)
    feed(root, "auditbad", MAIN, vulnerability=f"{BASE}/down/vulnerability.json")
    for x in MAIN:
        if x["id"] == "Cmp.A":
            write(f"{root}/folder/{x['id']}.{x['version']}.nupkg", nupkg(x)[0])
    write(f"{root}/npm/cmp-js", json.dumps({"name": "cmp-js", "dist-tags": {"latest": "1.1.0"}, "versions": {
        v: {"name": "cmp-js", "version": v, "dist": {"tarball": f"{BASE}/npm/cmp-js-{v}.tgz", "shasum": "0" * 40}}
        for v in ("1.0.0", "1.1.0")}}))


main(sys.argv[1])
