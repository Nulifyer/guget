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

// oracleScript evaluates the corpus with the real node-semver package, not
// Bun.semver, which has its own implementation.
const oracleScript = `
const fs = require('fs')
const semver = require('semver')
const input = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'))
const out = { semverVersion: require('semver/package.json').version, ranges: [], clean: [], compare: [] }
for (const r of input.ranges) {
  let range = null
  try { range = new semver.Range(r).range } catch (e) {}
  if (range === null) { out.ranges.push({ valid: false }); continue }
  out.ranges.push({
    valid: true,
    range,
    sat: input.versions.map(v => semver.satisfies(v, r) ? '1' : '0').join(''),
    max: semver.maxSatisfying(input.versions, r),
  })
}
for (const v of input.cleanInputs) out.clean.push(semver.clean(v))
for (const a of input.versions) {
  out.compare.push(input.versions.map(b => ({ '-1': '<', '0': '=', '1': '>' })[semver.compare(a, b)]).join(''))
}
fs.writeFileSync(process.argv[3], JSON.stringify(out))
`

type oracleCorpus struct {
	Ranges      []string `json:"ranges"`
	Versions    []string `json:"versions"`
	CleanInputs []string `json:"cleanInputs"`
}

type oracleResult struct {
	SemverVersion string `json:"semverVersion"`
	Ranges        []struct {
		Valid bool    `json:"valid"`
		Range string  `json:"range"`
		Sat   string  `json:"sat"`
		Max   *string `json:"max"`
	} `json:"ranges"`
	Clean   []*string `json:"clean"`
	Compare []string  `json:"compare"`
}

func TestOracleMatchesNodeSemver(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun is not installed")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"npmsemver-oracle","private":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	add := exec.Command(bun, "add", "semver@7")
	add.Dir = dir
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("bun add semver@7: %v\n%s", err, out)
	}

	corpus := buildOracleCorpus()
	writeJSON(t, filepath.Join(dir, "corpus.json"), corpus)
	if err := os.WriteFile(filepath.Join(dir, "oracle.cjs"), []byte(oracleScript), 0o644); err != nil {
		t.Fatal(err)
	}
	run := exec.Command(bun, "run", "oracle.cjs", "corpus.json", "result.json")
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

	versions := make([]Version, len(corpus.Versions))
	for i, s := range corpus.Versions {
		versions[i] = MustParse(s)
	}

	var mismatches []string
	report := func(format string, args ...any) {
		mismatches = append(mismatches, fmt.Sprintf(format, args...))
	}
	checks := 0
	for i, raw := range corpus.Ranges {
		want := result.Ranges[i]
		r, err := ParseRange(raw)
		checks++
		if (err == nil) != want.Valid {
			report("range %q: valid=%v (err %v), node-semver valid=%v", raw, err == nil, err, want.Valid)
			continue
		}
		if !want.Valid {
			continue
		}
		checks++
		if got := r.String(); got != want.Range {
			report("range %q: formatted %q, node-semver %q", raw, got, want.Range)
		}
		for j, v := range versions {
			checks++
			if got := r.Satisfies(v); got != (want.Sat[j] == '1') {
				report("satisfies(%q, %q) = %v, node-semver %v", corpus.Versions[j], raw, got, !got)
			}
		}
		checks++
		max, ok := MaxSatisfying(versions, r)
		switch {
		case ok != (want.Max != nil):
			report("maxSatisfying(%q) ok=%v, node-semver %v", raw, ok, want.Max)
		case ok && max.String() != *want.Max:
			report("maxSatisfying(%q) = %s, node-semver %s", raw, max, *want.Max)
		}
	}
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
	return c
}
