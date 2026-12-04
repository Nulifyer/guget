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

// InputKey is the key edits and restore planning compare project inputs by:
// CanonicalPath when it resolves, otherwise the cleaned absolute path.
func InputKey(path string) string {
	if canonical, err := CanonicalPath(path); err == nil {
		return canonical
	}
	if absolute, err := filepath.Abs(path); err == nil {
		return filepath.Clean(absolute)
	}
	return filepath.Clean(path)
}
