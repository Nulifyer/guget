package maven

import (
	"bufio"
	"bytes"
	"regexp"
	"strings"
)

// vsrc is how a Gradle declaration gives its version.
type vsrc struct {
	text       string // as written: a literal, "$v", "${expr}", or an identifier
	literal    bool   // text is a literal at [start, end) of the script
	start, end int
	ref        string // for an expression guget can follow: "var:NAME" or "catalog:libs:versions.x"
	none       bool
	reason     string // set when the version is an expression guget cannot follow
}

// gdecl is one dependency or plugin declaration in a Gradle script.
type gdecl struct {
	name     string // group:artifact, or a plugin id
	kind     string // configuration name, platform, or plugin
	plugin   bool
	accessor string // a catalog accessor (libs.foo.bar) instead of name and ver
	ver      vsrc
	// strict is set when a version { strictly(...) } block names one
	// version: a pin, as "1.2.3!!" is.
	strict bool
	// conf is the configuration a platform is declared in, and enforced is
	// set for an enforcedPlatform.
	conf     string
	enforced bool
	at       int // the token starting the declaration
}

// excludedConfs are calls inside dependencies {} that do not declare one.
var excludedConfs = map[string]bool{
	"exclude": true, "because": true, "force": true, "project": true, "files": true, "fileTree": true,
	"id": true, "apply": true, "println": true, "print": true, "if": true, "else": true, "for": true,
	"while": true, "return": true, "def": true, "val": true, "var": true, "version": true, "module": true,
	"from": true, "include": true, "add": true, "attributes": true, "capabilities": true, "artifact": true,
	"constraints": true, "components": true, "modules": true, "enforcedPlatform": true, "platform": true,
}

var (
	wholeBraced  = regexp.MustCompile(`^\$\{\s*([^{}]+?)\s*\}$`)
	wholeGroovy  = regexp.MustCompile(`^\$([A-Za-z_][\w.]*[\w])$|^\$([A-Za-z_])$`)
	wholeKotlin  = regexp.MustCompile(`^\$([A-Za-z_]\w*)$`)
	catalogVerRe = regexp.MustCompile(`^(\w+)\.versions\.([\w.]+?)(?:\.get\(\))?$`)
	varRefRes    = []*regexp.Regexp{
		regexp.MustCompile(`^(?:(?:rootProject|project)\.)?(?:(?:ext|extra)\.)?([A-Za-z_]\w*)$`),
		regexp.MustCompile(`^(?:(?:rootProject|project)\.)?(?:ext|extra|properties)\[\s*["']([\w.\-]+)["']\s*\](?:\s+as\s+String\??)?$`),
		regexp.MustCompile(`^(?:(?:rootProject|project)\.)?(?:property|findProperty)\(\s*["']([\w.\-]+)["']\s*\)(?:\s+as\s+String\??)?$`),
		regexp.MustCompile(`^providers\.gradleProperty\(\s*["']([\w.\-]+)["']\s*\)(?:\.get\(\))?$`),
	}
)

// refOf turns an expression that names a version into a reference guget
// can follow, or "" when it cannot.
func refOf(expr string) string {
	expr = strings.TrimSpace(expr)
	if m := catalogVerRe.FindStringSubmatch(expr); m != nil {
		return "catalog:" + m[1] + ":versions." + m[2]
	}
	for _, re := range varRefRes {
		if m := re.FindStringSubmatch(expr); m != nil {
			return "var:" + m[1]
		}
	}
	return ""
}

// interpolationRef returns the expression of a string that is exactly one
// interpolation ("$v", "${v}"), or "" when it is not.
func (s *script) interpolationRef(text string) (string, bool) {
	if m := wholeBraced.FindStringSubmatch(text); m != nil {
		return m[1], true
	}
	re := wholeGroovy
	if s.kotlin {
		re = wholeKotlin
	}
	if m := re.FindStringSubmatch(text); m != nil {
		for _, g := range m[1:] {
			if g != "" {
				return g, true
			}
		}
	}
	return "", false
}

