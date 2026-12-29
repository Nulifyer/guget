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

// flavorYarnGated is flavorYarnBerry for a project whose yarn holds new
// versions back when nothing sets npmMinimalAgeGate.
const flavorYarnGated = "yarn-berry-gated"

// yarnDefaultReleaseAge is the npmMinimalAgeGate of yarn 4.15.0 and later
// when none is configured: 1440 minutes. 4.14.1 and earlier have none.
const yarnDefaultReleaseAge = 24 * time.Hour

// yarnGatedLock is the lockfile version yarn 4.15.0 and later write.
const yarnGatedLock = 10

// yarnGated reports whether a yarn 2+ project's yarn holds new versions
// back by default. A yarn whose version is not known counts as one that
// does: a held-back version costs a day, and a quarantined one fails the
// install. A lockfile older than yarn 4.15's settles it the other way,
// whichever yarn runs: yarn install then writes npmMinimalAgeGate: 0 to
// .yarnrc.yml before it resolves.
func (c *registryClient) yarnGated(project ecosystem.Project) bool {
	c.mu.Lock()
	known, ok := c.yarnGate[project.Manifest]
	c.mu.Unlock()
	if ok {
		return known
	}
	gated := true
	if v, err := npmsemver.Parse(yarnVersion(project)); err == nil {
		gated = v.Major > 4 || v.Major == 4 && v.Minor >= 15
	}
	if n, ok := yarnLockVersion(project.Lockfile); ok && n < yarnGatedLock {
		gated = false
	}
	c.mu.Lock()
	c.yarnGate[project.Manifest] = gated
	c.mu.Unlock()
	return gated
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
