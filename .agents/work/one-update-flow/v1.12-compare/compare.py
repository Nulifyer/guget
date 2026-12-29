"""Runs the scenarios of scenarios.py in the containers run.sh started.

Writes OUT/results.json (every exit code, output, and file change, with the
workspace path written as W) and OUT/tables.md (one line per scenario).
"""
import concurrent.futures as cf, difflib, hashlib, json, os, re, subprocess, sys, threading, time

import tables
from scenarios import SC, proj

OUT, NAME, ONLY = sys.argv[1], sys.argv[2], sys.argv[3:]
W = os.path.join(OUT, "w")
WORKERS = max(2, (os.cpu_count() or 4) * 3 // 4)
TIMES = {}
RESTORE = ("rc=0; for p in $(find . -name '*.csproj' | sort); do dotnet restore \"$p\" {0} 2>&1 || rc=1; done; exit $rc")


def sh(net, side, cwd, cmd, timeout=300):
    c = f"{NAME}-{'net' if net else 'off'}"
    t = time.time()
    p = subprocess.run(["podman", "exec", "-w", cwd, "-e", f"PATH=/b/{side}:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
                        c, "timeout", str(timeout), "sh", "-c", cmd], capture_output=True, text=True, stdin=subprocess.DEVNULL)
    kind = "restore" if "dotnet restore" in cmd else side
    TIMES.setdefault(kind, []).append(time.time() - t)
    return p.returncode, p.stdout, p.stderr


def snapshot(d):
    out = {}
    for dp, dn, fn in os.walk(d):
        dn[:] = [x for x in dn if x not in ("obj", "bin")]
        for f in fn:
            p = os.path.join(dp, f)
            with open(p, encoding="utf-8", errors="replace") as h:
                out[os.path.relpath(p, d)] = h.read()
    return out


def codes(text):
    return sorted(set(re.findall(r"\b(?:error|warning) (NU\d{4}|NETSDK\d{4}|MSB\d{4})", text)))


AFTER, AFTER_LOCK = {}, threading.Lock()


def restore_after(net, side, cwd, files):
    """dotnet restore of an edited workspace, once for each set of file contents."""
    key = json.dumps([net, files], sort_keys=True).replace(cwd, "W")
    with AFTER_LOCK:
        mine = key not in AFTER
        if mine:
            AFTER[key] = cf.Future()
    if mine:
        try:
            locked = "--locked-mode" if any(p.endswith("packages.lock.json") for p in files) else ""
            rc, o, e = sh(net, side, cwd, RESTORE.format(locked))
            AFTER[key].set_result(dict(ok=rc == 0, locked=bool(locked), codes=codes(o + e), errors=sorted(set(
                x.split("\n")[0].strip() for x in re.findall(r"error \w+: [^\[]*", (o + e).replace(cwd, "W"))))[:4]))
        except Exception as e:
            AFTER[key].set_exception(e)
    return AFTER[key].result()


def lane(s, label):
    """A restored workspace that the scenarios with the same files take turns in.

    A restore records absolute paths, so every run needs the same directory:
    each gets it reset from a copy made right after the one restore."""
    key = hashlib.sha256(json.dumps([s["files"], s.get("net", True), s.get("restore", True)]).encode()).hexdigest()[:12]
    return key, label


def prepare(s, side, label):
    key, _ = lane(s, label)
    host, cwd = os.path.join(W, "run", key, label), f"/w/run/{key}/{label}"
    for path, text in s["files"].items():
        os.makedirs(os.path.dirname(os.path.join(host, path)), exist_ok=True)
        with open(os.path.join(host, path), "w") as f:
            f.write(text)
    state = None
    if s.get("restore", True):
        rc, o, e = sh(s.get("net", True), side, cwd, RESTORE.format(""))
        state = dict(ok=rc == 0, codes=codes(o + e))
    os.makedirs(os.path.join(W, "fresh", key), exist_ok=True)
    subprocess.run(["cp", "-a", host, os.path.join(W, "fresh", key, label)], check=True)
    return state


def run(s, side, cmd, label, state):
    net = s.get("net", True)
    key, _ = lane(s, label)
    host, cwd = os.path.join(W, "run", key, label), f"/w/run/{key}/{label}"
    subprocess.run(["rm", "-rf", host], check=True)
    subprocess.run(["cp", "-a", os.path.join(W, "fresh", key, label), host], check=True)
    r = dict(command=cmd, restore_before=state) if state else dict(command=cmd)
    before = snapshot(host)
    rc, o, e = sh(net, side, cwd, cmd)
    after = snapshot(host)
    norm = lambda t: re.sub(r"\b\d+(\.\d+)?(ms|s)\b", "N\\2", t.replace(cwd, "W")) if "elapsed" in t else t.replace(cwd, "W")
    r.update(exit=rc, stdout=norm(o), stderr=norm(e), changed={})
    for p in sorted(set(before) | set(after)):
        a, b = before.get(p, ""), after.get(p, "")
        if a != b:
            r["changed"][p] = "\n".join(l for l in difflib.unified_diff(a.splitlines(), b.splitlines(), lineterm="", n=0) if not l.startswith(("---", "+++")))
    if r["changed"]:
        r["restore_after"] = restore_after(net, side, cwd, after)
    try:
        r["json"] = json.loads(r["stdout"])
    except ValueError:
        pass
    return r


def chain(runs):
    """Runs the (scenario, side, command, label) of one lane one after another."""
    out = []
    try:
        state = prepare(runs[0][0], runs[0][1], runs[0][3])
    except Exception as e:
        return [(s["id"], label, repr(e)) for s, _, _, label in runs]
    for s, side, cmd, label in runs:
        try:
            out.append((s["id"], label, run(s, side, cmd, label, state)))
        except Exception as e:  # one broken scenario must not hide the others
            out.append((s["id"], label, repr(e)))
    return out


def run_all(todo):
    lanes = {}
    for s in todo:
        for label, side, cmd in (("old", "old", s["old"]), ("same", "new", s.get("same", s["old"])), ("new", "new", s["new"])):
            if cmd:
                lanes.setdefault(lane(s, label), []).append((s, side, cmd, label))
    got = {}
    with cf.ThreadPoolExecutor(WORKERS) as ex:  # longest lanes first, so none is left running alone
        for out in ex.map(chain, sorted(lanes.values(), key=len, reverse=True)):
            for id, label, r in out:
                got.setdefault(id, {})[label] = r
    res = []
    for s in todo:
        g, r = got[s["id"]], dict(id=s["id"], group=s["group"], title=s["title"], doc=s.get("doc"))
        bad = [x for x in g.values() if isinstance(x, str)]
        if bad:
            res.append(dict(r, failed=bad[0]))
            continue
        r.update({label: g[label] for label in ("old", "same", "new") if label in g})
        res.append(r)
    return res


def main():
    t = time.time()
    warm = os.path.join(W, "run", "warm")
    os.makedirs(warm)
    with open(warm + "/w.csproj", "w") as f:  # targeting packs, which the offline container cannot fetch
        f.write(proj("", tfm="net10.0;net8.0;net6.0;netstandard2.0"))
    rc, o, e = sh(True, "new", "/w/run/warm", "dotnet restore")
    if rc:
        sys.exit("cannot restore in the container:\n" + o + e)
    for side in ("old", "new"):
        rc, o, e = sh(True, side, "/w/run/warm", "guget --version && guget list")
        if rc:
            sys.exit(f"{side} binary does not work in the container:\n" + o + e)
    todo = [s for s in SC if not ONLY or any(s["id"].startswith(p) for p in ONLY)]
    res = run_all(todo)
    with open(f"{OUT}/results.json", "w") as f:
        json.dump(res, f, indent=1)
    tables.write(res, OUT)
    print(f"{len(res)} scenarios, {sum('failed' in r for r in res)} could not run, {time.time() - t:.0f} s")
    print("seconds in the containers: " + ", ".join(f"{k} {sum(v):.0f} in {len(v)} calls" for k, v in TIMES.items()))
    if any("failed" in r for r in res):
        sys.exit(1)


main()
