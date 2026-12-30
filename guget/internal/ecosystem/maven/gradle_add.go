package maven

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// hasAPIConfiguration reports whether the build script applies a plugin
// that provides the api configuration: java-library, or the Android
// library plugin.
func hasAPIConfiguration(manifest string) bool {
	data, err := os.ReadFile(manifest)
	if err != nil {
		return false
	}
	for _, t := range lexScript(manifest, data).toks {
		if (t.kind == tStr || t.kind == tIdent) && (t.text == "java-library" || t.text == "com.android.library") {
			return true
		}
	}
	return false
}

// topBlock is the top-level block labelled label, or -1.
func (s *script) topBlock(label string) int {
	for b, blk := range s.blocks {
		if blk.parent < 0 && blk.label == label {
			if _, others, _ := s.blockReach(b); others {
				continue // project(":x").dependencies { }
			}
			return b
		}
	}
	return -1
}

// closeBrace is the index of the } token closing block b, or -1 when the
// script ends first.
func (s *script) closeBrace(b int) int {
	for i := len(s.toks) - 1; i >= 0; i-- {
		if s.toks[i].block == b && s.isPunct(i, "}") {
			return i
		}
	}
	return -1
}

// openBrace is the index of the { token opening block b.
func (s *script) openBrace(b int) int {
	for i, t := range s.toks {
		if t.block == b {
			return i - 1
		}
	}
	return -1
}

// tokEnd is the offset after token t, closing quotes included.
func (s *script) tokEnd(t token) int {
	if t.kind != tStr {
		return t.pos + len(t.text)
	}
	quote := 1
	if t.cstart == t.pos+3 {
		quote = 3
	}
	return min(t.cend+quote, len(s.src))
}

// statementEnd is the offset after the last token of the statement that
// starts at token i: the tokens up to the next statement of the same
// block, or the block's closing brace.
func (s *script) statementEnd(i int) int {
	b := s.toks[i].block
	last := i
	for j := i + 1; j < len(s.toks); j++ {
		t := s.toks[j]
		if t.block == b && (s.isPunct(j, "}") || (t.kind != tNL && s.statementStart(j))) {
			break
		}
		if t.kind != tNL && !(t.kind == tPunct && t.text == ";") {
			last = j
		}
	}
	return s.tokEnd(s.toks[last])
}

// scriptIndentUnit is one level of indentation in the script: the
// shallowest indentation of any line, else four spaces as Gradle's
// generated builds use.
func scriptIndentUnit(data []byte) string {
	best := ""
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" || len(trimmed) == len(line) {
			continue
		}
		in := line[:len(line)-len(trimmed)]
		if best == "" || len(in) < len(best) {
			best = in
		}
	}
	if best == "" {
		return "    "
	}
	return best
}

// declStyle is how a Groovy script writes declarations: with parentheses
// or without, and which quote.
type declStyle struct {
	parens bool
	quote  byte
}

// groovyStyle reads the style of the script's existing declarations in
// block b; with none, Groovy's usual implementation 'g:a:v'.
func (s *script) groovyStyle(b int) declStyle {
	style := declStyle{quote: '\''}
	for _, d := range s.decls() {
		if d.at < 0 || s.toks[d.at].block != b {
			continue
		}
		j := d.at + 1
		style.parens = s.isPunct(j, "(")
		if style.parens {
			j++
		}
		if s.isStr(j) {
			style.quote = s.src[s.toks[j].pos]
		}
		return style
	}
	return style
}

// declaration is one dependency statement: conf(arg) in Kotlin; in Groovy,
// conf arg or conf(arg) as the script writes them. arg is a string's
// content, or a catalog accessor when accessor is set.
func declaration(kotlin bool, style declStyle, conf, arg string, accessor bool) string {
	if !accessor {
		q := string(style.quote)
		if kotlin {
			q = `"`
		}
		arg = q + arg + q
	}
	if kotlin || style.parens {
		return conf + "(" + arg + ")"
	}
	return conf + " " + arg
}

