//go:build integration

package npmsemver

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// oracleScript evaluates the corpus with the node-semver that npm bundles,
// in strict and in loose mode. npm reads dependency ranges loosely, so both
// grammars matter.
const oracleScript = `
const fs = require('fs')
const semver = require(process.argv[4])
const input = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'))
const out = { semverVersion: require(process.argv[4] + '/package.json').version, ranges: [], loose: [], clean: [], compare: [], intersects: [] }
const evaluate = (r, opts) => {
  let range = null
  try { range = new semver.Range(r, opts).range } catch (e) {}
  if (range === null) return { valid: false }
  return {
    valid: true,
    range,
    sat: input.versions.map(v => semver.satisfies(v, r, opts) ? '1' : '0').join(''),
    max: semver.maxSatisfying(input.versions, r, opts),
  }
}
for (const r of input.ranges) {
  out.ranges.push(evaluate(r, {}))
  out.loose.push(evaluate(r, { loose: true }))
}
for (const v of input.cleanInputs) out.clean.push(semver.clean(v))
for (const a of input.versions) {
  out.compare.push(input.versions.map(b => ({ '-1': '<', '0': '=', '1': '>' })[semver.compare(a, b)]).join(''))
}
for (const a of input.intersectRanges) {
  out.intersects.push(input.intersectRanges.map(b => semver.intersects(a, b) ? '1' : '0').join(''))
}
fs.writeFileSync(process.argv[3], JSON.stringify(out))
`

type oracleCorpus struct {
	Ranges      []string `json:"ranges"`
	Versions    []string `json:"versions"`
	CleanInputs []string `json:"cleanInputs"`
	// IntersectRanges are valid strict ranges, compared pairwise.
	IntersectRanges []string `json:"intersectRanges"`
}

type oracleRange struct {
	Valid bool    `json:"valid"`
	Range string  `json:"range"`
	Sat   string  `json:"sat"`
	Max   *string `json:"max"`
}

type oracleResult struct {
	SemverVersion string        `json:"semverVersion"`
	Ranges        []oracleRange `json:"ranges"`
	Loose         []oracleRange `json:"loose"`
	Clean         []*string     `json:"clean"`
	Compare       []string      `json:"compare"`
	Intersects    []string      `json:"intersects"`
}

// NpmSemver finds the node-semver inside the npm on PATH, so the oracle
// downloads nothing. npm's bin links into <prefix>/lib/node_modules/npm;
// on Windows npm.cmd sits beside node_modules\npm.
func npmSemver(t *testing.T) string {
	t.Helper()
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("npm is not installed")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	var candidates []string
	if cli, err := filepath.EvalSymlinks(npm); err == nil {
		candidates = append(candidates,
			filepath.Join(filepath.Dir(filepath.Dir(cli)), "node_modules", "semver"),
			// Windows: npm.cmd sits beside the bundled node_modules\npm.
			filepath.Join(filepath.Dir(cli), "node_modules", "npm", "node_modules", "semver"))
	}
	if out, err := exec.Command(npm, "root", "-g", "--logs-max=0").Output(); err == nil {
		candidates = append(candidates, filepath.Join(strings.TrimSpace(string(out)), "npm", "node_modules", "semver"))
	}
	for _, dir := range candidates {
		if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
			return dir
		}
	}
	t.Fatalf("no node-semver inside npm (looked in %v)", candidates)
	return ""
}

// minNodeSemver is the first node-semver release whose range parsing guget
// follows.
const minNodeSemver = "7.8.4"