// versionFrom describes a version written as text at [start, ...) of the
// script.
func (s *script) versionFrom(text string, start int) vsrc {
	v := vsrc{text: text}
	switch {
	case text == "":
		v.none = true
	case strings.Contains(text, "$"):
		if expr, ok := s.interpolationRef(text); ok {
			if v.ref = refOf(expr); v.ref != "" {
				return v
			}
		}
		v.reason = "version comes from a build script expression"
	default:
		v.literal, v.start, v.end = true, start, start+len(text)
	}
	return v
}

// identVersion is a version given by an identifier: version kotlinVersion.
func identVersion(chain string) vsrc {
	v := vsrc{text: chain, ref: refOf(chain)}
	if v.ref == "" {
		v.reason = "version comes from a build script expression"
	}
	return v
}

// splitCoordinate splits "g:a:v" at colons outside ${...}.
func splitCoordinate(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
		case ':':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

// coordinate reads "group:artifact[:version[:classifier]][@ext]" from string
// token t.
func (s *script) coordinate(t token) (gdecl, bool) {
	parts := splitCoordinate(t.text)
	if len(parts) < 2 || len(parts) > 4 {
		return gdecl{}, false
	}
	group, artifact := parts[0], parts[1]
	if len(parts) == 2 {
		artifact, _, _ = strings.Cut(artifact, "@")
	}
	if !validCoord(group) || !validCoord(artifact) {
		return gdecl{}, false
	}
	d := gdecl{name: group + ":" + artifact}
	version := ""
	if len(parts) >= 3 {
		version, _, _ = strings.Cut(parts[2], "@")
	}
	d.ver = s.versionFrom(version, t.cstart+len(parts[0])+1+len(parts[1])+1)
	return d, true
}

func validCoord(s string) bool {
	return s != "" && !strings.ContainsAny(s, "$ \t/\\{}\"'")
}

// decls lists the script's dependency and plugin declarations.
func (s *script) decls() []gdecl {
	var out []gdecl
	for i, t := range s.toks {
		if t.kind != tIdent || !s.statementStart(i) {
			continue
		}
		switch {
		case s.inBlock(i, "dependencies", "constraints"):
			if d, ok := s.depAt(i); ok {
				d.at = i
				out = append(out, d)
			}
		case s.inBlock(i, "plugins"):
			if d, ok := s.pluginAt(i); ok {
				d.at = i
				out = append(out, d)
			}
		}
	}
	return out
}

func (s *script) depAt(i int) (gdecl, bool) {
	conf := s.toks[i].text
	if excludedConfs[conf] {
		return gdecl{}, false
	}
	j := i + 1
	if s.isPunct(j, "(") {
		j = s.skipNL(j + 1)
	}
	kind, enforced := conf, false
	if (s.isIdent(j, "platform") || s.isIdent(j, "enforcedPlatform")) && s.isPunct(j+1, "(") {
		kind, enforced = "platform", s.isIdent(j, "enforcedPlatform")
		j = s.skipNL(j + 2)
	}
	if j >= len(s.toks) {
		return gdecl{}, false
	}
	switch {
	case s.isStr(j):
		d, ok := s.coordinate(s.toks[j])
		if !ok {
			return gdecl{}, false
		}
		if s.isPunct(j+1, "+") {
			d.ver = vsrc{text: d.ver.text, reason: "version comes from a build script expression"}
		}
		if d.ver.none {
			if ver, strict, ok := s.versionBlock(j); ok {
				d.ver, d.strict = ver, strict
			}
		}
		d.kind, d.conf, d.enforced = kind, conf, enforced
		return d, true
	case s.toks[j].kind == tIdent && (s.isPunct(j+1, ":") || s.isPunct(j+1, "=")) && s.toks[j].text == "group":
		d, ok := s.mapNotation(j, kind)
		d.conf, d.enforced = conf, enforced
		return d, ok
	case s.toks[j].kind == tIdent && s.isPunct(j+1, "."):
		chain, _ := s.identChain(j)
		return gdecl{kind: kind, conf: conf, enforced: enforced, accessor: chain}, true
	}
	return gdecl{}, false
}

// versionBlock reads the version { } block of a declaration whose
// coordinate string, with no version, is token j:
//
//	implementation("g:a") { version { strictly("1.0") } }
//	implementation('g:a') { version { require '1.0' } }
//
// A require alone is an ordinary version and a strictly alone naming one
// version is a pin (strict). Anything else (prefer, reject, a range, or
// several calls) is a rich version constraint, which guget shows but does
// not edit. ok is false when there is no such block.
func (s *script) versionBlock(j int) (ver vsrc, strict, ok bool) {
	k := j + 1
	if s.isPunct(k, ")") {
		k++
	}
	if !s.isPunct(k, "{") || k+1 >= len(s.toks) {
		return vsrc{}, false, false
	}
	dep := s.toks[k+1].block
	type call struct {
		name string
		arg  int // the string argument's token, or -1
	}
	var calls []call
	for i := k + 1; i < len(s.toks); i++ {
		t := s.toks[i]
		if t.block == dep && s.isPunct(i, "}") {
			break
		}
		if t.kind != tIdent || t.block < 0 || s.blocks[t.block].label != "version" || s.blocks[t.block].parent != dep || !s.statementStart(i) {
			continue
		}
		if t.text == "because" {
			continue
		}
		c := call{name: t.text, arg: -1}
		switch {
		case s.isPunct(i+1, "(") && s.isStr(i+2) && s.isPunct(i+3, ")"):
			c.arg = i + 2
		case s.isStr(i + 1):
			c.arg = i + 1
		}
		calls = append(calls, c)
	}
	if len(calls) == 0 {
		return vsrc{}, false, false
	}
	if c := calls[0]; len(calls) == 1 && c.arg >= 0 && (c.name == "require" || c.name == "strictly") {
		t := s.toks[c.arg]
		v := s.versionFrom(t.text, t.cstart)
		if v.reason == "" && (v.ref != "" || isPlainVersion(t.text)) {
			return v, c.name == "strictly", true
		}
	}
	for _, name := range []string{"strictly", "require", "prefer"} {
		for _, c := range calls {
			if c.name == name && c.arg >= 0 {
				text := s.toks[c.arg].text
				return vsrc{text: text, reason: "rich version constraint (" + name + " " + text + ")"}, false, true
			}
		}
	}
	return vsrc{reason: "rich version constraint"}, false, true
}

// mapNotation reads group: 'g', name: 'a', version: 'v' (Groovy) or
// group = "g", name = "a", version = "v" (Kotlin named arguments).
func (s *script) mapNotation(j int, kind string) (gdecl, bool) {
	values := map[string]int{} // key -> value token index
	chains := map[string]string{}
	for j < len(s.toks) && s.toks[j].kind == tIdent && (s.isPunct(j+1, ":") || s.isPunct(j+1, "=")) {
		key := s.toks[j].text
		v := j + 2
		switch {
		case s.isStr(v):
			values[key] = v
			j = v + 1
		case v < len(s.toks) && s.toks[v].kind == tIdent:
			chains[key], j = s.identChain(v)
		default:
			return gdecl{}, false
		}
		if !s.isPunct(j, ",") {
			break
		}
		j = s.skipNL(j + 1)
	}
	g, okG := values["group"]
	n, okN := values["name"]
	if !okG || !okN || !validCoord(s.toks[g].text) || !validCoord(s.toks[n].text) {
		return gdecl{}, false
	}
	d := gdecl{name: s.toks[g].text + ":" + s.toks[n].text, kind: kind}
	vi, hasVersion := values["version"]
	switch {
	case hasVersion:
		t := s.toks[vi]
		d.ver = s.versionFrom(t.text, t.cstart)
	case chains["version"] != "":
		d.ver = identVersion(chains["version"])
	default:
		d.ver = vsrc{none: true}
	}
	return d, true
}

func (s *script) pluginAt(i int) (gdecl, bool) {
	j := i + 1
	var d gdecl
	switch s.toks[i].text {
	case "id", "kotlin":
		paren := s.isPunct(j, "(")
		if paren {
			j++
		}
		if !s.isStr(j) || s.toks[j].interp {
			return gdecl{}, false
		}
		d.name = s.toks[j].text
		if s.toks[i].text == "kotlin" {
			if !paren {
				return gdecl{}, false
			}
			d.name = "org.jetbrains.kotlin." + d.name
		}
		j++
		if paren {
			if !s.isPunct(j, ")") {
				return gdecl{}, false
			}
			j++
		}
	case "alias":
		if !s.isPunct(j, "(") {
			return gdecl{}, false
		}
		chain, k := s.identChain(j + 1)
		if chain == "" || !s.isPunct(k, ")") {
			return gdecl{}, false
		}
		return gdecl{kind: "plugin", plugin: true, accessor: chain}, true
	default:
		return gdecl{}, false
	}
	d.kind, d.plugin = "plugin", true
	switch {
	case s.isIdent(j, "version"):
		j++
		if s.isPunct(j, "(") {
			j++
		}
	case s.isPunct(j, ".") && s.isIdent(j+1, "version") && s.isPunct(j+2, "("):
		j += 3
	default:
		return gdecl{}, false // no version: applied from elsewhere
	}
	switch {
	case s.isStr(j):
		t := s.toks[j]
		d.ver = s.versionFrom(t.text, t.cstart)
	case j < len(s.toks) && s.toks[j].kind == tIdent:
		chain, _ := s.identChain(j)
		d.ver = identVersion(chain)
	default:
		return gdecl{}, false
	}
	return d, true
}

// gdef is a variable or extra property defined in a script with a string.
type gdef struct {
	name      string
	tok       int  // the value's string token
	ext       bool // visible to other projects (ext/extra), not a local
	delegated bool // val x: String by project: the value is a Gradle property
}

var extChain = regexp.MustCompile(`^(?:(?:rootProject|project)\.)?ext\.([A-Za-z_]\w*)$`)
var extHolder = regexp.MustCompile(`^(?:(?:rootProject|project)\.)?(?:ext|extra)$`)
var modifiers = map[string]bool{"private": true, "internal": true, "public": true, "const": true, "final": true, "static": true, "protected": true}

// defs lists the string variables and extra properties the script defines.
// The last definition of a name wins.
func (s *script) defs() map[string]gdef {
	if s.vars != nil {
		return s.vars
	}
	out := map[string]gdef{}
	s.vars = out
	for i := range s.toks {
		if s.toks[i].kind != tIdent || !s.statementStart(i) {
			continue
		}
		j := i
		for j < len(s.toks) && s.toks[j].kind == tIdent && modifiers[s.toks[j].text] {
			j++
		}
		if d, ok := s.defAt(j); ok {
			out[d.name] = d
		}
	}
	return out
}

func (s *script) defAt(j int) (gdef, bool) {
	if j >= len(s.toks) || s.toks[j].kind != tIdent {
		return gdef{}, false
	}
	switch s.toks[j].text {
	case "def", "val", "var", "String":
		if j+1 >= len(s.toks) || s.toks[j+1].kind != tIdent {
			return gdef{}, false
		}
		name := s.toks[j+1].text
		k := j + 2
		if s.isPunct(k, ":") {
			k += 2
			if s.isPunct(k, "?") {
				k++
			}
		}
		switch {
		case s.isPunct(k, "=") && s.isStr(k+1):
			return gdef{name: name, tok: k + 1}, true
		case s.isIdent(k, "by") && s.isIdent(k+1, "extra") && s.isPunct(k+2, "(") && s.isStr(k+3):
			return gdef{name: name, tok: k + 3, ext: true}, true
		case s.isIdent(k, "by") && (s.isIdent(k+1, "project") || s.isIdent(k+1, "settings") || s.isIdent(k+1, "rootProject") || s.isIdent(k+1, "extra")):
			return gdef{name: name, tok: -1, delegated: true}, true
		}
		return gdef{}, false
	}
	if s.inBlock(j, "ext") {
		if s.isPunct(j+1, "=") && s.isStr(j+2) {
			return gdef{name: s.toks[j].text, tok: j + 2, ext: true}, true
		}
		if s.isIdent(j, "set") && s.isPunct(j+1, "(") && s.isStr(j+2) && s.isPunct(j+3, ",") && s.isStr(j+4) {
			return gdef{name: s.toks[j+2].text, tok: j + 4, ext: true}, true
		}
	}
	chain, k := s.identChain(j)
	if m := extChain.FindStringSubmatch(chain); m != nil && s.isPunct(k, "=") && s.isStr(k+1) {
		return gdef{name: m[1], tok: k + 1, ext: true}, true
	}
	if extHolder.MatchString(chain) && s.isPunct(k, "[") && s.isStr(k+1) && s.isPunct(k+2, "]") && s.isPunct(k+3, "=") && s.isStr(k+4) {
		return gdef{name: s.toks[k+1].text, tok: k + 4, ext: true}, true
	}
	if strings.HasSuffix(chain, ".set") && extHolder.MatchString(strings.TrimSuffix(chain, ".set")) &&
		s.isPunct(k, "(") && s.isStr(k+1) && s.isPunct(k+2, ",") && s.isStr(k+3) {
		return gdef{name: s.toks[k+1].text, tok: k + 3, ext: true}, true
	}
	return gdef{}, false
}

// settingsInfo is what a settings script says about the build's projects.
type settingsInfo struct {
	rootName   string
	includes   []string          // project paths: ":app", ":lib:core"
	projectDir map[string]string // project path -> directory relative to the settings dir
	catalogs   map[string]string // catalog name -> file relative to the settings dir
	// includeBuilds are the directories of included builds, relative to
	// the settings dir: includeBuild("build-logic").
	includeBuilds []string
}

func normProjectPath(p string) string {
	if !strings.HasPrefix(p, ":") {
		p = ":" + p
	}
	return p
}

func (s *script) settings() settingsInfo {
	info := settingsInfo{projectDir: map[string]string{}, catalogs: map[string]string{}}
	for i, t := range s.toks {
		if t.kind != tIdent {
			continue
		}
		switch t.text {
		case "include":
			if !s.statementStart(i) {
				continue
			}
			j := i + 1
			if s.isPunct(j, "(") {
				j = s.skipNL(j + 1)
			}
			for s.isStr(j) {
				if !s.toks[j].interp {
					info.includes = append(info.includes, normProjectPath(s.toks[j].text))
				}
				j++
				if !s.isPunct(j, ",") {
					break
				}
				j = s.skipNL(j + 1)
			}
		case "project":
			// project(":x").projectDir = file("dir") / new File(settingsDir, "dir")
			if !(s.isPunct(i+1, "(") && s.isStr(i+2) && s.isPunct(i+3, ")") && s.isPunct(i+4, ".") && s.isIdent(i+5, "projectDir") && s.isPunct(i+6, "=")) {
				continue
			}
			path := normProjectPath(s.toks[i+2].text)
			j := i + 7
			if s.isIdent(j, "new") {
				j++
			}
			switch {
			case s.isIdent(j, "file") && s.isPunct(j+1, "(") && s.isStr(j+2):
				info.projectDir[path] = s.toks[j+2].text
			case s.isIdent(j, "File") && s.isPunct(j+1, "(") && (s.isIdent(j+2, "settingsDir") || s.isIdent(j+2, "rootDir")) && s.isPunct(j+3, ",") && s.isStr(j+4):
				info.projectDir[path] = s.toks[j+4].text
			}
		case "includeBuild":
			j := i + 1
			if s.isPunct(j, "(") {
				j++
			}
			if s.isStr(j) && !s.toks[j].interp {
				info.includeBuilds = append(info.includeBuilds, s.toks[j].text)
			}
		case "rootProject":
			if s.isPunct(i+1, ".") && s.isIdent(i+2, "name") && s.isPunct(i+3, "=") && s.isStr(i+4) {
				info.rootName = s.toks[i+4].text
			}
		case "from":
			// versionCatalogs { create("deps") { from(files("x.toml")) } } or
			// versionCatalogs { deps { from(files('x.toml')) } }
			if !(s.isPunct(i+1, "(") && s.isIdent(i+2, "files") && s.isPunct(i+3, "(") && s.isStr(i+4)) {
				continue
			}
			b := t.block
			if b < 0 || s.blocks[b].parent < 0 || s.blocks[s.blocks[b].parent].label != "versionCatalogs" {
				continue
			}
			name := s.blocks[b].label
			if name == "create" || name == "register" {
				name = s.blocks[b].arg
			}
			if name != "" {
				info.catalogs[name] = s.toks[i+4].text
			}
		}
	}
	return info
}

// underBlock reports whether token i sits anywhere inside a block labelled
// label.
func (s *script) underBlock(i int, label string) bool {
	for b := s.toks[i].block; b >= 0; b = s.blocks[b].parent {
		if s.blocks[b].label == label {
			return true
		}
	}
	return false
}

// registeredPlugins lists the plugin ids a plugin build registers in
// gradlePlugin { plugins { ... } }: literal ids, and catalog accessors
// (id = libs.plugins.x.get().pluginId) for the caller to resolve.
func (s *script) registeredPlugins() (ids, accessors []string) {
	for i, t := range s.toks {
		if t.kind != tIdent || t.text != "id" || !s.statementStart(i) || !s.underBlock(i, "gradlePlugin") {
			continue
		}
		j := i + 1
		if s.isPunct(j, "=") || s.isPunct(j, "(") {
			j++
		}
		switch {
		case s.isStr(j) && !s.toks[j].interp:
			ids = append(ids, s.toks[j].text)
		case j < len(s.toks) && s.toks[j].kind == tIdent:
			if chain, _ := s.identChain(j); strings.Contains(chain, ".plugins.") {
				accessors = append(accessors, chain)
			}
		}
	}
	return ids, accessors
}

// gradleShortcuts are the repository functions Gradle predefines.
// mavenLocal is a directory on this machine, never asked over HTTP.
var gradleShortcuts = map[string]string{"mavenCentral": idCentral, "google": idGoogle, "gradlePluginPortal": idPortal, "mavenLocal": idMavenLocal}

// contentRules are the repository content filters guget honours, with the
// number of string arguments each takes.
var contentRules = map[string]int{
	"includeGroup": 1, "includeGroupByRegex": 1, "includeGroupAndSubgroups": 1, "includeModule": 2, "includeModuleByRegex": 2,
	"excludeGroup": 1, "excludeGroupByRegex": 1, "excludeGroupAndSubgroups": 1, "excludeModule": 2, "excludeModuleByRegex": 2,
}

// repoScope is the repository handler a declaration adds to. Gradle keeps
// one per project, one in the settings for dependencyResolutionManagement,
// one for pluginManagement, and one per buildscript block.
type repoScope int

const (
	scopeProject  repoScope = iota // the script's own project: repositories { }
	scopeAll                       // allprojects { repositories { } }: this project and the ones below
	scopeChildren                  // subprojects { repositories { } }: the projects below only
	scopeSettings                  // dependencyResolutionManagement { repositories { } }
	scopePlugins                   // pluginManagement { repositories { } }
	scopeScript                    // buildscript { repositories { } }: the script's own classpath
)

// repoScope is the handler a repository declared at token i adds to.
func (s *script) repoScope(i int) repoScope {
	switch {
	case s.underBlock(i, "pluginManagement"):
		return scopePlugins
	case s.underBlock(i, "buildscript"):
		return scopeScript
	case s.underBlock(i, "dependencyResolutionManagement"):
		return scopeSettings
	case s.underBlock(i, "subprojects"):
		return scopeChildren
	case s.underBlock(i, "allprojects"):
		return scopeAll
	}
	return scopeProject
}

// repositoriesMode is the settings script's
// dependencyResolutionManagement.repositoriesMode: PREFER_PROJECT (the
// default), PREFER_SETTINGS, or FAIL_ON_PROJECT_REPOS.
func (s *script) repositoriesMode() string {
	mode := "PREFER_PROJECT"
	for i, t := range s.toks {
		if t.kind != tIdent || !s.underBlock(i, "dependencyResolutionManagement") {
			continue
		}
		switch t.text {
		case "PREFER_PROJECT", "PREFER_SETTINGS", "FAIL_ON_PROJECT_REPOS":
			mode = t.text
		}
	}
	return mode
}

// declaredRepo is one repository declaration of a script.
type declaredRepo struct {
	tok   int // the declaring token
	block int // the repository's own { } block, or -1
	ref   repoRef
	scope repoScope
	// exclusive is the exclusiveContent block whose forRepository declares
	// the repository, or -1.
	exclusive int
}

// exclusiveFilter is the filter of an exclusiveContent block: the
// artifacts it matches come only from the repositories its forRepository
// declares, and no other repository of the same handler is asked for them.
type exclusiveFilter struct {
	block int
	scope repoScope
	rules string // include rules, in repoRef.content's form
}

// declaredRepos lists the script's repository declarations in order, each
// with its content filter.
func (s *script) declaredRepos() []declaredRepo {
	repos, _ := s.repoDecls()
	return repos
}

// repoDecls lists the script's repository declarations in order, each with
// its own content filter, and its exclusiveContent filters.
func (s *script) repoDecls() ([]declaredRepo, []exclusiveFilter) {
	var repos []declaredRepo
	declared := func(tok, block int, ref repoRef) declaredRepo {
		d := declaredRepo{tok: tok, block: block, ref: ref, scope: s.repoScope(tok), exclusive: -1}
		for b := s.toks[tok].block; b >= 0; b = s.blocks[b].parent {
			label := s.blocks[b].label
			if p := s.blocks[b].parent; (label == "forRepository" || label == "forRepositories") && p >= 0 && s.blocks[p].label == "exclusiveContent" {
				d.exclusive = p
				break
			}
		}
		return d
	}
	// blockAfter is the block a { at token k opens, or -1 when there is
	// none at k.
	blockAfter := func(k int) int {
		if s.isPunct(k, "{") && k+1 < len(s.toks) {
			return s.toks[k+1].block
		}
		return -1
	}
	// closeParen is the token after the ) matching the ( at token k.
	closeParen := func(k int) int {
		depth := 0
		for ; k < len(s.toks); k++ {
			if s.isPunct(k, "(") {
				depth++
			} else if s.isPunct(k, ")") {
				if depth--; depth == 0 {
					return k + 1
				}
			}
		}
		return k
	}
	urlAt := func(j int) string {
		if s.isStr(j) && !s.toks[j].interp {
			return cleanRepoURL(s.toks[j].text)
		}
		return ""
	}
	for i, t := range s.toks {
		if t.kind != tIdent {
			continue
		}
		switch {
		case gradleShortcuts[t.text] != "" && s.underBlock(i, "repositories") && !s.isPunct(i-1, "."):
			// google(), google { ... }, google() { ... }
			switch {
			case s.isPunct(i+1, "(") && s.isPunct(i+2, ")"):
				repos = append(repos, declared(i, blockAfter(i+3), repoRef{id: gradleShortcuts[t.text]}))
			case s.isPunct(i+1, "{"):
				repos = append(repos, declared(i, blockAfter(i+1), repoRef{id: gradleShortcuts[t.text]}))
			}
		case t.text == "maven" && s.isPunct(i+1, "("):
			j := i + 2
			if s.isIdent(j, "url") && s.isPunct(j+1, "=") {
				j += 2
			}
			if s.isIdent(j, "uri") && s.isPunct(j+1, "(") {
				j += 2
			}
			if u := urlAt(j); u != "" {
				repos = append(repos, declared(i, blockAfter(closeParen(i+1)), repoRef{url: u}))
			}
		case (t.text == "url" || t.text == "setUrl") && s.inBlock(i, "maven"):
			j := i + 1
			if s.isPunct(j, "=") || s.isPunct(j, "(") {
				j++
			}
			if s.isIdent(j, "uri") && s.isPunct(j+1, "(") {
				j += 2
			}
			if u := urlAt(j); u != "" {
				repos = append(repos, declared(i, t.block, repoRef{url: u}))
			}
		}
	}
	var filters []exclusiveFilter
	for b, blk := range s.blocks {
		if open := s.openBrace(b); blk.label == "exclusiveContent" && open >= 0 {
			filters = append(filters, exclusiveFilter{block: b, scope: s.repoScope(open)})
		}
	}
	// Content filters belong to the repository whose block holds them; an
	// exclusiveContent filter { } belongs to its exclusiveContent block.
	for i, t := range s.toks {
		n := contentRules[t.text]
		if t.kind != tIdent || n == 0 || !(s.underBlock(i, "content") || s.underBlock(i, "mavenContent") || s.underBlock(i, "filter")) {
			continue
		}
		first := i + 1 // Groovy's includeGroup 'g'
		if s.isPunct(first, "(") {
			first++
		}
		args := []string{t.text}
		for k := range n {
			j := first + 2*k
			if !s.isStr(j) || s.toks[j].interp || (k > 0 && !s.isPunct(j-1, ",")) {
				args = nil
				break
			}
			args = append(args, unescapeGradle(s.toks[j].text))
		}
		if args == nil {
			continue
		}
		for b := t.block; b >= 0; b = s.blocks[b].parent {
			found := false
			for r := range repos {
				if repos[r].block == b {
					repos[r].ref.content = appendRule(repos[r].ref.content, args)
					found = true
				}
			}
			if s.blocks[b].label == "exclusiveContent" && strings.HasPrefix(args[0], "include") {
				for f := range filters {
					if filters[f].block == b {
						filters[f].rules = appendRule(filters[f].rules, args)
						found = true
					}
				}
			}
			if found {
				break
			}
		}
	}
	return repos, filters
}

// excludeRules turns include rules into the exclude rules matching the
// same artifacts.
func excludeRules(rules string) string {
	if rules == "" {
		return ""
	}
	var out []string
	for _, line := range strings.Split(rules, "\n") {
		out = append(out, "exclude"+strings.TrimPrefix(line, "include"))
	}
	return strings.Join(out, "\n")
}

// unescapeGradle undoes a string literal's backslash escapes, so that
// "com\\.android.*" is the regular expression com\.android.*.
func unescapeGradle(text string) string {
	if !strings.Contains(text, "\\") {
		return text
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+1 < len(text) {
			i++
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// propsFile is a gradle.properties file with each value's byte range.
type propsFile struct {
	path    string
	data    []byte
	entries map[string]propEntry
}

type propEntry struct {
	value      string
	start, end int
	editable   bool
}

func parseProperties(path string, data []byte) *propsFile {
	p := &propsFile{path: path, data: data, entries: map[string]propEntry{}}
	offset := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), len(data)+1)
	sc.Split(scanLinesKeepEnd)
	continued := false
	for sc.Scan() {
		raw := sc.Bytes()
		lineStart := offset
		offset += len(raw)
		line := strings.TrimRight(string(raw), "\r\n")
		wasContinued := continued
		continued = strings.HasSuffix(line, "\\") && !strings.HasSuffix(line, "\\\\")
		if wasContinued {
			continue
		}
		trimmed := strings.TrimLeft(line, " \t\f")
		if trimmed == "" || trimmed[0] == '#' || trimmed[0] == '!' {
			continue
		}
		lead := len(line) - len(trimmed)
		k := 0
		for k < len(trimmed) && trimmed[k] != '=' && trimmed[k] != ':' && trimmed[k] != ' ' && trimmed[k] != '\t' {
			if trimmed[k] == '\\' {
				k++
			}
			k++
		}
		k = min(k, len(trimmed))
		key := trimmed[:k]
		rest := trimmed[k:]
		v := strings.TrimLeft(rest, " \t\f")
		if v != "" && (v[0] == '=' || v[0] == ':') {
			v = strings.TrimLeft(v[1:], " \t\f")
		}
		value := strings.TrimRight(v, " \t\f")
		start := lineStart + lead + k + (len(rest) - len(v))
		p.entries[key] = propEntry{
			value: value, start: start, end: start + len(value),
			editable: !continued && !strings.Contains(value, "\\"),
		}
	}
	return p
}

func scanLinesKeepEnd(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// parseLockfile reads gradle.lockfile lines "group:artifact:version=configurations".
func parseLockfile(data []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "empty=") {
			continue
		}
		coord, _, _ := strings.Cut(line, "=")
		parts := strings.Split(coord, ":")
		if len(parts) < 3 {
			continue
		}
		name := parts[0] + ":" + parts[1]
		if _, ok := out[name]; !ok {
			out[name] = parts[2]
		}
	}
	return out
}
