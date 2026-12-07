package maven

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// The effective model of a POM, as maven-model-builder 3.9 builds it for
// dependency resolution (DefaultModelBuilder): each POM of the lineage with
// its active profiles injected, inheritance from the top ancestor down,
// interpolation, then dependencyManagement with its imported BOMs, then
// management injected into the dependencies. Only what resolution needs is
// kept: coordinates, properties, dependencies, managed dependencies,
// repositories, and relocation.

// modelDep is one <dependency> of a model.
type modelDep struct {
	group, artifact, version, typ, classifier, scope, optional, systemPath string
	exclusions                                                             []exclusion
}

// exclusion is one <exclusion>; either part may be "*".
type exclusion struct{ group, artifact string }

func (e exclusion) matches(group, artifact string) bool {
	return (e.group == "*" || e.group == group) && (e.artifact == "*" || e.artifact == artifact)
}

func (d modelDep) typeOrJar() string {
	if d.typ == "" {
		return "jar"
	}
	return d.typ
}

// mgmtKey is Dependency.getManagementKey: groupId:artifactId:type, then
// :classifier when there is one.
func (d modelDep) mgmtKey() string {
	k := d.group + ":" + d.artifact + ":" + d.typeOrJar()
	if d.classifier != "" {
		k += ":" + d.classifier
	}
	return k
}

// artifactKind is the extension and classifier of a dependency, from the
// artifact handlers Maven defines for its types
// (maven-resolver-provider's DefaultTypeProvider); another type is its own
// extension.
func (d modelDep) artifactKind() (ext, classifier string) {
	ext, classifier = d.typeOrJar(), d.classifier
	switch ext {
	case "maven-plugin", "ejb":
		ext = "jar"
	case "ejb-client", "test-jar", "javadoc", "java-source":
		if classifier == "" {
			classifier = map[string]string{"ejb-client": "client", "test-jar": "tests", "javadoc": "javadoc", "java-source": "sources"}[ext]
		}
		ext = "jar"
	}
	return ext, classifier
}

// conflictKey is maven-resolver's conflict id and dependency-management key:
// groupId:artifactId:extension:classifier.
func (d modelDep) conflictKey() string {
	ext, classifier := d.artifactKind()
	return d.group + ":" + d.artifact + ":" + ext + ":" + classifier
}

// model is a POM's model: raw as read, then effective once built.
type model struct {
	group, artifact, version, packaging string
	parent                              *pomParent
	props                               map[string]string
	deps, managed                       []modelDep
	repos                               []repoRef
	// relocation names the coordinates the artifact moved to; empty parts
	// keep the artifact's own.
	relocation *[3]string
	// dir is the folder of a POM on disk, "" for one from a repository.
	dir      string
	profiles []*xmlNode
}

func readDep(n *xmlNode) modelDep {
	d := modelDep{
		group: n.childText("groupId"), artifact: n.childText("artifactId"), version: n.childText("version"),
		typ: n.childText("type"), classifier: n.childText("classifier"), scope: n.childText("scope"),
		optional: n.childText("optional"), systemPath: n.childText("systemPath"),
	}
	for _, e := range n.path("exclusions").all("exclusion") {
		d.exclusions = append(d.exclusions, exclusion{e.childText("groupId"), e.childText("artifactId")})
	}
	return d
}

// readModelBase reads what a POM and a profile both hold: properties,
// dependencies, dependencyManagement, and repositories.
func (m *model) readModelBase(n *xmlNode) {
	if props := n.child("properties"); props != nil {
		for _, p := range props.children {
			m.props[p.name] = p.text
		}
	}
	for _, d := range n.path("dependencies").all("dependency") {
		m.deps = mergeDeps(m.deps, []modelDep{readDep(d)}, true)
	}
	for _, d := range n.path("dependencyManagement", "dependencies").all("dependency") {
		m.managed = mergeDeps(m.managed, []modelDep{readDep(d)}, true)
	}
	for _, r := range n.path("repositories").all("repository") {
		m.repos = appendRepo(m.repos, repoRef{id: strings.TrimSpace(r.childText("id")), url: strings.TrimSpace(r.childText("url"))})
	}
}

// readModel is p's raw model.
func readModel(p *pomFile, local bool) *model {
	root := p.root
	m := &model{group: p.groupID, artifact: p.artifactID, version: p.version, packaging: root.childText("packaging"),
		props: map[string]string{}, profiles: root.child("profiles").all("profile")}
	if p.parent != nil {
		parent := *p.parent
		m.parent = &parent
	}
	if local {
		m.dir = filepath.Dir(p.path)
	}
	m.readModelBase(root)
	if r := root.path("distributionManagement", "relocation"); r != nil {
		m.relocation = &[3]string{r.childText("groupId"), r.childText("artifactId"), r.childText("version")}
	}
	return m
}

