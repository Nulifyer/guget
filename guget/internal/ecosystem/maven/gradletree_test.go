package maven

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// parseGradleTree reads the tree "gradle dependencies" prints for one
// configuration. Each level indents five characters; an entry reads
// "group:artifact:requested", "group:artifact:requested -> selected",
// "group:artifact -> selected", or "project :path", followed by (*) when
// its subtree was printed earlier, (c) for a constraint, and (n) when it
// was not resolved. Constraints and unresolved entries are left out.
func parseGradleTree(data []byte) ecosystem.Graph {
	b := newGraphBuilder()
	var stack []int // node index at each depth; -1 for a skipped entry
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r ")
		at := strings.Index(line, "+--- ")
		if k := strings.Index(line, `\--- `); k >= 0 && (at < 0 || k < at) {
			at = k
		}
		if at < 0 || at%5 != 0 || strings.Trim(line[:at], "| ") != "" {
			continue
		}
		depth := at / 5
		entry := line[at+5:]
		if depth > len(stack) {
			continue // malformed indentation
		}
		stack = stack[:depth]
		name, version, spec, ok := gradleTreeEntry(entry)
		if !ok {
			stack = append(stack, -1)
			continue
		}
		i := b.node(name, version)
		if depth == 0 {
			b.g.Nodes[i].Direct = true
		} else if parent := stack[depth-1]; parent >= 0 {
			b.require(parent, i, spec)
		}
		stack = append(stack, i)
	}
	return b.g
}

// gradleTreeEntry reads one entry of a dependencies tree: the module, the
// version Gradle selected, and the version its dependent requested
// ("1.0" in "g:a:1.0 -> 1.2"), which is empty when the request names none
// or is a rich version.
func gradleTreeEntry(entry string) (name, version, requestedVersion string, ok bool) {
	for _, mark := range []string{" (c)", " (n)"} {
		if strings.HasSuffix(entry, mark) {
			return "", "", "", false
		}
	}
	entry = strings.TrimSuffix(entry, " (*)")
	entry = strings.TrimSuffix(entry, " FAILED")
	if path, ok := strings.CutPrefix(entry, "project "); ok {
		path, _, _ = strings.Cut(path, " ")
		// Gradle 9 quotes the path: project ':core:data'.
		return strings.Trim(path, "'"), "", "", true
	}
	requested, selected, arrow := strings.Cut(entry, " -> ")
	if arrow {
		selected, _, _ = strings.Cut(selected, " ")
	}
	// A rich version ({strictly 1.0}) holds no colon-separated parts guget
	// needs; cut it off before splitting.
	if k := strings.Index(requested, ":{"); k >= 0 {
		requested = requested[:k]
	}
	requested, _, _ = strings.Cut(requested, " ")
	parts := strings.Split(requested, ":")
	if len(parts) < 2 {
		return "", "", "", false
	}
	name = parts[0] + ":" + parts[1]
	if len(parts) >= 3 {
		requestedVersion = parts[2]
	}
	switch {
	case arrow:
		version = selected
	case len(parts) >= 3:
		version = parts[2]
	}
	return name, version, requestedVersion, true
}