func TestOracleMatchesNodeSemver(t *testing.T) {
	semverDir := npmSemver(t)
	dir := t.TempDir()

	corpus := buildOracleCorpus()
	writeJSON(t, filepath.Join(dir, "corpus.json"), corpus)
	if err := os.WriteFile(filepath.Join(dir, "oracle.cjs"), []byte(oracleScript), 0o644); err != nil {
		t.Fatal(err)
	}
	run := exec.Command("node", "oracle.cjs", "corpus.json", "result.json", semverDir)
	run.Dir = dir
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("oracle script: %v\n%s", err, out)
	}
	var result oracleResult
	data, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	// node-semver 7.8.4 stopped accepting a wildcard before a number, such
	// as "1.X.3" or "*.2.3". guget follows 7.8.4 and later, as current npm
	// does; an older release would report those ranges as mismatches.
	if v, err := Parse(result.SemverVersion); err != nil || Compare(v, MustParse(minNodeSemver)) < 0 {
		t.Skipf("npm bundles node-semver %q; this oracle needs %s or later, as current npm bundles", result.SemverVersion, minNodeSemver)
	}

	versions := make([]Version, len(corpus.Versions))
	for i, s := range corpus.Versions {
		versions[i] = MustParse(s)
	}

	var mismatches []string
	report := func(format string, args ...any) {
		mismatches = append(mismatches, fmt.Sprintf(format, args...))
	}
	checks := 0
	checkRanges := func(mode string, parse func(string) (Range, error), results []oracleRange) {
		for i, raw := range corpus.Ranges {
			want := results[i]
			r, err := parse(raw)
			checks++
			if (err == nil) != want.Valid {
				report("%s range %q: valid=%v (err %v), node-semver valid=%v", mode, raw, err == nil, err, want.Valid)
				continue
			}
			if !want.Valid {
				continue
			}
			checks++
			if got := r.String(); got != want.Range {
				report("%s range %q: formatted %q, node-semver %q", mode, raw, got, want.Range)
			}
			for j, v := range versions {
				checks++
				if got := r.Satisfies(v); got != (want.Sat[j] == '1') {
					report("%s satisfies(%q, %q) = %v, node-semver %v", mode, corpus.Versions[j], raw, got, !got)
				}
			}
			checks++
			max, ok := MaxSatisfying(versions, r)
			switch {
			case ok != (want.Max != nil):
				report("%s maxSatisfying(%q) ok=%v, node-semver %v", mode, raw, ok, want.Max)
			case ok && max.String() != *want.Max:
				report("%s maxSatisfying(%q) = %s, node-semver %s", mode, raw, max, *want.Max)
			}
		}
	}
	checkRanges("strict", ParseRange, result.Ranges)
	checkRanges("loose", ParseRangeLoose, result.Loose)
	for i, raw := range corpus.CleanInputs {
		checks++
		v, err := Parse(raw)
		want := result.Clean[i]
		switch {
		case (err == nil) != (want != nil):
			report("Parse(%q) err=%v, node-semver clean=%v", raw, err, want)
		case err == nil && v.String() != *want:
			report("Parse(%q) = %s, node-semver clean %s", raw, v, *want)
		}
	}
	symbols := map[int]byte{-1: '<', 0: '=', 1: '>'}
	for i, a := range versions {
		for j, b := range versions {
			checks++
			if got := symbols[Compare(a, b)]; got != result.Compare[i][j] {
				report("compare(%s, %s) = %c, node-semver %c", a, b, got, result.Compare[i][j])
			}
		}
	}

	for i, a := range corpus.IntersectRanges {
		ra := MustParseRange(a)
		for j, b := range corpus.IntersectRanges {
			checks++
			if got := ra.Intersects(MustParseRange(b)); got != (result.Intersects[i][j] == '1') {
				report("intersects(%q, %q) = %v, node-semver %v", a, b, got, !got)
			}
		}
	}

	t.Logf("node-semver %s: %d ranges x %d versions, %d clean inputs, %d checks, %d mismatches",
		result.SemverVersion, len(corpus.Ranges), len(corpus.Versions), len(corpus.CleanInputs), checks, len(mismatches))
	for i, m := range mismatches {
		if i == 50 {
			t.Errorf("... and %d more", len(mismatches)-50)
			break
		}
		t.Error(m)
	}
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func buildOracleCorpus() oracleCorpus {
	var c oracleCorpus

	// Versions: a grid of releases plus prereleases around the tuples the
	// ranges below name.
	seen := map[string]bool{}
	addVersion := func(v string) {
		if !seen[v] {
			seen[v] = true
			c.Versions = append(c.Versions, v)
		}
	}
	for M := 0; M <= 3; M++ {
		for m := 0; m <= 3; m++ {
			for _, p := range []int{0, 1, 2, 3, 9} {
				addVersion(fmt.Sprintf("%d.%d.%d", M, m, p))
			}
		}
	}
	for _, base := range []string{"0.0.0", "0.0.3", "0.0.4", "0.2.3", "1.0.0", "1.2.3", "1.2.4", "1.3.0", "2.0.0", "2.5.0", "3.4.5", "5.0.0", "7.2.3"} {
		for _, pre := range []string{"0", "1", "alpha", "alpha.1", "alpha.3", "alpha.7", "alpha.beta", "beta", "beta.2", "beta.4", "beta.11", "rc.1", "0abc", "B"} {
			addVersion(base + "-" + pre)
		}
	}
	for _, v := range []string{"4.17.21", "5.6.2", "5.7.0", "6.0.0", "7.2.3", "7.2.4", "10.0.0", "18.2.0", "18.3.1", "19.0.0", "19.0.0-rc.1"} {
		addVersion(v)
	}

	// Ranges: every operator with every base form, then hyphens, unions,
	// intersections, real-world ranges, and specifiers that are not ranges.
	operators := []string{"", "=", "^", "~", "~>", ">", ">=", "<", "<=", "v", "^v", "= ", "> ", ">= ", "^ ", "~ ", "=v", "<=v"}
	bases := []string{
		"0", "0.0", "0.0.0", "0.0.3", "0.2", "0.2.3", "1", "1.2", "1.2.3", "1.x", "1.2.x", "1.X", "1.*", "x", "*", "X",
		"0.x", "0.0.x", "1.2.3-beta.2", "1.2.3-alpha.3", "0.0.3-beta", "2.0.0-rc.1", "1.2.x-beta", "1.2.3+build",
		"01.2.3", "1.2.3.4",
	}
	seenRange := map[string]bool{}
	addRange := func(r string) {
		if !seenRange[r] {
			seenRange[r] = true
			c.Ranges = append(c.Ranges, r)
		}
	}
	for _, op := range operators {
		for _, b := range bases {
			addRange(op + b)
		}
	}
	froms := []string{"1.2.3", "1.2", "1", "*", "x", "1.2.3-alpha.7", "0.0.3", "v1.2.3", "=1.2.3"}
	tos := []string{"2.3.4", "2.3", "2", "x", "*", "2.0.0-rc.1", "1.2.4", "1.2.3-beta"}
	for _, f := range froms {
		for _, to := range tos {
			addRange(f + " - " + to)
		}
	}
	for _, r := range []string{
		"", " ", "||", "^18.3.1", "^18.2.0 || ^19.0.0", "~5.6.2", ">=4 <5", "1.x || >=2.5.0 || 5.0.0 - 7.2.3",
		"^0.0.3", "^0.2.3", "~1", ">1.2.3-beta.1", "1.2.3-alpha.7 - 2", "*", "<=1.2", "^1.2.3-beta.2",
		">=1.2.7 <1.3.0", "1.2.7 || >=1.2.9 <2.0.0", ">1.2.3-alpha.3", "* || 1.2.3-beta", "1.2.3-beta || *",
		">=1.0.0 || 1.2.3-beta", "<0.0.0-0 || 1.2.3", "<0.0.0-0 || <0.0.0-0", "1.2.3 <0.0.0-0 >=1.0.0",
		">=1.0.0 *", ">=1.0.0\t  <2", "  ^1.2.3   ", ">= 1.2.3 < 2", "> 1.2.3 <= 2.0.0", "~> 1.2", "^ 1",
		">=0.0.0", ">=0.0.0-0", ">=0.0.0 <1", "1.2.3 1.2.3", ">=1 >=1.0.0", "~1.2.1 >=1.2.3", ">=1.2.1 1.2.3",
		"1.2.3 >=1.2.1", ">=1.2.3 >=1.2.1", ">=1.2.1 >=1.2.3", "<1 || >2", "1 - 2 || 3 - 4", "~0.0.1-alpha",
		"^0.0.1-alpha", "^0.1.0-beta", "^1.0.0-0", ">1.0.0-0 <1.0.0", ">=1.0.0-alpha <1.0.0", "<1.0.0-alpha.1",
		"=*", ">=*", "<=*", ">*", "~*", "^*", "x.x.x", "1.x.x", "1.X.3", "*.2.3", "~", "^", "~>", ">=", "-",
		"1.2 - 3.4 || 5", "1 2", "1.2.3 - 2.3.4 - 3", "1.2.3 -2", "1.2.3- 2", ">=1.2.3 - 2",
		"latest", "next", "workspace:*", "workspace:^1.2.3", "catalog:", "npm:react@^18.0.0", "file:../lib",
		"link:../lib", "git+https://github.com/user/repo.git#v1.2.3", "github:user/repo",
		"https://example.com/pkg-1.2.3.tgz", "^01.2", ">=a", "1.2.3+build - 2", "^1.2.3+build.5",
		"9007199254740991.0.0", "^9007199254740991", "~9007199254740991.0", ">9007199254740991",
		// Forms only the loose grammar reads.
		"1.2.3beta", "1.2.3beta.2", "^1.2.3beta", "~1.2.3-beta.01", ">=01.02.03", "~01.2", "^v1.2", "=v1.2.3",
		"1.2.3-01", "01.2.3 - 02.0.0", "1.2.3beta - 2", ">= 1.0.0 foo", "1.x foo || 2", "<=01.2", "~> 01.2.3",
		"v1.2.3beta", "^01.2.3-beta.01", ">1.2.3 <bar", ">=1.0.0 <2.0.0 x",
	} {
		addRange(r)
	}
	// Deterministic pseudo-random intersections and unions of earlier ranges.
	n := len(c.Ranges)
	seed := uint32(2166136261)
	next := func() int {
		seed ^= seed << 13
		seed ^= seed >> 17
		seed ^= seed << 5
		return int(seed % uint32(n))
	}
	for i := 0; i < 150; i++ {
		a, b := c.Ranges[next()], c.Ranges[next()]
		addRange(strings.TrimSpace(a) + " " + strings.TrimSpace(b))
		addRange(a + " || " + b)
	}

	c.CleanInputs = []string{
		"1.2.3", " 1.2.3 ", "v1.2.3", "=1.2.3", "=v1.2.3", "v=1.2.3", "vv1.2.3", "==1.2.3", " =v 1.2.3",
		"1.2", "1", "01.2.3", "1.02.3", "1.2.03", "1.2.3-01", "1.2.3-0", "1.2.3-0abc", "1.2.3--", "1.2.3-a..b",
		"1.2.3-", "1.2.3+", "1.2.3+a", "1.2.3+a.b-c", "1.2.3+01", "1.2.3-a+b+c", "1.2.3.4", "a.b.c", "",
		"\t1.2.3\n", "1.2.3 ", "9007199254740991.0.0", "9007199254740992.0.0", "1.2.3-" + strings.Repeat("a", 300),
		"V1.2.3", "1.2.3-α",
	}
	c.IntersectRanges = []string{
		"*", "", "1.2.3", "=1.2.3", "^1", "^1.0.0", "^1.2.0", "~1.2.3", "1.x", "1.2.x", "^2", "^2.0.0", "2.1.0",
		">1.2.3", ">=1.2.3", "<1.2.3", "<=1.2.3", ">=1.0.0 <1.2.3", ">1.2.3 <2", "<1 || >2", "^0.0.3", "^0.2.3",
		"~0.2", "1.2.3-beta.2", "^1.2.3-beta.2", ">=1.2.3-alpha <1.2.3", "<0.0.0-0", "<0.0.0", ">=0.0.0",
		"1 - 2", "1.2.3 - 1.2.9", "^18.2.0 || ^19.0.0", "19.0.0-rc.1", ">=2.0.0 <=2.0.0", ">2 <2", "<1.2.3 >1.2.3",
		"=1.2.3 >1.2.3", "1.2.3 <=1.2.3", ">=1.2.3 <=1.2.3", "3.x || 1.2.3",
	}
	return c
}