// mergeDeps merges source into target as ModelMerger does: target's
// entries keep their places, an entry of source with the key of one in
// target replaces it there when sourceDominant, and the rest of source
// follows in order.
func mergeDeps(target, source []modelDep, sourceDominant bool) []modelDep {
	out := slices.Clone(target)
	at := map[string]int{}
	for i, d := range out {
		at[d.mgmtKey()] = i
	}
	for _, d := range source {
		k := d.mgmtKey()
		if i, ok := at[k]; ok {
			if sourceDominant {
				out[i] = d
			}
			continue
		}
		at[k] = len(out)
		out = append(out, d)
	}
	return out
}

// activationContext is what profile activation reads: Maven activates
// profiles by id (settings.xml <activeProfiles> and -P, for the project's
// own POMs only), by JDK, OS, system property, and file. Activation by a
// property reads Java system properties and environment variables only,
// never the model's properties.
type activationContext struct {
	ids, inactive []string
	javaVersion   string
	env           func(string) string
}

// systemProperty is the Java system property name as Maven would see it,
// for the few a POM tests: java.version, os.name, os.arch, os.version,
// user.home, file.separator, path.separator, line.separator; env.NAME reads
// the environment.
func (c *activationContext) systemProperty(name string) (string, bool) {
	if env, ok := strings.CutPrefix(name, "env."); ok && c.env != nil {
		v := c.env(env)
		return v, v != ""
	}
	switch name {
	case "java.version", "java.specification.version":
		if name == "java.specification.version" {
			v, _, _ := strings.Cut(c.javaVersion, ".")
			return v, c.javaVersion != ""
		}
		return c.javaVersion, c.javaVersion != ""
	case "os.name":
		return javaOSName(), true
	case "os.arch":
		return javaOSArch(), true
	case "file.separator":
		return string(filepath.Separator), true
	case "path.separator":
		return string(filepath.ListSeparator), true
	case "line.separator":
		if runtime.GOOS == "windows" {
			return "\r\n", true
		}
		return "\n", true
	case "user.home":
		if c.env != nil {
			if h := c.env("HOME"); h != "" && runtime.GOOS != "windows" {
				return h, true
			}
			if h := c.env("USERPROFILE"); h != "" {
				return h, true
			}
		}
	}
	return "", false
}

func javaOSName() string {
	switch runtime.GOOS {
	case "darwin":
		return "Mac OS X"
	case "windows":
		return "Windows 11"
	case "linux":
		return "Linux"
	}
	return runtime.GOOS
}

func javaOSArch() string {
	switch runtime.GOARCH {
	case "arm64":
		return "aarch64"
	case "386":
		return "x86"
	}
	return runtime.GOARCH // amd64, as Java names it on Linux and Windows
}

// negated splits a leading "!" off s.
func negated(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(s, "!"); ok {
		return strings.TrimSpace(rest), true
	}
	return s, false
}

// jdkMatches is JdkVersionProfileActivator: a version range, or a prefix of
// the running Java's version, either negated by "!".
func jdkMatches(spec, java string) bool {
	if java == "" {
		return false
	}
	spec, not := negated(spec)
	var ok bool
	if strings.ContainsAny(spec, "[(") {
		ranges, valid := parseVersionRanges(spec)
		if !valid {
			return false
		}
		for _, r := range ranges {
			ok = ok || r.contains(java)
		}
	} else {
		ok = strings.HasPrefix(java, spec)
	}
	return ok != not
}

// osMatches is OperatingSystemProfileActivator, each of name, family, arch,
// and version negated by "!" and compared without case.
func osMatches(n *xmlNode) bool {
	check := func(want, have string) bool {
		want, not := negated(want)
		return strings.EqualFold(want, have) != not
	}
	if name := n.childText("name"); name != "" && !check(name, javaOSName()) {
		return false
	}
	if arch := n.childText("arch"); arch != "" && !check(arch, javaOSArch()) {
		return false
	}
	if version := n.childText("version"); version != "" {
		return false // the OS version is not known without asking the OS
	}
	if family := n.childText("family"); family != "" {
		want, not := negated(family)
		var is bool
		switch strings.ToLower(want) {
		case "windows":
			is = runtime.GOOS == "windows"
		case "mac":
			is = runtime.GOOS == "darwin"
		case "unix":
			is = runtime.GOOS != "windows"
		case "dos", "win9x", "netware", "os/2", "tandem", "z/os", "os/400", "openvms":
			is = false
		}
		if is == not {
			return false
		}
	}
	return true
}