// addGradle declares group:artifact in the project's build script. With a
// version catalog (gradle/libs.versions.toml) it adds a [libraries] entry
// in the catalog's own style, and a [versions] entry when the catalog keeps
// versions there, then declares conf(libs.alias); without one it declares
// conf("group:artifact:version") in the script's own quoting.
func (a *Adapter) addGradle(pending []edit.Change, project ecosystem.Project, group, artifact, version, kind string) ([]edit.Change, error) {
	manifest := project.Manifest
	if !isBuild(filepath.Base(manifest)) {
		return nil, fmt.Errorf("%s has no build script to declare dependencies in; create build.gradle.kts or build.gradle next to it", project.Name)
	}
	name := group + ":" + artifact
	for _, d := range project.Dependencies {
		if d.Name == name && d.Kind == kind {
			return nil, fmt.Errorf("%s already declares %s in %s", project.Name, name, kind)
		}
	}
	before, err := edit.ReadBefore(pending, manifest)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, manifest)
	if err != nil {
		return nil, err
	}
	s := lexScript(manifest, data)
	ref := a.gradleTarget(project)
	catalogPath := filepath.Join(ref.dir, "gradle", "libs.versions.toml")
	var out []edit.Change
	arg, accessor := group+":"+artifact+":"+version, false
	if fileExists(catalogPath) {
		alias, change, err := addCatalogLibrary(pending, catalogPath, group, artifact, version)
		if err != nil {
			return nil, err
		}
		if change != nil {
			out = append(out, *change)
		}
		arg, accessor = "libs."+normAlias(alias), true
	}
	after := data
	switch declared := gradleDeclared(s, kind, name, arg, accessor); declared {
	case "":
		after = insertDeclaration(s, kind, arg, accessor)
	default:
		// project does not declare it on disk: pending added it.
		if err := ecosystem.PendingAdded(manifest, name, declared, arg); err != nil {
			return nil, err
		}
	}
	c, err := edit.NewChange(manifest, before, after)
	if err != nil {
		return nil, err
	}
	return append([]edit.Change{c}, out...), nil
}

// gradleDeclared is how the script declares name in kind, as addGradle
// writes it: arg for the catalog accessor arg, or its coordinates with the
// version. It is empty when the script does not declare it there.
func gradleDeclared(s *script, kind, name, arg string, accessor bool) string {
	for _, d := range s.decls() {
		switch {
		case d.plugin || d.kind != kind:
		case accessor && d.accessor == arg:
			return arg
		case d.accessor == "" && d.name == name:
			return name + ":" + d.ver.text
		}
	}
	return ""
}

// insertDeclaration adds a kind declaration of arg to the script's
// top-level dependencies block: after the last declaration in the same
// configuration, or at the end of the block, creating the block at the end
// of the script when there is none.
func insertDeclaration(s *script, kind, arg string, accessor bool) []byte {
	return insertStatement(s, kind, func(style declStyle) string { return declaration(s.kotlin, style, kind, arg, accessor) })
}

