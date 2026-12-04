package projectedit

import "path/filepath"

// CanonicalPath returns the absolute path with symbolic links resolved, the
// identity edits compare owners by.
func CanonicalPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