// activeProfiles are the profiles of m that Maven activates
// (DefaultProfileSelector): those named by id, and those whose activation
// conditions all hold; when none is, those active by default. A profile
// deactivated by id never is.
func (c *activationContext) activeProfiles(m *model, project bool) []*xmlNode {
	var active, byDefault []*xmlNode
	for _, prof := range m.profiles {
		id := strings.TrimSpace(prof.childText("id"))
		if project && slices.Contains(c.inactive, id) {
			continue
		}
		if project && slices.Contains(c.ids, id) {
			active = append(active, prof)
			continue
		}
		act := prof.child("activation")
		if act == nil {
			continue
		}
		conditions, holds := 0, true
		if jdk := act.child("jdk"); jdk != nil {
			conditions++
			holds = holds && jdkMatches(jdk.text, c.javaVersion)
		}
		if osNode := act.child("os"); osNode != nil {
			conditions++
			holds = holds && osMatches(osNode)
		}
		if prop := act.child("property"); prop != nil {
			conditions++
			name, notName := negated(prop.childText("name"))
			v, defined := c.systemProperty(name)
			switch value := prop.childText("value"); {
			case name == "":
				holds = false
			case notName:
				holds = holds && !defined
			case value == "":
				holds = holds && defined
			default:
				want, notValue := negated(value)
				holds = holds && defined && (v == want) != notValue
			}
		}
		if file := act.child("file"); file != nil {
			conditions++
			holds = holds && fileActivation(file, m.dir)
		}
		if conditions > 0 && holds {
			active = append(active, prof)
		} else if conditions == 0 && strings.EqualFold(strings.TrimSpace(act.childText("activeByDefault")), "true") {
			byDefault = append(byDefault, prof)
		}
	}
	if len(active) > 0 {
		return active
	}
	return byDefault
}

// fileActivation is FileProfileActivator for a POM on disk: ${basedir} and
// ${project.basedir} are its folder, and a relative path is under it. A
// POM from a repository has no folder, and the condition fails.
func fileActivation(n *xmlNode, dir string) bool {
	if dir == "" {
		return false
	}
	path, want := n.childText("exists"), true
	if path == "" {
		path, want = n.childText("missing"), false
	}
	if path == "" {
		return false
	}
	for _, name := range []string{"${basedir}", "${project.basedir}"} {
		path = strings.ReplaceAll(path, name, dir)
	}
	if strings.Contains(path, "${") {
		return false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	_, err := os.Stat(path)
	return (err == nil) == want
}

// injectProfiles merges m's active profiles into it, each profile
// dominant, as DefaultProfileInjector does.
func (c *activationContext) injectProfiles(m *model, project bool) {
	for _, prof := range c.activeProfiles(m, project) {
		p := &model{props: map[string]string{}}
		p.readModelBase(prof)
		for k, v := range p.props {
			m.props[k] = v
		}
		m.deps = mergeDeps(m.deps, p.deps, true)
		m.managed = mergeDeps(m.managed, p.managed, true)
		var refs []declaredRepoRef
		for _, r := range p.repos {
			refs = append(refs, declaredRepoRef{ref: r})
		}
		var own []declaredRepoRef
		for _, r := range m.repos {
			own = append(own, declaredRepoRef{ref: r})
		}
		m.repos = nil
		for _, r := range injectRepos(refs, own) {
			m.repos = append(m.repos, r.ref)
		}
	}
	m.profiles = nil
}

// inherit fills child from parent as InheritanceAssembler does: group and
// version when the child has none, properties it does not set,
// dependencies and managed dependencies after its own unless it has the
// same key, and repositories after its own.
func inherit(child, parent *model) {
	if child.group == "" {
		child.group = parent.group
	}
	if child.version == "" {
		child.version = parent.version
	}
	for k, v := range parent.props {
		if _, ok := child.props[k]; !ok {
			child.props[k] = v
		}
	}
	child.deps = mergeDeps(child.deps, parent.deps, false)
	child.managed = mergeDeps(child.managed, parent.managed, false)
	for _, r := range parent.repos {
		child.repos = appendRepo(child.repos, r)
	}
}

// interpolation resolves ${...} in a model's strings, as
// StringSearchModelInterpolator does: project.* (and the old pom.* and
// bare forms) from the model, then the model's properties, then system
// properties and env.*. What it cannot resolve stays as written.
type interpolation struct {
	m   *model
	ctx *activationContext
}

func (in interpolation) lookup(name string) (string, bool) {
	m := in.m
	field := name
	for _, prefix := range []string{"project.", "pom."} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			field = rest
			break
		}
	}
	switch field {
	case "groupId":
		return m.group, m.group != ""
	case "artifactId":
		return m.artifact, m.artifact != ""
	case "version":
		return m.version, m.version != ""
	case "packaging":
		if m.packaging == "" {
			return "jar", true
		}
		return m.packaging, true
	case "parent.groupId", "parent.artifactId", "parent.version":
		if m.parent == nil {
			return "", false
		}
		return map[string]string{"parent.groupId": m.parent.groupID, "parent.artifactId": m.parent.artifactID, "parent.version": m.parent.version}[field], true
	case "basedir":
		return m.dir, m.dir != ""
	}
	// A name that is no model field, such as project.build.sourceEncoding,
	// is a property.
	if v, ok := m.props[name]; ok {
		return v, true
	}
	return in.ctx.systemProperty(name)
}