// insertStatement is insertDeclaration for any statement: write gives its
// text in the block's quoting style, and kind places it after the last
// declaration in that configuration.
func insertStatement(s *script, kind string, write func(declStyle) string) []byte {
	data := s.src
	nl := newline(data)
	unit := scriptIndentUnit(data)
	b := s.topBlock("dependencies")
	if b < 0 {
		decl := write(declStyle{quote: '\''})
		text := "dependencies {" + nl + unit + decl + nl + "}" + nl
		prefix := ""
		switch {
		case len(data) == 0:
		case !bytes.HasSuffix(data, []byte("\n")):
			prefix = nl + nl
		case !bytes.HasSuffix(data, []byte("\n\n")) && !bytes.HasSuffix(data, []byte("\r\n\r\n")):
			prefix = nl
		}
		return splice(data, len(data), len(data), prefix+text)
	}
	decl := write(s.groovyStyle(b))
	open, closing := s.openBrace(b), s.closeBrace(b)
	blockIndent := lineIndent(data, s.toks[open].pos)
	if blockIndent == "" {
		blockIndent = leadingSpace(data, s.toks[open].pos)
	}
	indent := ""
	var lastSame, firstStmt = -1, -1
	for _, d := range s.decls() {
		if s.toks[d.at].block != b {
			continue
		}
		if firstStmt < 0 {
			firstStmt = d.at
		}
		if d.kind == kind && !d.plugin {
			lastSame = d.at
		}
	}
	for i := open + 1; i < len(s.toks) && i != closing && firstStmt < 0; i++ {
		if s.toks[i].block == b && s.toks[i].kind != tNL && s.statementStart(i) {
			firstStmt = i
		}
	}
	if firstStmt >= 0 {
		indent = lineIndent(data, s.toks[firstStmt].pos)
	}
	if indent == "" {
		indent = blockIndent + unit
	}
	if lastSame >= 0 {
		// After the statement's line.
		end := s.statementEnd(lastSame)
		if k := bytes.IndexByte(data[end:], '\n'); k >= 0 {
			at := end + k + 1
			return splice(data, at, at, indent+decl+nl)
		}
		return splice(data, len(data), len(data), nl+indent+decl)
	}
	if closing < 0 {
		return splice(data, len(data), len(data), nl+indent+decl+nl+"}"+nl)
	}
	pos := s.toks[closing].pos
	if lineIndent(data, pos) != "" || bytes.LastIndexByte(data[:pos], '\n') == pos-1 {
		// The } starts its line.
		at := bytes.LastIndexByte(data[:pos], '\n') + 1
		return splice(data, at, at, indent+decl+nl)
	}
	// dependencies {} or a block that ends on a line of code.
	before := bytes.TrimRight(data[:pos], " \t")
	return splice(data, len(before), pos, nl+indent+decl+nl+blockIndent)
}

// leadingSpace is the indentation of the line holding pos.
func leadingSpace(data []byte, pos int) string {
	start := bytes.LastIndexByte(data[:pos], '\n') + 1
	end := start
	for end < len(data) && (data[end] == ' ' || data[end] == '\t') {
		end++
	}
	return string(data[start:end])
}

// catalogStyle is how a catalog writes its libraries.
type catalogStyle struct {
	shorthand bool // alias = "group:artifact:version"
	groupName bool // { group = "g", name = "a", ... } rather than module
	ref       bool // version.ref into [versions]
}

// readCatalogStyle takes the style most of the catalog's libraries use;
// with none, Gradle's own: { module = "g:a", version.ref = "x" }.
func readCatalogStyle(c *catalog) catalogStyle {
	type count struct{ shorthand, groupName, ref, inline int }
	var n count
	entries := map[string]map[string]bool{}
	for _, v := range c.doc.Values {
		if len(v.Path) < 2 || v.Path[0] != "libraries" {
			continue
		}
		alias := v.Path[1]
		if entries[alias] == nil {
			entries[alias] = map[string]bool{}
		}
		entries[alias][strings.Join(v.Path[2:], ".")] = true
	}
	for _, fields := range entries {
		switch {
		case fields[""]:
			n.shorthand++
			continue
		case fields["group"]:
			n.groupName++
		}
		if fields["version.ref"] {
			n.ref++
		} else if fields["version"] {
			n.inline++
		}
	}
	total := len(entries)
	return catalogStyle{
		shorthand: total > 0 && n.shorthand*2 > total,
		groupName: total > 0 && n.groupName*2 > total,
		ref:       total == 0 || n.ref >= n.inline,
	}
}

