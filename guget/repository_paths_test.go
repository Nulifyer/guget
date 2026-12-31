package main

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// windowsReserved is a name Windows keeps for a device, with or without an
// extension.
var windowsReserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\..*)?$`)

// Git on Windows refuses a checkout that holds a name Windows cannot: a
// device's name, a forbidden character, a dot or a space at the end, or two
// names that differ only in case.
func TestRepositoryPathsWorkOnWindows(t *testing.T) {
	seen := map[string]string{}
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == ".." {
			return err
		}
		name := entry.Name()
		if entry.IsDir() && (name == ".git" || name == "node_modules") {
			return filepath.SkipDir
		}
		if windowsReserved.MatchString(name) || strings.ContainsAny(name, `<>:"|?*\`) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
			t.Errorf("%s: Windows cannot hold the name %q", path, name)
		}
		lower := strings.ToLower(path)
		if other, ok := seen[lower]; ok {
			t.Errorf("%s and %s differ only in case", other, path)
		}
		seen[lower] = path
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
