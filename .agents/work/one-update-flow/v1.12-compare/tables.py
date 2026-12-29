"""Compares the runs in results.json and writes tables.md.

  python3 tables.py OUT_DIR    rebuilds tables.md without running anything
"""
import json, re, sys

ROWS = {"packages": ("project", "package", "targetFramework", "direct", "download"), "changes": ("operation", "package", "path", "version", "projectPath"),
        "projects": ("project", "projectPath", "path"), "sources": ("name",), "results": ("id", "package", "name"), "settings": ("key",)}


def jdiff(a, b, path=""):
    """lost keys, gained keys, and changed values between two documents."""
    lost, gained, vals = set(), set(), []
    if isinstance(a, dict) and isinstance(b, dict):
        lost |= {f"{path}.{k}".lstrip(".") for k in a.keys() - b.keys()}
        gained |= {f"{path}.{k}".lstrip(".") for k in b.keys() - a.keys()}
        for k in [k for k in a if k in b]:
            l, g, v = jdiff(a[k], b[k], f"{path}.{k}".lstrip("."))
            lost |= l; gained |= g; vals += v
    elif isinstance(a, list) and isinstance(b, list) and path in ROWS and all(isinstance(x, dict) for x in a + b):
        key = lambda x: " ".join(str(x[k]) for k in ROWS[path] if x.get(k) not in (None, "", False))
        A, B = {}, {}
        for m, l in ((A, a), (B, b)):
            for x in l:
                m.setdefault(key(x), []).append(x)
        for k in list(A) + [k for k in B if k not in A]:
            xs, ys = A.get(k, []), B.get(k, [])
            for x, y in zip(xs, ys):
                l, g, v = jdiff(x, y, path + "[]")
                lost |= l; gained |= g; vals += [f"{k}: {t}" for t in v]
            vals += [f"{path}: only in v1.12.0: {k}"] * max(0, len(xs) - len(ys)) + [f"{path}: only now: {k}"] * max(0, len(ys) - len(xs))
        common = lambda l, other: [key(x) for x in l if key(x) in other]
        if common(a, B) != common(b, A) and sorted(common(a, B)) == sorted(common(b, A)):
            vals.append(f"{path}: rows in another order")
    elif isinstance(a, list) and isinstance(b, list) and a and b and isinstance(a[0], dict) and isinstance(b[0], dict):
        for x, y in zip(a, b):
            l, g, v = jdiff(x, y, path + "[]")
            lost |= l; gained |= g; vals += v
        if len(a) != len(b):
            vals.append(f"{path}: {len(a)} entries -> {len(b)}")
    elif a != b or type(a) is not type(b):
        vals.append(f"{path.split('.')[-1]}: {json.dumps(a)} -> {json.dumps(b)}")
    return lost, gained, vals


RESTORE_NOTE = "Guget changes project files only; restore "


def plain(r):
    """The run without what differs from one run to the next, and without the
    note that an edited project needs a restore, which docs/upgrading.md names
    for every edit. Its place is taken by the "restore note" difference."""
    noise = lambda t: re.sub(r"\(in [\d.,]+ (ms|sec|min)\)|output-check-\d+", "N", t)
    r = dict(r, stdout=noise(r["stdout"]), stderr="\n".join(l for l in noise(r["stderr"]).splitlines() if RESTORE_NOTE not in l))
    if isinstance(r.get("json"), dict):
        j = json.loads(noise(json.dumps(r["json"])))
        if j.get("warnings"):
            j["warnings"] = [w for w in j["warnings"] if not w.startswith(RESTORE_NOTE)]
        r["json"] = j
    return r