// catalogAliasCandidates are aliases for group:artifact, the shortest
// first: the artifact, then prefixed with the group's last part, then with
// the whole group. A segment cannot start with a digit, and an alias
// cannot start with a reserved accessor (bundles, versions, plugins).
func catalogAliasCandidates(group, artifact string) []string {
	clean := func(s string) string {
		s = strings.ToLower(strings.NewReplacer(".", "-", "_", "-").Replace(s))
		var parts []string
		for _, p := range strings.Split(s, "-") {
			switch {
			case p == "":
			case len(parts) > 0 && isDigit(p[0]):
				parts[len(parts)-1] += p
			default:
				parts = append(parts, p)
			}
		}
		return strings.Join(parts, "-")
	}
	groupParts := strings.Split(group, ".")
	var out []string
	for _, c := range []string{
		clean(artifact),
		clean(groupParts[len(groupParts)-1] + "-" + artifact),
		clean(group + "-" + artifact),
	} {
		first, _, _ := strings.Cut(c, "-")
		if c == "" || !(c[0] >= 'a' && c[0] <= 'z') || first == "bundles" || first == "versions" || first == "plugins" ||
			c == "extensions" || c == "class" || c == "convention" || slices.Contains(out, c) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// addCatalogLibrary adds group:artifact at version to the catalog and
// returns its alias. A library the catalog already has at that version is
// reused as it is (change is nil); one at another version is refused. The
// catalog is read as pending leaves it.
func addCatalogLibrary(pending []edit.Change, path, group, artifact, version string) (string, *edit.Change, error) {
	c, err := loadCatalogReading("libs", path, func(path string) ([]byte, error) { return edit.ReadAfter(pending, path) })
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", path, err)
	}
	name := group + ":" + artifact
	var aliases []string
	for alias := range c.libraries {
		aliases = append(aliases, alias)
	}
	slices.Sort(aliases)
	for _, alias := range aliases {
		e := c.libraries[alias]
		if e.coordinate() != name {
			continue
		}
		v := c.version(e)
		if !v.present || v.value == version {
			return e.alias, nil, nil
		}
		if len(pending) > 0 {
			disk, err := loadCatalogReading("libs", path, func(path string) ([]byte, error) { return edit.ReadBefore(pending, path) })
			if err != nil {
				return "", nil, fmt.Errorf("%s: %w", path, err)
			}
			if _, ok := disk.libraries[alias]; !ok {
				return "", nil, ecosystem.PendingAdded(path, name, v.value, version)
			}
		}
		return "", nil, fmt.Errorf("the version catalog already has %s as libs.%s at %s; add it at that version, or update the catalog entry", name, alias, v.value)
	}
	style := readCatalogStyle(c)
	alias := ""
	for _, cand := range catalogAliasCandidates(group, artifact) {
		if _, taken := c.libraries[normAlias(cand)]; !taken {
			alias = cand
			break
		}
	}
	if alias == "" {
		return "", nil, fmt.Errorf("the version catalog already uses every alias guget would give %s; add it by hand", name)
	}
	data := c.doc.Data
	nl := newline(data)
	versionKey := ""
	if style.ref && !style.shorthand {
		for _, cand := range append([]string{alias}, catalogAliasCandidates(group, artifact)...) {
			v, taken := c.versions[normAlias(cand)]
			if !taken || (v.value == version && v.reason == "") {
				versionKey = cand
				if taken {
					versionKey = v.key
				}
				break
			}
		}
		if versionKey == "" {
			return "", nil, fmt.Errorf("the version catalog's [versions] already uses every key guget would give %s; add it by hand", name)
		}
	}
	var line string
	switch {
	case style.shorthand:
		line = alias + ` = "` + name + ":" + version + `"`
	default:
		coords := `module = "` + name + `"`
		if style.groupName {
			coords = `group = "` + group + `", name = "` + artifact + `"`
		}
		ver := `version = "` + version + `"`
		if versionKey != "" {
			ver = `version.ref = "` + versionKey + `"`
		}
		line = alias + " = { " + coords + ", " + ver + " }"
	}
	after := tomlInsert(data, "libraries", alias, line, nl)
	if _, exists := c.versions[normAlias(versionKey)]; versionKey != "" && !exists {
		after = tomlInsert(after, "versions", versionKey, versionKey+` = "`+version+`"`, nl)
	}
	before, err := edit.ReadBefore(pending, path)
	if err != nil {
		return "", nil, err
	}
	change, err := edit.NewChange(path, before, after)
	if err != nil {
		return "", nil, err
	}
	return alias, &change, nil
}

// tomlEntry is one key line of a TOML table, with any lines an array value
// continues onto: [start, end), end after the line ending.
type tomlEntry struct {
	key        string
	start, end int
}

// tomlTable is a [table] and its key lines. The root table has name "".
type tomlTable struct {
	name                   string
	headerStart, headerEnd int // the header line, end after its line ending
	entries                []tomlEntry
}

// tomlLayout finds the tables and key lines of a TOML document, tracking
// strings, comments, and brackets so a multi-line array stays one entry.
func tomlLayout(data []byte) []tomlTable {
	tables := []tomlTable{{name: ""}}
	depth := 0
	var current *tomlEntry
	inString := "" // the open multi-line string's delimiter
	for pos := 0; pos < len(data); {
		end := bytes.IndexByte(data[pos:], '\n')
		if end < 0 {
			end = len(data)
		} else {
			end += pos + 1
		}
		line := data[pos:end]
		trimmed := strings.TrimSpace(string(line))
		startDepth := depth
		if inString == "" && startDepth == 0 {
			switch {
			case strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "[["):
				closeAt := strings.Index(trimmed, "]")
				name := trimmed
				if closeAt > 0 {
					name = trimmed[1:closeAt]
				}
				name = strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(name), `"`, ""), " ", "")
				tables = append(tables, tomlTable{name: name, headerStart: pos, headerEnd: end})
				pos = end
				continue
			case trimmed == "" || strings.HasPrefix(trimmed, "#"):
				pos = end
				continue
			}
			key, _, _ := strings.Cut(trimmed, "=")
			t := &tables[len(tables)-1]
			t.entries = append(t.entries, tomlEntry{key: strings.TrimSpace(key), start: pos})
			current = &t.entries[len(t.entries)-1]
		}
		depth, inString = tomlScan(line, depth, inString)
		if current != nil {
			current.end = end
		}
		if depth == 0 && inString == "" {
			current = nil
		}
		pos = end
	}
	return tables
}

