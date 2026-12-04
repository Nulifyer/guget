//go:build integration

package pypi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
	"github.com/nulifyer/guget/internal/updates"
)

// packagingOracle answers PEP 440 questions with the packaging library pip
// vendors (or a standalone packaging): which strings are versions and their
// normal form, how every pair orders, which versions each specifier set
// contains, which it contains under pip's pre-release rule when final
// releases exist (a pre-release counts only when the spec names one), what
// SpecifierSet.filter
// (pip's pre-release rule) keeps the highest of, and whether given (spec,
// version) pairs are valid and match.
const packagingOracle = `
import json, sys
try:
    from pip._vendor import packaging as pkg
    from pip._vendor.packaging.version import Version, InvalidVersion
    from pip._vendor.packaging.specifiers import SpecifierSet, InvalidSpecifier
except ImportError:
    import packaging as pkg
    from packaging.version import Version, InvalidVersion
    from packaging.specifiers import SpecifierSet, InvalidSpecifier
req = json.load(sys.stdin)
out = {"packaging": pkg.__version__, "normal": {}, "cmp": {}, "contains": {}, "matches": {}, "best": {}, "checks": []}
vs = []
for s in req["versions"]:
    try:
        out["normal"][s] = str(Version(s))
        vs.append(s)
    except InvalidVersion:
        out["normal"][s] = None
for a in vs:
    for b in vs:
        x, y = Version(a), Version(b)
        out["cmp"][a + " " + b] = (x > y) - (x < y)
for spec in req["specs"]:
    try:
        ss = SpecifierSet(spec)
    except InvalidSpecifier:
        out["contains"][spec] = None
        continue
    out["contains"][spec] = [s for s in vs if ss.contains(Version(s), prereleases=True)]
    # contains() with prereleases=None accepts a lone pre-release since
    # packaging 26 (nothing else is offered); filter(), which pip selects
    # with, drops it when the spec names none and a final release exists.
    out["matches"][spec] = [s for s in vs if ss.contains(Version(s), prereleases=bool(ss.prereleases))]
    kept = list(ss.filter(vs))
    out["best"][spec] = str(max((Version(s) for s in kept))) if kept else ""
for spec, version in req["checks"]:
    try:
        out["checks"].append(SpecifierSet(spec).contains(Version(version), prereleases=True))
    except (InvalidSpecifier, InvalidVersion):
        out["checks"].append(None)
print(json.dumps(out))
`

type packagingAnswer struct {
	Packaging string               `json:"packaging"` // the packaging release answering
	Normal    map[string]*string   `json:"normal"`
	Cmp       map[string]int       `json:"cmp"`
	Contains  map[string]*[]string `json:"contains"`
	Matches   map[string][]string  `json:"matches"`
	Best      map[string]string    `json:"best"`
	Checks    []*bool              `json:"checks"`
}

func askPackaging(t *testing.T, python string, versions, specs []string, checks [][2]string) packagingAnswer {
	t.Helper()
	in, _ := json.Marshal(map[string]any{"versions": versions, "specs": specs, "checks": checks})
	cmd := exec.Command(python, "-I", "-c", packagingOracle)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if strings.Contains(stderr.String(), "No module named") {
			t.Skip("python3 has neither pip nor packaging")
		}
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	var ans packagingAnswer
	if err := json.Unmarshal(out, &ans); err != nil {
		t.Fatal(err)
	}
	// packaging 26.1 changed > and < around pre-, post-, and local releases
	// (">1.0.dev0" now contains "1.0.post1"). guget follows 26.1 and later,
	// as current pip does; an older release would report those as mismatches.
	if v, err := ParseVersion(ans.Packaging); err != nil || CompareVersions(v, mustParseVersion(t, minPackaging)) < 0 {
		t.Skipf("python3 answers with packaging %q; this oracle needs packaging %s or later, as current pip bundles", ans.Packaging, minPackaging)
	}
	t.Logf("compared with packaging %s", ans.Packaging)
	return ans
}

// minPackaging is the first packaging release whose > and < rules guget
// follows.
const minPackaging = "26.1"