def compare(o, n):
    note = RESTORE_NOTE in n["stderr"] and RESTORE_NOTE not in o["stderr"]
    o, n = plain(o), plain(n)
    d = []
    if o["exit"] != n["exit"]:
        d.append(f"exit {o['exit']} -> {n['exit']}")
    if o["changed"] != n["changed"]:
        d.append("files differ")
    r = dict(lost=[], gained=[], values=[])
    if "json" in o and "json" in n:
        l, g, v = jdiff(o["json"], n["json"])
        r = dict(lost=sorted(l), gained=sorted(g), values=v)
        d += (["keys lost"] if l else []) + (["values differ"] if v else [])
    elif o["stdout"] != n["stdout"]:
        d.append("stdout differs")
    if o["stderr"] != n["stderr"]:
        d.append("stderr differs")
    return dict(differences=d, note=note, **r)


def brief(r):
    """What a run did, in one table cell."""
    if not r:
        return ""
    out = [f"exit {r['exit']}"]
    for p, d in r["changed"].items():
        if p.endswith(".lock.json"):
            out.append(f"{p} rewritten")
            continue
        lines = [re.sub(r"\s+", " ", l[1:]).strip() for l in d.splitlines() if l.startswith("+")]
        vs = [" ".join(re.findall(r'(?:Include|Version|VersionOverride)="([^"]+)"', l)) or l for l in lines]
        out.append(f"{p}: " + (", ".join(vs) if vs else "line removed"))
    ra = r.get("restore_after")
    if ra:
        out.append(("restore ok" if ra["ok"] else "RESTORE FAILED") + (" (locked)" if ra["locked"] else "") + (" " + " ".join(ra["codes"]) if ra["codes"] else ""))
    j = r.get("json")
    if j and j.get("packages") and any(p.get("latestStable") for p in j["packages"]):
        out.append("targets: " + ", ".join(f"{p['package']} {p['requestedExpression']}->{p['updateTarget']}" + (f" ({p['targetFramework']})" if len({q['targetFramework'] for q in j['packages']}) > 1 else "") for p in j["packages"]))
    if j and j.get("error"):
        out.append("error: " + j["error"])
    elif r["exit"] and not j:
        out.append((r["stderr"].strip().splitlines() or [""])[-1])
    return "; ".join(out).replace("|", "\\|")


def verdict(r, label):
    c = compare(r["old"], r[label])
    if c["differences"]:
        return "different", c
    return ("same but for the restore note" if c["note"] else "same"), c


def write(res, out):
    import scenarios
    groups, count = {}, {}
    for r in res:
        groups.setdefault(r["group"], []).append(r)
    with open(f"{out}/tables.md", "w") as f:
        for g in sorted(groups):
            f.write(f"\n## {g}\n\n| Scenario | Commands | v1.12.0 | Same command now | As the docs say now | Compared | Named in upgrading.md |\n|---|---|---|---|---|---|---|\n")
            for r in groups[g]:
                if "failed" in r:
                    f.write(f"| {r['id']} | could not run: {r['failed']} | | | | | |\n")
                    continue
                label = "same" if "same" in r else "new"
                v, c = verdict(r, label)
                doc = scenarios.named(r["id"], r.get("doc")) if v == "different" else ""
                count[v] = count.get(v, 0) + 1
                if v == "different" and not doc:
                    count["not named"] = count.get("not named", 0) + 1
                cmd = r["old"]["command"] + (" // now: " + r["new"]["command"] if "new" in r else "")
                f.write("| " + " | ".join([f"{r['id']}: {r['title']}", "`" + cmd.replace("|", "\\|") + "`", brief(r["old"]), brief(r.get("same")), brief(r.get("new")),
                        v + (": " + ", ".join(c["differences"]) if c["differences"] else ""), doc or ("NOT NAMED" if v == "different" else "")]) + " |\n")
        f.write("\n" + ", ".join(f"{k}: {n}" for k, n in count.items()) + "\n")
    print(", ".join(f"{k}: {n}" for k, n in count.items()))


if __name__ == "__main__":
    write(json.load(open(sys.argv[1] + "/results.json")), sys.argv[1])
