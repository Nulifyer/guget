package npm

import (
	"os"
	"path/filepath"
	"strings"
)

// projectCode lists the files of a project that its package manager loads
// and runs even for a lockfile-only update, which runs no install scripts:
// pnpm's .pnpmfile.cjs, whose hooks can change what resolves, and the Yarn
// release a .yarnrc.yml's yarnPath (Yarn 2+) or a .yarnrc's yarn-path
// (Yarn 1) names, which the yarn on PATH hands the whole command to. The
// tool needs them to write the lockfile it would write itself, so guget
// cannot skip them; it says so. Paths are absolute; the nearest
// configuration wins, as the tools read it. Reading the files runs nothing.
func projectCode(tool, lockDir string) []string {
	switch tool {
	case "pnpm":
		var out []string
		for _, name := range []string{".pnpmfile.cjs", ".pnpmfile.mjs"} {
			if path := filepath.Join(lockDir, name); fileExists(path) {
				out = append(out, path)
			}
		}
		return out
	case "yarn":
		dirs := ancestors(lockDir)
		for i := len(dirs) - 1; i >= 0; i-- { // nearest first
			if path := rcPath(filepath.Join(dirs[i], ".yarnrc.yml"), "yarnPath:"); path != "" {
				return []string{path}
			}
			if path := rcPath(filepath.Join(dirs[i], ".yarnrc"), "yarn-path"); path != "" {
				return []string{path}
			}
		}
	}
	return nil
}

// rcPath is the path the line starting with key in the rc file names,
// resolved against the file's folder, or "" when the file has none.
func rcPath(rc, key string) string {
	data, err := os.ReadFile(rc)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), key)
		if !ok {
			continue
		}
		value := strings.TrimSpace(rest)
		if i := strings.Index(value, " #"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
		value = strings.Trim(value, `"'`)
		if value == "" {
			return ""
		}
		if !filepath.IsAbs(value) {
			value = filepath.Join(filepath.Dir(rc), filepath.FromSlash(value))
		}
		return value
	}
	return ""
}