// tomlScan follows brackets and strings across one line.
func tomlScan(line []byte, depth int, inString string) (int, string) {
	for i := 0; i < len(line); i++ {
		if inString != "" {
			if bytes.HasPrefix(line[i:], []byte(inString)) {
				i += len(inString) - 1
				inString = ""
			} else if line[i] == '\\' && inString == `"""` {
				i++
			}
			continue
		}
		switch c := line[i]; c {
		case '#':
			return depth, ""
		case '"', '\'':
			triple := strings.Repeat(string(c), 3)
			if bytes.HasPrefix(line[i:], []byte(triple)) {
				inString = triple
				i += 2
				continue
			}
			for i++; i < len(line) && line[i] != c && line[i] != '\n'; i++ {
				if c == '"' && line[i] == '\\' {
					i++
				}
			}
		case '[', '{':
			depth++
		case ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return depth, inString
}

// tomlInsert adds line to table, creating the table when there is none:
// in sorted position when the table's keys are sorted, else after its last
// entry. A new [versions] goes before the first table, as Gradle's
// catalogs begin; any other new table goes at the end.
func tomlInsert(data []byte, table, key, line, nl string) []byte {
	tables := tomlLayout(data)
	for _, t := range tables[1:] {
		if t.name != table {
			continue
		}
		if len(t.entries) == 0 {
			return splice(data, t.headerEnd, t.headerEnd, ensureNL(data, t.headerEnd, nl)+line+nl)
		}
		sorted := true
		for i := 1; i < len(t.entries); i++ {
			if aliasOrder(t.entries[i-1].key) > aliasOrder(t.entries[i].key) {
				sorted = false
				break
			}
		}
		if sorted && len(t.entries) > 1 {
			for _, e := range t.entries {
				if aliasOrder(e.key) > aliasOrder(key) {
					return splice(data, e.start, e.start, line+nl)
				}
			}
		}
		last := t.entries[len(t.entries)-1]
		return splice(data, last.end, last.end, ensureNL(data, last.end, nl)+line+nl)
	}
	block := "[" + table + "]" + nl + line + nl
	if table == "versions" && len(tables) > 1 {
		at := tables[1].headerStart
		return splice(data, at, at, block+nl)
	}
	prefix := ""
	switch {
	case len(data) == 0:
	case !bytes.HasSuffix(data, []byte("\n")):
		prefix = nl + nl
	default:
		prefix = nl
	}
	return splice(data, len(data), len(data), prefix+block)
}

// ensureNL is the line ending to write before inserting at pos when the
// text before pos does not end its line (the last line of a file without
// a final newline).
func ensureNL(data []byte, pos int, nl string) string {
	if pos > 0 && data[pos-1] != '\n' {
		return nl
	}
	return ""
}

func aliasOrder(key string) string { return normAlias(strings.ToLower(strings.Trim(key, `"'`))) }

// removeGradle deletes a declaration from the project's build script, and
// the catalog entry it used when nothing else in the build refers to it.
// Plugins, bundles, and declarations outside the build script are refused.
func (a *Adapter) removeGradle(pending []edit.Change, project ecosystem.Project, index int) ([]edit.Change, error) {
	dep := project.Dependencies[index]
	switch {
	case dep.Kind == "plugin":
		return nil, errors.New("guget does not remove Gradle plugins; the build script may use what the plugin adds, so edit the plugins block by hand")
	case strings.Contains(dep.Spec, ".bundles."):
		return nil, fmt.Errorf("%s comes from the bundle %s, which declares other libraries too; edit the bundle or remove its declaration by hand", dep.Name, dep.Spec)
	case !isBuild(filepath.Base(project.Manifest)):
		return nil, errors.New("this project has no build script")
	}
	before, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	ordinal := 0
	for _, d := range project.Dependencies[:index] {
		if d.Name == dep.Name && d.Kind == dep.Kind && d.Spec == dep.Spec {
			ordinal++
		}
	}
	accessor := dep.Via == ecosystem.ViaCatalog && strings.Count(dep.Spec, ".") > 0 && !strings.Contains(dep.Spec, "$") && !strings.Contains(dep.Spec, ":")
	// alike are the declarations dep can be: those of its configuration
	// with its accessor, or with its coordinates.
	alike := func(s *script) (decls []gradleStatement, texts []string) {
		for _, d := range s.decls() {
			match := d.accessor == "" && d.name == dep.Name
			if accessor {
				match = d.accessor == dep.Spec
			}
			if d.plugin || d.kind != dep.Kind || !match {
				continue
			}
			st := gradleStatement{start: s.toks[d.at].pos, end: s.statementEnd(d.at), spec: d.ver.text}
			decls = append(decls, st)
			texts = append(texts, string(s.src[st.start:st.end]))
		}
		return decls, texts
	}
	decls, was := alike(lexScript(project.Manifest, before))
	at := -1
	for i, d := range decls {
		if !accessor && d.spec != dep.Spec {
			continue
		}
		if ordinal == 0 {
			at = i
			break
		}
		ordinal--
	}
	if at < 0 {
		return nil, fmt.Errorf("%s: no %s declaration of %s found; it changed since it was read", filepath.Base(project.Manifest), dep.Kind, dep.Name)
	}
	data := before
	if len(pending) > 0 {
		if data, err = edit.ReadAfter(pending, project.Manifest); err != nil {
			return nil, err
		}
		var now []string
		decls, now = alike(lexScript(project.Manifest, data))
		gone := false
		if at, gone, err = ecosystem.PendingAt(was, now, at); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", project.Manifest, dep.Name, err)
		}
		if gone {
			return changes(project.Manifest, before, data)
		}
	}
	after := removeStatement(data, decls[at].start, decls[at].end)
	c, err := edit.NewChange(project.Manifest, before, after)
	if err != nil {
		return nil, err
	}
	out := []edit.Change{c}
	if accessor && strings.HasSuffix(dep.VersionOwner, ".toml") {
		cc, err := a.dropCatalogLibrary(pending, project, dep, after)
		if err != nil {
			return nil, err
		}
		if cc != nil {
			out = append(out, *cc)
		}
	}
	return out, nil
}

// gradleStatement is where a declaration is written in a script, and its
// version as written.
type gradleStatement struct {
	start, end int
	spec       string
}

// removeStatement deletes data[start:end) with its line when the line
// holds nothing else but a trailing // comment.
func removeStatement(data []byte, start, end int) []byte {
	rest := end
	for rest < len(data) && (data[rest] == ' ' || data[rest] == '\t') {
		rest++
	}
	if bytes.HasPrefix(data[rest:], []byte("//")) {
		if k := bytes.IndexByte(data[rest:], '\n'); k >= 0 {
			end = rest + k
		} else {
			end = len(data)
		}
		for end > rest && data[end-1] == '\r' {
			end--
		}
	}
	return removeLines(data, start, end)
}

// dropCatalogLibrary removes the catalog's [libraries] entry for dep, and
// the [versions] entry it referred to, when no build script of the build and
// no other catalog entry or bundle refers to them. The files are read as
// pending leaves them, project's script as script.
func (a *Adapter) dropCatalogLibrary(pending []edit.Change, project ecosystem.Project, dep ecosystem.Dependency, script []byte) (*edit.Change, error) {
	catName, rest, _ := strings.Cut(dep.Spec, ".")
	read := func(path string) ([]byte, error) {
		if path == project.Manifest {
			return script, nil
		}
		return edit.ReadAfter(pending, path)
	}
	c, err := loadCatalogReading(catName, dep.VersionOwner, read)
	if err != nil {
		return nil, nil
	}
	entries, plugin, _ := c.lookup(rest)
	if plugin || len(entries) != 1 {
		return nil, nil
	}
	entry := entries[0]
	norm := normAlias(rest)
	for _, aliases := range c.bundles {
		if slices.Contains(aliases, norm) {
			return nil, nil
		}
	}
	ref := a.gradleTarget(project)
	chains := buildChains(ref.dir, read)
	if chains[catName+"."+norm] {
		return nil, nil
	}
	data := c.doc.Data
	var after []byte
	for _, t := range tomlLayout(data) {
		if t.name != "libraries" {
			continue
		}
		for _, e := range t.entries {
			if normAlias(strings.Trim(e.key, `"'`)) == norm {
				after = splice(data, e.start, e.end, "")
			}
		}
	}
	if after == nil {
		return nil, nil // written as a [libraries.alias] table: left alone
	}
	if entry.ref != "" {
		key := normAlias(entry.ref)
		used := chains[catName+".versions."+key]
		for alias, e := range c.libraries {
			used = used || (alias != norm && normAlias(e.ref) == key)
		}
		for _, e := range c.plugins {
			used = used || normAlias(e.ref) == key
		}
		if !used {
			for _, t := range tomlLayout(after) {
				if t.name != "versions" {
					continue
				}
				for _, e := range t.entries {
					if normAlias(strings.Trim(e.key, `"'`)) == key {
						after = splice(after, e.start, e.end, "")
						break
					}
				}
			}
		}
	}
	before, err := edit.ReadBefore(pending, dep.VersionOwner)
	if err != nil {
		return nil, err
	}
	change, err := edit.NewChange(dep.VersionOwner, before, after)
	if err != nil {
		return nil, err
	}
	return &change, nil
}

// buildChains lists every dotted identifier chain (libs.foo.bar,
// libs.versions.x) in the build scripts under dir, normalized as catalog
// aliases, reading them through read.
func buildChains(dir string, read func(string) ([]byte, error)) map[string]bool {
	out := map[string]bool{}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != dir && (skippedBuildDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".gradle") && !strings.HasSuffix(name, ".gradle.kts") {
			return nil
		}
		data, err := read(path)
		if err != nil {
			return nil
		}
		s := lexScript(path, data)
		for i := range s.toks {
			if s.toks[i].kind != tIdent || s.isPunct(i-1, ".") {
				continue
			}
			chain, _ := s.identChain(i)
			out[normAlias(chain)] = true
			// A prefix names a group of aliases (libs.androidx used as a
			// whole is rare, but libs.foo.bar.get() reads libs.foo.bar).
		}
		return nil
	})
	return out
}
