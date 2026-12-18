package ecosystem

import (
	"errors"
	"io/fs"
	"strings"
)

// unreadablePrefix starts the warning an adapter's Load gives for a file it
// cannot read: a project file or manifest, its lockfile, or its settings.
const unreadablePrefix = "cannot read "

// UnreadableWarning is the warning for a file Load cannot read: "cannot read
// PATH: REASON", with the path written once. Callers find these warnings
// again with UnreadableFile, so a listing that skipped a file says so.
func UnreadableWarning(path string, err error) string {
	return unreadablePrefix + path + ": " + ReadProblem(path, err)
}

// UnreadableFile reports the file an UnreadableWarning names and why it could
// not be read.
func UnreadableFile(warning string) (path, reason string, ok bool) {
	rest, found := strings.CutPrefix(warning, unreadablePrefix)
	if !found {
		return "", "", false
	}
	path, reason, ok = strings.Cut(rest, ": ")
	if !ok || path == "" {
		return "", "", false
	}
	return path, reason, true
}

// ReadProblem is why path could not be read, without path itself: errors
// from os and from parsers often start with the path already, as in
// "open PATH: permission denied" or "PATH:3: unknown directive".
func ReadProblem(path string, err error) string {
	if err == nil {
		return ""
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) && pathErr.Path == path {
		return pathErr.Err.Error()
	}
	text := err.Error()
	for _, prefix := range []string{"failed to parse " + path, path} {
		rest, found := strings.CutPrefix(text, prefix)
		if !found || !strings.HasPrefix(rest, ":") {
			continue
		}
		rest = strings.TrimPrefix(rest, ":")
		// "PATH:3:5: message" from a parser names the line.
		if line, message, ok := strings.Cut(rest, ":"); ok && line != "" && allDigits(line) {
			if column, after, ok := strings.Cut(message, ":"); ok && column != "" && allDigits(column) {
				message = after
			}
			return "line " + line + ": " + strings.TrimSpace(message)
		}
		return strings.TrimSpace(rest)
	}
	return text
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