func mustParseVersion(t *testing.T, s string) Version {
	t.Helper()
	v, err := ParseVersion(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

var oracleVersions = []string{
	"0.9", "1.0.dev0", "1.0a1", "1.0a2.dev1", "1.0b1", "1.0c1", "1.0rc1", "1.0.RC2", "1.0", "1.0.0",
	"1.0+local.1", "1.0+local.2", "1.0+5", "1.0+Ubuntu-1_2", "1.0-1", "1.0.post1", "1.0.post1.dev2", "1.0r",
	"1.0.1", "1.0_alpha", "v1.3", "1.1.dev1", "1.1a1", "1.1", "1.2", "1.2.3", "1.2.3.4", "1.10",
	"2.0rc1", "2.0", "2.0.post1", "2.0.0+ubuntu.1", "2.1.dev0", "2.1a1.post1", "0!3.0", "1!1.0", "2!0.5",
	"3.0+abc", "1.0-dev", "1.0.0.0.0", "10.0", " 4.0 ",
	// Not versions.
	"abc", "1.0.x", "1..0", "1.0+", "latest",
}

var oracleSpecs = []string{
	">=1.0", ">1.0", "<1.0", "<=1.0", "==1.0", "!=1.0", "==1.0.*", "!=1.0.*", "==1.*", "!=1.*",
	"~=1.0", "~=1.0.0", "~=1.2.3", "~=2.0", "~=1.0rc1", "==1.0+local.1", "==1.0+local", "!=1.0+local.1",
	">=1.0,<2", ">=1.0,!=1.1.*,<2", ">1.0.post1", "<2.0", "<2.0rc1", ">=2.0rc1", ">=1.0a1", ">1.0.dev0",
	">=1.1.dev1", "===1.0", "===1.0.0", "==2!0.5", ">=1!0", "<1!0", "==1.0.post1", "<1.0.post1",
	"==1.0.0.0", "!=2.0.0", ">=0", ">=1.0, <1.1", "== 1.2.3", ">2.0", "<=2.0.post1", ">1.0.post1.dev0", ">1.0a1",
	"==1.0.*,!=1.0.1", "~=0.9", ">=2.1.dev0", "<3",
}

// TestPEP440MatchesPackaging compares guget's version parsing, ordering,
// specifier matching, pre-release selection, Floor, and Rewrite with the
// packaging library pip uses, over a table with epochs, pre, post, dev and
// local versions, ~=, ===, and != with wildcards.
func TestPEP440MatchesPackaging(t *testing.T) {
	python := tool(t, "python3")
	targets := []string{"1.5", "2.0", "2.0rc1", "3.0.post1", "1!2.0", "1.0+local.9", "3"}
	var checks [][2]string
	type rewriteCase struct{ spec, to, rewritten string }
	var rewrites []rewriteCase
	vs := Versioning{}
	for _, spec := range oracleSpecs {
		if floor := vs.Floor(spec); floor != "" {
			checks = append(checks, [2]string{spec, floor})
		}
		for _, to := range targets {
			if next, ok := vs.Rewrite(spec, to); ok {
				rewrites = append(rewrites, rewriteCase{spec, to, next})
				checks = append(checks, [2]string{next, to})
			}
		}
	}
	ans := askPackaging(t, python, oracleVersions, oracleSpecs, checks)

	var valid []Version
	for _, s := range oracleVersions {
		v, err := ParseVersion(s)
		want := ans.Normal[s]
		switch {
		case want == nil && err == nil:
			t.Errorf("ParseVersion(%q) = %q, packaging rejects it", s, v.String())
		case want != nil && err != nil:
			t.Errorf("ParseVersion(%q): %v; packaging reads %q", s, err, *want)
		case want != nil && v.String() != *want:
			t.Errorf("ParseVersion(%q) = %q, packaging reads %q", s, v.String(), *want)
		}
		if err == nil {
			v.raw = s // as written, to key the answers
			valid = append(valid, v)
		}
	}
	compared := 0
	for _, a := range valid {
		for _, b := range valid {
			want, ok := ans.Cmp[a.raw+" "+b.raw]
			if !ok {
				continue
			}
			compared++
			if got, _ := vs.Compare(a.raw, b.raw); got != want {
				t.Errorf("Compare(%q, %q) = %d, packaging says %d", a.raw, b.raw, got, want)
			}
		}
	}
	if compared < 1000 {
		t.Fatalf("only %d comparisons", compared)
	}
	for _, spec := range oracleSpecs {
		want := ans.Contains[spec]
		c, err := parseConstraint(spec)
		if want == nil {
			t.Errorf("packaging rejects %q; fix the table", spec)
			continue
		}
		if err != nil {
			t.Errorf("parseConstraint(%q): %v", spec, err)
			continue
		}
		in := map[string]bool{}
		for _, s := range *want {
			in[s] = true
		}
		for _, v := range valid {
			if got := c.allows(v); got != in[v.raw] {
				t.Errorf("%q allows %q = %v, packaging says %v", spec, v.raw, got, in[v.raw])
			}
		}
		matches := map[string]bool{}
		for _, s := range ans.Matches[spec] {
			matches[s] = true
		}
		for _, v := range valid {
			if got, ok := vs.Matches(spec, v.raw); !ok || got != matches[v.raw] {
				t.Errorf("Matches(%q, %q) = %v (ok %v), packaging's contains says %v", spec, v.raw, got, ok, matches[v.raw])
			}
		}
		got := ""
		if v, ok := best(valid, c); ok {
			got = v.String()
		}
		if got != ans.Best[spec] {
			t.Errorf("best(%q) = %q, packaging's filter picks %q", spec, got, ans.Best[spec])
		}
	}
	i := 0
	for _, spec := range oracleSpecs {
		if floor := vs.Floor(spec); floor != "" {
			if r := ans.Checks[i]; r == nil || !*r {
				t.Errorf("Floor(%q) = %q, which packaging does not find in the spec", spec, floor)
			}
			i++
		}
		for _, to := range targets {
			if _, ok := vs.Rewrite(spec, to); ok {
				rc := rewrites[0]
				rewrites = rewrites[1:]
				if r := ans.Checks[i]; r == nil || !*r {
					t.Errorf("Rewrite(%q, %q) = %q, which packaging does not accept or does not match %s", rc.spec, rc.to, rc.rewritten, rc.to)
				}
				i++
			}
		}
	}
	t.Logf("%d versions, %d comparisons, %d specifiers, %d Floor/Rewrite checks", len(valid), compared, len(oracleSpecs), len(checks))
}

// TestAssessMatchesPipUVAndPoetry compares what updates.Choose picks from
// guget's assessment (for each name and spec, from scratch) with what pip
// install --dry-run, uv pip compile, and poetry lock select from the same
// index: yanked versions skipped unless pinned, pre-releases only when
// asked for or when nothing else matches. One difference is accepted: for
// a bare name whose every release is a prerelease, Choose offers nothing
// (no spec to fall back on, no installed prerelease to follow), where the
// tools take the newest prerelease.
func TestAssessMatchesPipUVAndPoetry(t *testing.T) {
	python := tool(t, "python3")
	uv := tool(t, "uv")
	// Poetry is optional here: its own oracle tests skip without it.
	poetry, _ := exec.LookPath("poetry")
	index := oracleIndex(t)
	srv := httptest.NewServer(index)
	defer srv.Close()
	home := t.TempDir()
	env := toolEnv(t, home, srv.URL+"/simple/")
	cases := []struct{ name, spec string }{
		{"requests", ""}, {"requests", ">=2.31"}, {"requests", "<2.32"}, {"requests", "==2.32.1"},
		{"requests", ">=2.32.1"}, {"requests", ">=3.0.0b1"}, {"requests", "~=2.30"}, {"requests", ">2.32.0"},
		{"requests", "!=2.32.0"}, {"onlypre", ""}, {"onlypre", ">=1.0b1"}, {"mixedpre", ""}, {"mixedpre", ">=1"},
		{"ruff", "~=0.4.0"}, {"ruff", "==0.4.*"}, {"zope.interface", ">=6"}, {"Flask", "<3"},
	}
	a := oracleAdapter(srv, home, nil)
	dir := filepath.Join(home, "work")
	for _, tc := range cases {
		req := tc.name + tc.spec
		pip := ""
		report, err := runErr(env, home, python, "-m", "pip", "install", "--dry-run", "--quiet", "--no-deps", "--ignore-installed",
			"--index-url", srv.URL+"/simple/", "--report", "-", req)
		if err == nil {
			var rep struct {
				Install []struct {
					Metadata struct {
						Version string `json:"version"`
					} `json:"metadata"`
				} `json:"install"`
			}
			if err := json.Unmarshal([]byte(report[strings.IndexByte(report, '{'):]), &rep); err != nil || len(rep.Install) != 1 {
				t.Fatalf("pip report for %s: %v\n%s", req, err, report)
			}
			pip = rep.Install[0].Metadata.Version
		} else if !strings.Contains(report, "No matching distribution") {
			t.Fatalf("pip %s: %v\n%s", req, err, report)
		}
		writeFile(t, filepath.Join(dir, "req.in"), req+"\n")
		uvPick := ""
		compiled, err := runErr(env, dir, uv, "pip", "compile", "--quiet", "--no-deps", "--no-header", "--no-annotate",
			"--index-url", srv.URL+"/simple/", "req.in")
		if err == nil {
			_, uvPick, _ = strings.Cut(strings.TrimSpace(compiled), "==")
		} else if !strings.Contains(compiled, "unsatisfiable") {
			t.Fatalf("uv %s: %v\n%s", req, err, compiled)
		}
		picks := map[string]string{"pip": pip, "uv": uvPick}
		if poetry != "" {
			spec := tc.spec
			if spec == "" {
				spec = "*"
			}
			pdir := filepath.Join(home, "poetry", normalize(req))
			writeFile(t, filepath.Join(pdir, "pyproject.toml"), "[tool.poetry]\nname = \"demo\"\nversion = \"0.1.0\"\ndescription = \"\"\nauthors = [\"A <a@example.com>\"]\npackage-mode = false\n\n[tool.poetry.dependencies]\npython = \"^3.9\"\n"+
				toml.Quote(tc.name)+" = "+toml.Quote(spec)+"\n"+poetrySource(srv.URL+"/simple/"))
			if out, err := runErr(env, pdir, poetry, "lock"); err == nil {
				l, err := parseTOMLLock(filepath.Join(pdir, "poetry.lock"), []byte(readFile(t, filepath.Join(pdir, "poetry.lock"))))
				if err != nil || len(l[normalize(tc.name)]) != 1 {
					t.Fatalf("poetry.lock for %s: %v", req, err)
				}
				picks["poetry"] = l[normalize(tc.name)][0].version
			} else if strings.Contains(out, "version solving failed") {
				picks["poetry"] = ""
			} else {
				t.Fatalf("poetry lock %s: %v\n%s", req, err, out)
			}
		}
		t.Logf("%-22s pip %-10q uv %-10q poetry %-10q", req, pip, uvPick, picks["poetry"])

		dep := ecosystem.Dependency{Name: tc.name, Spec: tc.spec, EffectiveSpec: tc.spec, Source: srv.URL + "/simple/"}
		for _, name := range sortedKeys(picks) {
			want := picks[name]
			r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{{Tool: name, Dependencies: []ecosystem.Dependency{dep}}})[0][0]
			if r.Err != "" {
				t.Fatalf("%s: %s", req, r.Err)
			}
			o := chosen(tc.spec, r)
			if tc.spec == "" && o.Candidate == "" && onlyPrereleases(r.Versions) && want != "" {
				t.Logf("%s: Choose offers no prerelease to a bare name; %s picks %q", req, name, want)
				continue
			}
			if name == "pip" && want == "" && (Versioning{}).Prerelease(o.Candidate) && yankedFinalMatches(tc.spec, r.Versions) {
				// pip decides on prereleases before it drops yanked
				// versions; Choose drops them first, as uv and Poetry do.
				t.Logf("%s: pip finds nothing past the yanked final; Choose falls back to %q as uv does", req, o.Candidate)
				continue
			}
			if o.Candidate != want {
				t.Errorf("%s in a %s project: guget chose %q; %s picks %q", req, name, o.Candidate, name, want)
			}
			if tc.spec == "" && o.Latest != want {
				t.Errorf("%s: guget's latest %q; %s picks %q", req, o.Latest, name, want)
			}
		}
	}
}

// chosen is what updates.Choose offers a requirement from scratch over an
// assessment's Versions, under the default policy: the version a new
// install should select. The floor is the spec's own and is not treated as
// a pin, since the tools honour == too.
func chosen(spec string, r ecosystem.Assessment) updates.Offer {
	return updates.Choose(updates.Input{V: Versioning{}, Versions: r.Versions, Floors: []updates.Floor{{Spec: spec}}, Recommended: r.Recommended}, updates.CompatibleStable)
}

// yankedFinalMatches reports whether spec matches a final release that is
// listed as Unlisted (yanked).
func yankedFinalMatches(spec string, versions []ecosystem.PublishedVersion) bool {
	for _, v := range versions {
		if m, _ := (Versioning{}).Matches(spec, v.Version); m && v.Unlisted && !v.Prerelease {
			return true
		}
	}
	return false
}

// onlyPrereleases reports whether every listed version is a prerelease.
func onlyPrereleases(versions []ecosystem.PublishedVersion) bool {
	for _, v := range versions {
		if !v.Unlisted && !v.Prerelease {
			return false
		}
	}
	return true
}
