//go:build integration

package npm

import (
	"encoding/json"
	"os/exec"
	"testing"
)

// versioningOracle asks the node-semver npm bundles, reading ranges loosely
// as npm does when it installs, whether each spec is a range and which
// versions satisfy it.
const versioningOracle = `
const fs = require('fs')
const semver = require(process.argv[3])
const input = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'))
const opts = { loose: true }
const out = input.specs.map(s => {
  if (semver.validRange(s, opts) === null) return null
  return input.versions.map(v => semver.satisfies(v, s, opts) ? '1' : '0').join('')
})
process.stdout.write(JSON.stringify(out))
`

// TestMatchesSatisfiesNodeSemver checks Versioning.Matches against the
// node-semver inside the npm on PATH: ok is false exactly for the specs
// node-semver does not read as a range, and match is semver.satisfies.
func TestMatchesSatisfiesNodeSemver(t *testing.T) {
	semverDir := npmSemverDir(t)
	specs := []string{
		"^1.2.0", "~1.2.3", "^0.2.3", "^0.0.3", "1.2.3", "=1.2.3", "v1.2.3", "1.x", "1", "*", "", "x",
		">=1.0.0 <2.0.0 || ^3.0.0", ">1.2.3", "<=2.0.0", "1.2.3 - 2.0.0", "^1.5.0-beta.0", "~1.5.0-beta.1",
		">=1.5.0-beta.0", "^v1.2.0", ">=01.2.0", "~>1.2", "latest", "next", "workspace:*", "workspace:^1.0.0",
		"catalog:", "npm:other@^1.0.0", "github:user/repo", "file:../lib", "git+https://example.com/x.git",
		"https://example.com/x.tgz", "link:../x",
	}
	versions := []string{
		"0.0.3", "0.0.4", "0.2.3", "0.2.9", "0.3.0", "1.0.0", "1.2.0", "1.2.3", "1.2.4", "1.3.0", "1.4.0",
		"1.5.0-beta.0", "1.5.0-beta.1", "1.5.0", "1.6.0-beta.1", "2.0.0-rc.1", "2.0.0", "3.0.0", "3.1.0",
	}
	dir := t.TempDir()
	data, _ := json.Marshal(map[string]any{"specs": specs, "versions": versions})
	writeFiles(t, dir, map[string]string{"in.json": string(data), "oracle.cjs": versioningOracle})
	cmd := exec.Command("node", "oracle.cjs", "in.json", semverDir)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("oracle: %v\n%s", err, out)
	}
	var answers []*string
	if err := json.Unmarshal(out, &answers); err != nil {
		t.Fatal(err)
	}
	v := Versioning{}
	for i, spec := range specs {
		for j, version := range versions {
			match, ok := v.Matches(spec, version)
			switch want := answers[i]; {
			case want == nil && ok:
				t.Errorf("Matches(%q, %q) judged the spec; node-semver reads no range", spec, version)
			case want != nil && !ok:
				t.Errorf("Matches(%q, %q) cannot judge; node-semver reads a range", spec, version)
			case want != nil && match != ((*want)[j] == '1'):
				t.Errorf("Matches(%q, %q) = %v; node-semver satisfies says %v", spec, version, match, !match)
			}
		}
	}
}
