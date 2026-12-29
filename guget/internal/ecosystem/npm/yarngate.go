package npm

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// yarnGates says which npmMinimalAgeGate settings and defaults a project's
// yarn 2+ applies.
type yarnGates struct {
	// byDefault: it holds new versions back when nothing sets
	// npmMinimalAgeGate (yarn 4.15.0 and later).
	byDefault bool
	// scopes: it reads npmMinimalAgeGate in an npmScopes entry (yarn 4.17.0
	// and later; earlier ones refuse the setting). An entry without one
	// gets the default of a day, whatever the top-level setting is.
	scopes bool
	// unsure: nothing says which yarn it is.
	unsure bool
}

// yarnDefaultReleaseAge is the npmMinimalAgeGate of yarn 4.15.0 and later
// when none is configured: 1440 minutes. 4.14.1 and earlier have none.
const yarnDefaultReleaseAge = 24 * time.Hour

// yarnGatedLock is the lockfile version yarn 4.15.0 and later write.
const yarnGatedLock = 10

// yarnGates are the gates of a yarn 2+ project's yarn. A yarn whose version
// is not known counts as the newest: a held-back version costs a day, and a
// quarantined one fails the install. A lockfile older than yarn 4.15's
// settles the top-level default the other way, whichever yarn runs: yarn
// install then writes npmMinimalAgeGate: 0 to .yarnrc.yml before it resolves.
func (c *registryClient) yarnGates(project ecosystem.Project) yarnGates {
	c.mu.Lock()
	known, ok := c.yarnGate[project.Manifest]
	c.mu.Unlock()
	if ok {
		return known
	}
	gates := yarnGates{byDefault: true, scopes: true, unsure: true}
	if v, err := npmsemver.Parse(yarnVersion(project)); err == nil {
		from := func(minor uint64) bool { return v.Major > 4 || v.Major == 4 && v.Minor >= minor }
		gates = yarnGates{byDefault: from(15), scopes: from(17)}
	}
	if n, ok := yarnLockVersion(project.Lockfile); ok && n < yarnGatedLock {
		gates.byDefault = false
	}
	c.mu.Lock()
	c.yarnGate[project.Manifest] = gates
	c.mu.Unlock()
	return gates
}

// setYarnScopeGates sets the gates of npmScopes: gates by scope as written,
// "" for an entry without one. yarn looks a scope up without its @, so an
// entry written with it applies to nothing.
func (c *registryConfig) setYarnScopeGates(gates map[string]string, unsure bool) {
	c.scopeGates = map[string]*releaseGate{}
	for scope, text := range gates {
		if strings.HasPrefix(scope, "@") {
			continue
		}
		gate := c.gate // with its exempt packages
		switch {
		case text != "":
			gate.set(parseYarnDuration(text))
		case gate.byDefault != "", unsure && gate.min > yarnDefaultReleaseAge:
			continue // the same day, or a yarn before 4.17 would hold longer
		default:
			gate.min, gate.byDefault = yarnDefaultReleaseAge, "yarn 4.17 and later"
		}
		c.scopeGates["@"+scope] = &gate
	}
}

// yarnRelease is the version in the file name yarn set version gives a
// release: .yarn/releases/yarn-4.19.0.cjs.
var yarnRelease = regexp.MustCompile(`^yarn-(\d+\.\d+\.\d+.*?)\.c?js$`)

// yarnVersion is the yarn 2+ version that installs project, or "" when
// nothing names one exactly: the release yarnPath names, which any yarn
// hands the command to, else the version package.json pins.
func yarnVersion(project ecosystem.Project) string {
	dir := filepath.Dir(project.Manifest)
	for _, path := range projectCode("yarn", dir) {
		if m := yarnRelease.FindStringSubmatch(filepath.Base(path)); m != nil && !strings.HasPrefix(m[1], "1.") {
			return m[1]
		}
	}
	for _, version := range pinnedVersions(project, "yarn") {
		if _, err := npmsemver.Parse(version); err == nil {
			return version
		}
	}
	return ""
}

// yarnLockVersion is the version in a yarn 2+ lockfile's __metadata, its
// first entry.
func yarnLockVersion(path string) (int, bool) {
	if filepath.Base(path) != "yarn.lock" {
		return 0, false
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	inMetadata := false
	for lines := 0; scanner.Scan() && lines < 64; lines++ {
		line := scanner.Text()
		if value, ok := strings.CutPrefix(line, "  version:"); ok && inMetadata {
			n, err := strconv.Atoi(strings.Trim(strings.TrimSpace(value), `"`))
			return n, err == nil
		}
		if strings.HasPrefix(line, "__metadata:") {
			inMetadata = true
		}
	}
	return 0, false
}