func (in interpolation) expand(s string) string {
	for range 16 {
		if !strings.Contains(s, "${") {
			return s
		}
		changed := false
		s = anyProperty.ReplaceAllStringFunc(s, func(ref string) string {
			if v, ok := in.lookup(ref[2 : len(ref)-1]); ok && v != ref {
				changed = true
				return v
			}
			return ref
		})
		if !changed {
			break
		}
	}
	return s
}

func (in interpolation) dep(d modelDep) modelDep {
	d.group, d.artifact, d.version = in.expand(d.group), in.expand(d.artifact), in.expand(d.version)
	d.typ, d.classifier, d.scope = in.expand(d.typ), in.expand(d.classifier), in.expand(d.scope)
	d.optional, d.systemPath = in.expand(d.optional), in.expand(d.systemPath)
	ex := make([]exclusion, len(d.exclusions))
	for i, e := range d.exclusions {
		ex[i] = exclusion{in.expand(e.group), in.expand(e.artifact)}
	}
	d.exclusions = ex
	return d
}

// interpolate expands every string of m that resolution reads.
func (c *activationContext) interpolate(m *model) {
	in := interpolation{m: m, ctx: c}
	// The coordinates first, so that ${project.version} reads the final
	// value.
	m.group, m.artifact, m.version = in.expand(m.group), in.expand(m.artifact), in.expand(m.version)
	for k, v := range m.props {
		m.props[k] = in.expand(v)
	}
	for i := range m.deps {
		m.deps[i] = in.dep(m.deps[i])
	}
	for i := range m.managed {
		m.managed[i] = in.dep(m.managed[i])
	}
	for i := range m.repos {
		m.repos[i].url = cleanRepoURL(in.expand(m.repos[i].url))
	}
	if r := m.relocation; r != nil {
		for i := range r {
			r[i] = in.expand(r[i])
		}
	}
}

// injectManagement completes each dependency from the managed one with its
// key, as DefaultDependencyManagementInjector does: the version, scope,
// and system path it lacks, and the managed exclusions it does not have.
// Optional is not managed.
func injectManagement(m *model) {
	managed := map[string]modelDep{}
	for _, d := range m.managed {
		managed[d.mgmtKey()] = d
	}
	for i, d := range m.deps {
		md, ok := managed[d.mgmtKey()]
		if !ok {
			continue
		}
		if d.version == "" {
			d.version = md.version
		}
		if d.scope == "" {
			d.scope = md.scope
		}
		if d.systemPath == "" {
			d.systemPath = md.systemPath
		}
		for _, e := range md.exclusions {
			if !slices.Contains(d.exclusions, e) {
				d.exclusions = append(d.exclusions, e)
			}
		}
		m.deps[i] = d
	}
}

// javaVersion is the version of the JDK Maven would run on, from the
// release file of $JAVA_HOME, else of the JDK whose bin holds the java on
// PATH, without running it; "" when there is none.
func javaVersion(env func(string) string) string {
	var homes []string
	if h := env("JAVA_HOME"); h != "" {
		homes = append(homes, h)
	}
	name := "java"
	if runtime.GOOS == "windows" {
		name = "java.exe"
	}
	for _, dir := range filepath.SplitList(env("PATH")) {
		bin := filepath.Join(dir, name)
		if _, err := os.Stat(bin); err != nil {
			continue
		}
		if real, err := filepath.EvalSymlinks(bin); err == nil {
			bin = real
		}
		homes = append(homes, filepath.Dir(filepath.Dir(bin)))
		break
	}
	for _, home := range homes {
		data, err := os.ReadFile(filepath.Join(home, "release"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "JAVA_VERSION="); ok {
				return strings.Trim(v, `"`)
			}
		}
	}
	return ""
}
