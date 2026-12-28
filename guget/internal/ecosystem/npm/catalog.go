package npm

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/edit"
)

// workspaceDir is the directory of the workspace root project belongs to,
// or its own directory.
func workspaceDir(project ecosystem.Project) string {
	if project.WorkspaceRoot != "" {
		return filepath.Dir(project.WorkspaceRoot)
	}
	return filepath.Dir(project.Manifest)
}

// catalogForAdd decides whether a new dependency refers to a catalog, as
// `pnpm add` and `bun add` do without a version: when the catalog lists
// name with a range that allows version, the spec is "catalog:" (or
// "catalog:<name>"). pnpm with catalogMode prefer or strict adds a missing
// entry, prefix+version, to the catalog it saves to, and strict refuses a
// version outside the catalog's range. An empty spec means no catalog.
//
// The catalogs are read as pending leaves them. An entry pending adds that
// is not prefix+version is a *PendingConflictError.
func (a *Adapter) catalogForAdd(pending []edit.Change, project ecosystem.Project, flavor, name, version, prefix string) (string, []edit.Change, error) {
	v, _ := npmsemver.Parse(version)
	allows := func(spec string) bool {
		r, err := npmsemver.ParseRangeLoose(spec)
		return err == nil && r.Satisfies(v)
	}
	root := workspaceDir(project)
	switch flavor {
	case flavorBun:
		m, err := readPending(pending, filepath.Join(root, "package.json"))
		if err != nil {
			return "", nil, nil
		}
		if spec, ok := m.catalog("")[name]; ok && allows(spec) {
			return "catalog:", nil, nil
		}
		return "", nil, nil
	case flavorPnpm:
		path := filepath.Join(root, "pnpm-workspace.yaml")
		data, err := edit.ReadAfter(pending, path)
		if err != nil {
			return "", nil, nil
		}
		before, err := edit.ReadBefore(pending, path)
		if err != nil {
			return "", nil, err
		}
		doc := parseYAMLite(data)
		mode := doc.str("catalogMode")
		catalog := doc.str("saveCatalogName")
		ref := "catalog:"
		if catalog != "" && catalog != "default" {
			ref += catalog
		}
		if entry := yamlCatalogEntry(doc, catalog, name); entry != nil {
			if len(pending) > 0 && yamlCatalogEntry(parseYAMLite(before), catalog, name) == nil {
				place := strings.Join(append(catalogHeader(catalog), name), ".")
				return ref, nil, ecosystem.PendingAdded(path, place, entry.scalar, prefix+version)
			}
			switch {
			case allows(entry.scalar):
				return ref, nil, nil
			case mode == "strict":
				return "", nil, fmt.Errorf("pnpm-workspace.yaml has catalogMode: strict, and its catalog allows %s %s, not %s", name, entry.scalar, version)
			}
			return "", nil, nil
		}
		if mode != "prefer" && mode != "strict" {
			return "", nil, nil
		}
		after, err := insertYAMLCatalogEntry(data, catalogHeader(catalog), name, prefix+version)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", path, err)
		}
		change, err := edit.NewChange(path, before, after)
		if err != nil {
			return "", nil, err
		}
		return ref, []edit.Change{change}, nil
	}
	return "", nil, nil
}

// pruneCatalogEntry removes the pnpm catalog entry dep refers to when the
// workspace turns on catalogPrune (or its old name cleanupUnusedCatalogs)
// and nothing else in the workspace refers to it: no other declaration in
// a workspace package.json, and no override in pnpm-workspace.yaml. All of
// them are read as pending leaves them.
func pruneCatalogEntry(pending []edit.Change, project ecosystem.Project, dep ecosystem.Dependency) ([]edit.Change, error) {
	path := filepath.Join(workspaceDir(project), "pnpm-workspace.yaml")
	if dep.VersionOwner != path {
		return nil, nil
	}
	before, err := edit.ReadBefore(pending, path)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return nil, err
	}
	doc := parseYAMLite(data)
	prune := doc.get("catalogPrune")
	if prune == nil {
		prune = doc.get("cleanupUnusedCatalogs")
	}
	if prune == nil || prune.scalar != "true" {
		return nil, nil
	}
	catalog := normalCatalog(strings.TrimPrefix(dep.Spec, "catalog:"))
	refersTo := func(name, spec string) bool {
		rest, ok := strings.CutPrefix(spec, "catalog:")
		return ok && name == dep.Name && normalCatalog(rest) == catalog
	}
	if overrides := doc.get("overrides"); overrides != nil && overrides.isMap {
		for _, key := range overrides.keys {
			if name, ok := overrideName(key, false); ok && refersTo(name, overrides.values[key].scalar) {
				return nil, nil
			}
		}
	}
	dir := filepath.Dir(path)
	manifests := expandWorkspaceGlobs(dir, doc.list("packages"))
	if fileExists(filepath.Join(dir, "package.json")) {
		manifests = append(manifests, filepath.Join(dir, "package.json"))
	}
	for _, manifestPath := range manifests {
		m, err := readPending(pending, manifestPath)
		if err != nil {
			return nil, fmt.Errorf("cannot tell whether the catalog entry for %s is still used: %w", dep.Name, err)
		}
		for _, section := range dependencySections {
			if manifestPath == project.Manifest && section == dep.Kind {
				continue
			}
			if refersTo(dep.Name, m.sections[section][dep.Name]) {
				return nil, nil
			}
		}
	}
	after, err := removeYAMLEntry(data, catalogHeader(catalog), dep.Name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	change, err := edit.NewChange(path, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{change}, nil
}

// readPending is readManifest of the file as pending leaves it.
func readPending(pending []edit.Change, path string) (*manifest, error) {
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return nil, err
	}
	return parseManifest(path, data)
}

func normalCatalog(name string) string {
	if name == "default" {
		return ""
	}
	return name
}

// yamlLines splits a YAML file into lines that keep their line endings.
func yamlLines(data []byte) []string { return strings.SplitAfter(string(data), "\n") }

// yamlLineInfo describes a line for block navigation.
type yamlLineInfo struct {
	indent  int
	key     string
	hasKey  bool
	isBlank bool // empty or a comment
}

func describeYAMLLine(raw string) yamlLineInfo {
	trimmed := strings.TrimLeft(raw, " ")
	text := strings.TrimRight(trimmed, "\r\n")
	if text == "" || strings.HasPrefix(text, "#") {
		return yamlLineInfo{isBlank: true}
	}
	key, _, ok := splitYAMLKey(strings.TrimRight(stripYAMLComment(text), " \t"))
	return yamlLineInfo{indent: len(raw) - len(trimmed), key: key, hasKey: ok}
}

// yamlBlock finds the block mapping at path: the index of its header line
// and the range of lines [start, end) of its body, which ends before the
// next line indented no deeper than the header. found is false when the
// path is missing; parent then reports how deep the search got.
type yamlBlockPos struct {
	header     int // -1 for the document itself
	start, end int
	indent     int // the body's indent, or -1 when the body is empty
}

func findYAMLBlock(lines []string, path []string) (yamlBlockPos, int, bool) {
	block := yamlBlockPos{header: -1, start: 0, end: len(lines), indent: 0}
	for depth, key := range path {
		found := false
		for i := block.start; i < block.end; i++ {
			info := describeYAMLLine(lines[i])
			if info.isBlank || info.indent != block.indent || !info.hasKey || info.key != key {
				continue
			}
			next := yamlBlockPos{header: i, start: i + 1, end: block.end, indent: -1}
			for j := i + 1; j < block.end; j++ {
				d := describeYAMLLine(lines[j])
				if d.isBlank {
					continue
				}
				if d.indent <= info.indent {
					next.end = j
					break
				}
				if next.indent < 0 {
					next.indent = d.indent
				}
			}
			block, found = next, true
			break
		}
		if !found {
			return block, depth, false
		}
		if block.indent < 0 && depth < len(path)-1 {
			return block, depth + 1, false
		}
	}
	return block, len(path), true
}

// lastContentLine is the index just past the last non-blank line of
// lines[start:end], so that an insertion goes before trailing comments and
// blank lines.
func lastContentLine(lines []string, start, end int) int {
	last := start
	for i := start; i < end; i++ {
		if !describeYAMLLine(lines[i]).isBlank {
			last = i + 1
		}
	}
	return last
}

func yamlNewline(data []byte) string {
	if strings.Contains(string(data), "\r\n") {
		return "\r\n"
	}
	return "\n"
}

// yamlIndentUnit is the indentation of the file's first indented line, or
// two spaces.
func yamlIndentUnit(lines []string) string {
	for _, line := range lines {
		info := describeYAMLLine(line)
		if !info.isBlank && info.indent > 0 {
			return strings.Repeat(" ", info.indent)
		}
	}
	return "  "
}

// yamlKey writes a mapping key, single-quoted when YAML needs it, as pnpm
// writes '@scope/name'.
func yamlKey(s string) string { return yamlScalar(s) }

// yamlScalar writes a plain scalar, or a single-quoted one when YAML would
// read the plain form as something else.
func yamlScalar(s string) string {
	quote := s == "" || strings.Contains(s, ": ") || strings.Contains(s, " #") || strings.HasSuffix(s, ":") ||
		strings.TrimSpace(s) != s
	if !quote {
		switch s[0] {
		case '@', '`', '!', '&', '*', '|', '>', '\'', '"', '%', '{', '}', '[', ']', ',', '#', '?', ':':
			quote = true
		case '-', '~':
			quote = len(s) == 1 || s[1] == ' '
		}
	}
	if quote {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return s
}

// insertYAMLCatalogEntry adds "name: spec" to the catalog block at header
// (["catalog"] or ["catalogs", name]) of a pnpm-workspace.yaml, before the
// first entry that sorts after name, creating the block when it is
// missing. A new top-level key goes before the first top-level key after
// packages that sorts after it, as pnpm places it.
func insertYAMLCatalogEntry(data []byte, header []string, name, spec string) ([]byte, error) {
	lines := yamlLines(data)
	nl := yamlNewline(data)
	unit := yamlIndentUnit(lines)
	if len(lines) > 0 && !strings.HasSuffix(lines[len(lines)-1], "\n") && lines[len(lines)-1] != "" {
		lines[len(lines)-1] += nl
	}
	entry := yamlKey(name) + ": " + yamlScalar(spec) + nl
	block, depth, found := findYAMLBlock(lines, header)
	if found {
		indent := block.indent
		if indent < 0 {
			indent = describeYAMLLine(lines[block.header]).indent + len(unit)
		}
		at := lastContentLine(lines, block.start, block.end)
		for i := block.start; i < block.end; i++ {
			info := describeYAMLLine(lines[i])
			if !info.isBlank && info.indent == indent && info.hasKey && name < info.key {
				at = i
				break
			}
		}
		return joinLines(lines, at, strings.Repeat(" ", indent)+entry), nil
	}
	// Build the missing levels of the path under the deepest one found.
	var text strings.Builder
	baseIndent := 0
	if depth > 0 {
		baseIndent = describeYAMLLine(lines[block.header]).indent + len(unit)
		if block.indent >= 0 {
			baseIndent = block.indent
		}
	}
	for k, key := range header[depth:] {
		text.WriteString(strings.Repeat(" ", baseIndent+k*len(unit)) + yamlKey(key) + ":" + nl)
	}
	text.WriteString(strings.Repeat(" ", baseIndent+(len(header)-depth)*len(unit)) + entry)
	newKey := header[depth]
	if depth > 0 {
		// Among the siblings of the parent block, sorted.
		at := lastContentLine(lines, block.start, block.end)
		for i := block.start; i < block.end; i++ {
			info := describeYAMLLine(lines[i])
			if !info.isBlank && info.indent == baseIndent && info.hasKey && newKey < info.key {
				at = i
				break
			}
		}
		return joinLines(lines, at, text.String()), nil
	}
	at := lastContentLine(lines, 0, len(lines))
	for i, line := range lines {
		info := describeYAMLLine(line)
		if !info.isBlank && info.indent == 0 && info.hasKey && info.key != "packages" && newKey < info.key {
			at = i
			break
		}
	}
	return joinLines(lines, at, text.String()), nil
}

func joinLines(lines []string, at int, insert string) []byte {
	var b strings.Builder
	for _, line := range lines[:at] {
		b.WriteString(line)
	}
	b.WriteString(insert)
	for _, line := range lines[at:] {
		b.WriteString(line)
	}
	return []byte(b.String())
}

// removeYAMLEntry deletes "name: ..." from the block at header, with any
// lines nested under it. A block left empty is deleted with its header, up
// to the top level, as pnpm's catalog pruning leaves no empty catalog.
func removeYAMLEntry(data []byte, header []string, name string) ([]byte, error) {
	lines := yamlLines(data)
	block, _, found := findYAMLBlock(lines, header)
	if !found {
		return nil, fmt.Errorf("no %s block", strings.Join(header, "."))
	}
	for i := block.start; i < block.end; i++ {
		info := describeYAMLLine(lines[i])
		if info.isBlank || info.indent != block.indent || !info.hasKey || info.key != name {
			continue
		}
		// The entry and the lines nested under it; comments and blank
		// lines after it belong to whatever follows.
		nested := i + 1
		for nested < block.end {
			if d := describeYAMLLine(lines[nested]); !d.isBlank && d.indent <= info.indent {
				break
			}
			nested++
		}
		end := lastContentLine(lines, i+1, nested)
		out := append(append([]string{}, lines[:i]...), lines[end:]...)
		if len(header) > 0 && !blockHasEntries(out, header) {
			if len(header) > 1 {
				return removeYAMLEntry([]byte(strings.Join(out, "")), header[:len(header)-1], header[len(header)-1])
			}
			return removeTopLevelKey(out, header[0]), nil
		}
		return []byte(strings.Join(out, "")), nil
	}
	return nil, fmt.Errorf("no %s entry for %s", strings.Join(header, "."), name)
}

func blockHasEntries(lines []string, header []string) bool {
	block, _, found := findYAMLBlock(lines, header)
	return found && block.indent >= 0
}

func removeTopLevelKey(lines []string, key string) []byte {
	block, _, found := findYAMLBlock(lines, []string{key})
	if !found {
		return []byte(strings.Join(lines, ""))
	}
	out := append(append([]string{}, lines[:block.header]...), lines[block.end:]...)
	return []byte(strings.Join(out, ""))
}
