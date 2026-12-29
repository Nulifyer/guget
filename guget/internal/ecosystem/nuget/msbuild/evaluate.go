// Package msbuild reads the package declarations of NuGet projects.
//
// Evaluate, the static evaluator, reads an MSBuild project without running
// MSBuild. It models the parts of evaluation that decide which PackageReference, PackageVersion, GlobalPackageReference and
// PackageDownload items a project has, and which file declares each value:
//
//   - the implicit imports of Directory.Build.props, Directory.Packages.props
//     and Directory.Build.targets, with their switches and path overrides
//     (msbuild Microsoft.Common.props:19-36, NuGet.props:21-39,
//     Microsoft.Common.targets:45-62);
//   - properties in evaluation order, including self-references, the
//     property functions used to find shared files, and conditions;
//   - items in a second pass that sees the final property values, with
//     Include, Update and Remove applied in order;
//   - NuGet's item rules: GlobalPackageReference expansion at NuGet.targets
//     (NuGet.targets:138-162) and first-wins duplicates (NU1504, NU1506).
//
// Anything it cannot determine is reported in Reasons and Gaps. It never
// starts a process or uses the network. ParseCsproj turns its result into a
// ParsedProject, and records where each package's version is written
// (Package.Sites), which an update edits.
package msbuild

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type Options struct {
	// LookupEnv reads environment variables, which MSBuild exposes as
	// properties. It defaults to os.LookupEnv.
	LookupEnv func(string) (string, bool)
	// Cache, when set, shares parsed files between evaluations, such as the
	// projects of one workspace scan that import the same props files.
	Cache *ParseCache
	// GlobalProperties are set for the whole evaluation, as dotnet's
	// -property does and as NuGet sets TargetFramework for each framework
	// of a multi-targeted project. Project files cannot change them.
	GlobalProperties map[string]string
	// ReadFile reads the files evaluation consumes. It defaults to
	// os.ReadFile. A workspace scan passes one that reads each file once
	// for all its projects; it must return what os.ReadFile would.
	ReadFile func(string) ([]byte, error)
	// Restore evaluates as dotnet restore does with no arguments:
	// Configuration and Platform take the SDK's defaults, and a property no
	// file, environment variable or global property sets is empty, where
	// otherwise it is unknown. Evaluation.Assumed lists those conditions
	// read.
	Restore bool
}

// ParseCache keeps parsed project files by path and content digest. Every
// evaluation still reads each file and records the bytes it consumed; the
// cache only skips parsing identical bytes again. It is safe for concurrent
// use, and may be kept between scans: it holds the latest tree of each
// path. Parsed trees are never modified after parsing.
type ParseCache struct {
	mu    sync.Mutex
	files map[string]cachedFile
}

type cachedFile struct {
	digest [sha256.Size]byte
	root   *node
}

// NewParseCache returns an empty cache.
func NewParseCache() *ParseCache {
	return &ParseCache{files: make(map[string]cachedFile)}
}

func (c *ParseCache) parse(path string, data []byte, digest [sha256.Size]byte) (*node, error) {
	if c == nil {
		return parseProjectXML(data)
	}
	c.mu.Lock()
	cached, ok := c.files[path]
	c.mu.Unlock()
	if ok && cached.digest == digest {
		return cached.root, nil
	}
	root, err := parseProjectXML(data)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.files[path] = cachedFile{digest: digest, root: root}
	c.mu.Unlock()
	return root, nil
}

type ImportKind int

const (
	ImportExplicit ImportKind = iota
	ImportDirectoryBuildProps
	ImportDirectoryPackagesProps
	ImportDirectoryBuildTargets
	ImportCustomBuildProps
	ImportCustomBuildTargets
	// ImportSDK is the Sdk.props or Sdk.targets of an SDK that comes as a
	// NuGet package (SDK).
	ImportSDK
)

// Import is one file imported during evaluation, in evaluation order.
type Import struct {
	Path     string
	Importer string     // file containing the Import element; "" for implicit imports
	Kind     ImportKind // how this file was imported
	// Root is the implicit import whose chain contains this file, or
	// ImportExplicit for files the project imports itself.
	Root ImportKind
	// Uncertain is set when the import condition could not be evaluated.
	Uncertain bool
}

type VersionSource int

const (
	VersionNone      VersionSource = iota
	VersionReference               // Version metadata of the PackageReference
	VersionOverride                // VersionOverride metadata of the PackageReference
	VersionCentral                 // a PackageVersion item
	VersionGlobal                  // the Version of a GlobalPackageReference
)

// Package is one effective PackageReference.
type Package struct {
	ID           string
	Version      string // requested version expression after property expansion
	VersionKnown bool   // false when Version still contains unresolved references
	// ReferenceOwner declares the reference (the GlobalPackageReference for
	// global packages). VersionOwner declares the effective version value; for
	// an item changed by Update it is the file of the last Update that set it.
	ReferenceOwner string
	VersionOwner   string
	VersionSource  VersionSource
	PrivateAssets  string
	// PrivateAssetsKnown is false when PrivateAssets depends on what
	// static evaluation could not decide.
	PrivateAssetsKnown bool
	NoWarn             string
	Global             bool // from a GlobalPackageReference
	Implicit           bool // IsImplicitlyDefined
	Conditional        bool // depends on a condition the evaluator could not decide
	Duplicate          bool // other PackageReference items share the ID (NU1504; first wins)
	// Problem describes a restore error for this reference, prefixed with its
	// NuGet code, such as NU1008 for a Version on a centrally managed reference.
	Problem string
	// Sites are where the version is written: the literal text of the
	// version, or of the property definitions it takes its value from. A
	// condition static evaluation cannot decide, or a package declared more
	// than once, gives several. Unwritten says why some possible version is
	// not written anywhere, such as one computed by a property function, or
	// a property no file defines; Sites then holds the rest.
	Sites     []Site
	Unwritten string
	// Undecided says why Version still names a property that Sites are
	// definitions of: static evaluation cannot tell which one applies.
	Undecided string
	// SDK names the SDK whose own files declare the reference, such as
	// MSTest.Sdk, or is empty for a reference the project's files declare.
	SDK string
}

// CentralVersion is the effective PackageVersion for an ID (first wins).
type CentralVersion struct {
	ID           string
	Version      string
	VersionKnown bool
	Owner        string // file that set the Version value
	Global       bool   // created from a GlobalPackageReference
	Conditional  bool
	Duplicate    bool // other PackageVersion items share the ID (NU1506)
}

// ProjectReference is one ProjectReference item.
type ProjectReference struct {
	Path               string // absolute
	PrivateAssets      string
	PrivateAssetsKnown bool
	// ReferenceOutputAssembly is the metadata as written: restore skips
	// a reference where it is set to anything but true.
	ReferenceOutputAssembly      string
	ReferenceOutputAssemblyKnown bool
	// Conditional is set when the item or its metadata depends on a
	// condition the evaluator could not decide.
	Conditional bool
}

// Download is a PackageDownload item. Downloads are not dependencies, are
// never centrally managed, and use exact [version] ranges.
type Download struct {
	ID          string
	Version     string
	Owner       string
	Conditional bool
}

// NamedItem is a FrameworkReference or PrunePackageReference item of the
// project's own files.
type NamedItem struct {
	ID           string
	Version      string
	VersionKnown bool
	Conditional  bool
}

// AbsentInput is the Inputs digest of a path evaluation checked and found
// missing, such as a Directory.Build.props candidate or an import skipped by
// its Exists() condition. Creating that file would change the result, so it
// is an input as much as a file that was read. No file has this digest.
var AbsentInput = [sha256.Size]byte{'a', 'b', 's', 'e', 'n', 't'}

// AuditSuppression is a NuGetAuditSuppress item: an advisory URL whose
// vulnerabilities NuGet audit does not report for the project.
type AuditSuppression struct {
	URL         string
	Owner       string // file with the Include
	Conditional bool   // a condition could not be decided statically
}

type Evaluation struct {
	ProjectPath string
	// Inputs holds the digest of the exact bytes of every file read, and
	// AbsentInput for every path checked and found missing. A path keeps the
	// first state evaluation saw, so a file that appears or disappears during
	// evaluation still differs from what is on disk afterwards.
	Inputs  map[string][sha256.Size]byte
	Imports []Import
	// The implicitly imported files, or "" when not imported.
	DirectoryBuildProps    string
	DirectoryPackagesProps string
	DirectoryBuildTargets  string
	// CentralPackageManagement is NuGet's _CentralPackageVersionsEnabled:
	// ManagePackageVersionsCentrally is true when NuGet.targets is evaluated
	// and the central file was imported (NuGet.targets:65).
	CentralPackageManagement      bool
	CentralPackageManagementKnown bool
	References                    []Package
	CentralVersions               []CentralVersion
	Downloads                     []Download
	ProjectReferences             []string // absolute paths
	// ProjectReferenceItems are the ProjectReference items, in order, with
	// the metadata restore reads.
	ProjectReferenceItems []ProjectReference
	// AuditSuppressions are the NuGetAuditSuppress items, in order.
	AuditSuppressions []AuditSuppression
	// FrameworkReferences and PrunePackageReferences are those items as
	// the project's files declare them, without the SDK's own.
	FrameworkReferences    []NamedItem
	PrunePackageReferences []NamedItem
	// ItemsUnknown names the item types of FrameworkReferences and
	// PrunePackageReferences that static evaluation could not decide, and
	// "ProjectReference" when a project reference could not be expanded.
	ItemsUnknown map[string]bool
	UsesSDK      bool
	// SDKs are the SDKs from NuGet packages whose files were read, in the
	// order they were first imported.
	SDKs []SDK
	// BuiltInSDKs are the .NET SDK flavors imported (Microsoft.NET.Sdk,
	// Microsoft.NET.Sdk.Web, ...), as the project names them.
	BuiltInSDKs []string
	// Assumed are the properties a condition read as empty because no
	// file set them, under Options.Restore: the SDK's targets or a
	// package's props may still set them for restore.
	Assumed []string
	// Reasons explains why MSBuild evaluation could differ from this result.
	// It is conservative: using an SDK, a condition, or an import is a reason.
	Reasons []string
	// Gaps is the subset of Reasons where the evaluator could not decide a
	// value: an unresolved import, an undecidable import condition or switch,
	// a property that decides ownership (OwnershipProperty) set under an
	// undecidable condition, an item identity it cannot expand, or an
	// unsupported construct. An evaluation without gaps read every declaration
	// MSBuild would read from these files. Other undecidable conditions are
	// not gaps: a property under one is unknown wherever it is used, and an
	// item under one, with each declaration it reaches, is Conditional.
	Gaps []string
	// SDKGaps are the gaps that leave out the packages an SDK adds: the SDK
	// is not in the NuGet global packages folder before the first restore,
	// or its version or the folder is unknown.
	SDKGaps []string
	// Errors are inputs that could not be read or parsed.
	Errors []error

	props      map[string]*property
	frameworks []string
	// frameworkTexts are the TargetFramework and TargetFrameworks values
	// as written, when they use a property: FrameworksUnknown names it.
	frameworkTexts []string
}

type property struct {
	value
	set bool
	// assigned is set once any property element may have assigned the
	// property, even under a condition static evaluation cannot decide.
	assigned bool
	// origin is where the value may be written.
	origin origin
}

// Property returns a property's final value. Known is false when the value
// could not be determined statically; set is false when nothing assigned it.
func (e *Evaluation) Property(name string) (text string, known bool, set bool) {
	if p, ok := e.props[strings.ToLower(name)]; ok {
		return p.Text, p.Known, p.set
	}
	return "", true, false
}

// TargetFrameworks returns the project's frameworks: the final
// TargetFrameworks or TargetFramework value, or every value assigned anywhere
// when neither is known. A project that sets neither, such as an old-style
// .NET Framework project, has the one its TargetFrameworkIdentifier and
// TargetFrameworkVersion name (legacyFramework).
func (e *Evaluation) TargetFrameworks() []string {
	for _, name := range []string{"TargetFrameworks", "TargetFramework"} {
		if text, known, set := e.Property(name); set && known && strings.TrimSpace(text) != "" {
			return splitList(text)
		}
	}
	if len(e.frameworks) > 0 {
		return append([]string(nil), e.frameworks...)
	}
	if framework := e.legacyFramework(); framework != "" {
		return []string{framework}
	}
	return nil
}

// legacyFramework is the framework of a project that names it by
// TargetFrameworkVersion (v4.6.1) and TargetFrameworkIdentifier, which
// Microsoft.Common.CurrentVersion.targets defaults to .NETFramework, with
// any TargetFrameworkProfile: its short name, such as net461, when it has
// one, else its full name. It is "" when the version is unknown.
func (e *Evaluation) legacyFramework() string {
	version, known, set := e.Property("TargetFrameworkVersion")
	version = strings.TrimSpace(version)
	if !set || !known || version == "" {
		return ""
	}
	identifier := ".NETFramework"
	if text, known, set := e.Property("TargetFrameworkIdentifier"); set {
		if !known {
			return ""
		}
		if text = strings.TrimSpace(text); text != "" {
			identifier = text
		}
	}
	profile := ""
	if text, known, set := e.Property("TargetFrameworkProfile"); set && known {
		profile = strings.TrimSpace(text)
	}
	return frameworkMoniker(identifier, version, profile)
}

// frameworkMoniker names a framework by identifier, version (v4.6.1 or
// 4.6.1) and profile: net461, netstandard2.0, netcoreapp3.1, net8.0, or
// the full name for any other identifier or a profile.
func frameworkMoniker(identifier, version, profile string) string {
	number := strings.TrimPrefix(strings.TrimPrefix(version, "v"), "V")
	if profile == "" || strings.EqualFold(identifier, ".NETFramework") && strings.EqualFold(profile, "Client") {
		switch strings.ToLower(identifier) {
		case ".netframework":
			return "net" + strings.ReplaceAll(number, ".", "")
		case ".netstandard":
			return "netstandard" + number
		case ".netcoreapp":
			if major, _, _ := strings.Cut(number, "."); len(major) == 1 && major < "5" {
				return "netcoreapp" + number
			}
			return "net" + number
		}
	}
	name := identifier + ",Version=v" + number
	if profile != "" {
		name += ",Profile=" + profile
	}
	return name
}

type itemElement struct {
	group     *node
	file      string
	uncertain bool
	marker    bool // the GlobalPackageReference expansion in NuGet.targets
}

type evaluator struct {
	projectPath string
	lookup      func(string) (string, bool)
	result      *Evaluation
	props       map[string]*property
	files       map[string]*node
	cache       *ParseCache
	readFile    func(string) ([]byte, error)
	imported    map[string]bool
	items       []itemElement
	uncertain   int
	root        ImportKind
	propsDone   bool
	targetsDone bool
	cpm         truth
	strict      bool // only reserved properties are known (ImportPath)
	globals     map[string]string
	restore     bool               // Options.Restore
	lists       map[string][]*item // the items after the item pass, by type
	// itemsIncomplete marks the item types the item pass may hold too few
	// or too many of: an Include, Exclude or Remove it could not expand.
	itemsIncomplete map[string]bool
	// dotnetSDK is set once a .NET SDK flavor's props are imported: its
	// implicit references apply (implicitReferences).
	dotnetSDK bool
}

// Evaluate statically evaluates the project at projectPath. It returns an
// error only when the project file itself cannot be read or parsed; problems
// with imported files are reported in Errors.
func Evaluate(projectPath string, options Options) (*Evaluation, error) {
	e, err := runEvaluation(projectPath, options)
	if err != nil {
		return nil, err
	}
	return e.result, nil
}

// runEvaluation is Evaluate, returning the evaluator with its final items.
func runEvaluation(projectPath string, options Options) (*evaluator, error) {
	abs, err := filepath.Abs(projectPath)
	if err != nil {
		return nil, err
	}
	abs = filepath.Clean(abs)
	e := &evaluator{
		projectPath: abs,
		lookup:      options.LookupEnv,
		result:      &Evaluation{ProjectPath: abs, Inputs: map[string][sha256.Size]byte{}},
		props:       map[string]*property{},
		files:       map[string]*node{},
		cache:       options.Cache,
		readFile:    options.ReadFile,
		imported:    map[string]bool{abs: true},
		globals:     map[string]string{},
		restore:     options.Restore,
	}
	for name, value := range options.GlobalProperties {
		e.globals[strings.ToLower(name)] = value
	}
	if e.lookup == nil {
		e.lookup = os.LookupEnv
	}
	root, err := e.load(abs)
	if err != nil {
		return nil, err
	}
	e.evaluateProject(root)
	e.evaluateItems()
	e.result.props = e.props
	return e, nil
}

// global returns a global property's value.
func (e *evaluator) global(name string) (string, bool) {
	value, ok := e.globals[strings.ToLower(name)]
	return value, ok
}

func (e *evaluator) lookupEnv(name string) (string, bool) {
	value, ok := e.lookup(name)
	return value, ok
}

func (e *evaluator) reason(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	for _, existing := range e.result.Reasons {
		if existing == message {
			return
		}
	}
	e.result.Reasons = append(e.result.Reasons, message)
}

func (e *evaluator) gap(format string, args ...any) {
	e.reason(format, args...)
	message := fmt.Sprintf(format, args...)
	for _, existing := range e.result.Gaps {
		if existing == message {
			return
		}
	}
	e.result.Gaps = append(e.result.Gaps, message)
}

func (e *evaluator) load(path string) (*node, error) {
	if root, ok := e.files[path]; ok {
		return root, nil
	}
	data, err := e.read(path)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	if _, seen := e.result.Inputs[path]; !seen {
		e.result.Inputs[path] = digest
	}
	root, err := e.cache.parse(path, data, digest)
	if err != nil {
		return nil, err
	}
	e.files[path] = root
	return root, nil
}

// read reads a file evaluation consumes, through Options.ReadFile when set.
func (e *evaluator) read(path string) ([]byte, error) {
	if e.readFile != nil {
		return e.readFile(path)
	}
	return os.ReadFile(path)
}

// absent records that path was checked and is not a file.
func (e *evaluator) absent(path string) {
	if e.result == nil {
		return // ImportPath expands a single value and records nothing
	}
	if _, seen := e.result.Inputs[path]; !seen {
		e.result.Inputs[path] = AbsentInput
	}
}

func (e *evaluator) scope(file string) scope { return scope{eval: e, thisFile: file} }

func (e *evaluator) pathOfFileAbove(file, start string) string {
	_, path := e.fileAbove(file, start)
	return path
}

// fileAbove finds file in start or the nearest directory above it, as
// MSBuild's GetPathOfFileAbove and GetDirectoryNameOfFileAbove do, and returns
// that directory and the file's path, or two empty strings.
func (e *evaluator) fileAbove(file, start string) (dir, path string) {
	file = nativePath(file)
	for dir := filepath.Clean(start); ; dir = filepath.Dir(dir) {
		candidate := filepath.Join(dir, file)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return dir, candidate
		}
		e.absent(candidate)
		if filepath.Dir(dir) == dir {
			return "", ""
		}
	}
}

func (e *evaluator) evaluateProject(root *node) {
	sdks := projectSDKs(root)
	sdk := len(sdks) > 0
	explicitProps, explicitTargets := false, false
	var visit func(*node)
	visit = func(parent *node) {
		for _, child := range parent.children {
			switch child.name {
			case "ImportGroup":
				visit(child)
			case "Import":
				switch implicitImportPoint(child) {
				case "props":
					explicitProps = true
				case "targets":
					explicitTargets = true
				}
			}
		}
	}
	visit(root)
	e.result.UsesSDK = sdk || explicitProps && hasSDKImport(root)
	if e.result.UsesSDK {
		e.reason("the .NET SDK's own imports are not read statically")
	}
	// MSBuild imports each SDK's Sdk.props before the project and its
	// Sdk.targets after it, in the order the project names them.
	for _, ref := range sdks {
		e.sdkImport(ref, "Sdk.props", isTrue)
	}
	// A project without an SDK or common imports never imports the Directory
	// files in MSBuild. Earlier guget versions treated such projects as if they
	// did; keep that so plain project files stay usable.
	if !sdk && !explicitProps {
		e.implicitProps()
	}
	e.walk(e.projectPath, root, isTrue)
	for _, ref := range sdks {
		e.sdkImport(ref, "Sdk.targets", isTrue)
	}
	if !sdk && !explicitTargets {
		e.implicitTargets()
	}
}

// hasSDKImport reports whether the project imports an SDK's files itself
// (<Import Project="Sdk.props" Sdk="..."/>).
func hasSDKImport(root *node) bool {
	for _, child := range root.children {
		switch child.name {
		case "Import":
			if strings.TrimSpace(child.attrValue("Sdk")) != "" {
				return true
			}
		case "ImportGroup":
			if hasSDKImport(child) {
				return true
			}
		}
	}
	return false
}

// implicitImportPoint recognizes the imports that bring in the common props
// and targets: SDK imports and the explicit imports of non-SDK projects.
func implicitImportPoint(element *node) string {
	project := strings.ToLower(strings.TrimSpace(element.attrValue("Project")))
	if strings.TrimSpace(element.attrValue("Sdk")) != "" {
		switch project {
		case "sdk.props":
			return "props"
		case "sdk.targets":
			return "targets"
		}
		return "sdk"
	}
	project = strings.ReplaceAll(project, `\`, "/")
	switch {
	case strings.HasSuffix(project, "/microsoft.common.props"):
		return "props"
	case strings.HasSuffix(project, "/microsoft.common.targets"), strings.HasSuffix(project, "/microsoft.csharp.targets"),
		strings.HasSuffix(project, "/microsoft.visualbasic.targets"), strings.HasSuffix(project, "/microsoft.fsharp.targets"):
		return "targets"
	}
	return ""
}

func (e *evaluator) walk(file string, root *node, context truth) {
	dir := filepath.Dir(file)
	s := e.scope(file)
	for _, child := range root.children {
		if strings.TrimSpace(child.attrValue("Condition")) != "" {
			e.reason("conditions in %s are evaluated statically", filepath.Base(file))
		}
		switch child.name {
		case "PropertyGroup":
			e.propertyGroup(file, child, context.and(s.evaluateCondition(child.attrValue("Condition"), dir)))
		case "ItemGroup":
			if context != isFalse {
				e.items = append(e.items, itemElement{group: child, file: file, uncertain: e.uncertain > 0 || context == unknown})
			}
		case "Import":
			e.importElement(file, child, context)
		case "ImportGroup":
			group := context.and(s.evaluateCondition(child.attrValue("Condition"), dir))
			for _, imported := range child.children {
				if imported.name == "Import" {
					e.importElement(file, imported, group)
				}
			}
		case "Choose":
			e.gap("Choose in %s needs MSBuild evaluation", filepath.Base(file))
			e.choose(file, child, context)
		case "ItemDefinitionGroup":
			for _, definition := range child.children {
				if kind := packageItemType(definition.name); kind != "" && kind != typeFramework && kind != typePrune {
					e.gap("ItemDefinitionGroup in %s defines package metadata", filepath.Base(file))
				}
			}
		}
	}
}

// choose takes the first When whose condition is true. Once a condition is
// unknown, the remaining branches are walked as uncertain.
func (e *evaluator) choose(file string, element *node, context truth) {
	s := e.scope(file)
	branch := context
	for _, child := range element.children {
		switch child.name {
		case "When":
			condition := s.evaluateCondition(child.attrValue("Condition"), filepath.Dir(file))
			if branch == isTrue && condition == isTrue {
				e.walk(file, child, isTrue)
				return
			}
			if condition != isFalse {
				branch = unknown
				e.walk(file, child, unknown)
			}
		case "Otherwise":
			e.walk(file, child, branch)
			return
		}
	}
}

func (e *evaluator) propertyGroup(file string, group *node, condition truth) {
	if condition == isFalse {
		return
	}
	s := e.scope(file)
	for _, element := range group.children {
		if element.name == "" {
			continue
		}
		own := condition.and(s.evaluateCondition(element.attrValue("Condition"), filepath.Dir(file)))
		if strings.TrimSpace(element.attrValue("Condition")) != "" {
			e.reason("conditions in %s are evaluated statically", filepath.Base(file))
		}
		e.setProperty(file, element, own)
	}
}

func (e *evaluator) setProperty(file string, element *node, condition truth) {
	name, raw := element.name, element.propertyText()
	if condition == isFalse {
		return
	}
	if _, reserved := e.scope(file).reserved(name); reserved {
		return
	}
	if _, global := e.global(name); global {
		return // MSBuild keeps a global property's value
	}
	written := e.propertyOrigin(file, element)
	expanded := e.scope(file).expand(raw)
	key := strings.ToLower(name)
	// A property that might not be assigned becomes unknown, and every use
	// of an unknown value is already a gap or a conditional declaration
	// where it matters: in an item's Include or condition, an import, or
	// a version. Only the properties read by name to find files and decide
	// version rules have no such use to catch them.
	note := e.reason
	if OwnershipProperty(name) {
		note = e.gap
	}
	if key == "targetframework" || key == "targetframeworks" {
		if strings.Contains(raw, "$(") {
			e.result.frameworkTexts = append(e.result.frameworkTexts, raw)
		}
		for _, framework := range splitList(expanded.Text) {
			if !strings.Contains(framework, "$(") {
				e.result.frameworks = appendUnique(e.result.frameworks, framework)
			}
		}
	}
	if condition == unknown {
		// The assignment may or may not happen: keep the previous text, as
		// earlier guget versions skipped conditional groups, but stop
		// treating the value as known.
		note("property %s depends on a condition", name)
		p := e.props[key]
		if p == nil {
			p = &property{value: value{Known: true}}
			e.props[key] = p
		}
		p.Known = false
		p.origin = e.eitherOrigin(p, written)
		p.assigned = true
		return
	}
	known := expanded.Known
	if e.uncertain > 0 {
		known = false
		note("property %s is set in a conditional import", name)
		written = e.eitherOrigin(e.props[key], written)
	}
	e.props[key] = &property{value: value{Text: expanded.Text, Known: known}, set: true, assigned: true, origin: written}
}

// eitherOrigin is the origin of a property that keeps p's value or takes
// written's. A property no file assigned before has only written's.
func (e *evaluator) eitherOrigin(p *property, written origin) origin {
	if p == nil || !p.assigned {
		return written
	}
	return p.origin.union(written)
}

// OwnershipProperty reports whether MSBuild, NuGet or this evaluator reads
// the property by name to decide which files are imported, whether central
// package management applies, or which version rules a package follows:
// the implicit import switches, paths and file names, the central package
// management switches, and MSBuild's own locations. A static guess at any of
// them can change which file owns a version without any declaration
// mentioning the property, so their values must be certain.
func OwnershipProperty(name string) bool {
	name = strings.TrimLeft(strings.ToLower(name), "_")
	for _, prefix := range ownershipPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

var ownershipPrefixes = []string{
	"managepackageversionscentrally", "centralpackage", "enablecentralpackageversions",
	"restoreenableglobalpackagereference",
	"importdirectory", "directorybuild", "directorypackages", "custombefore", "customafter",
	"importprojectextension", "msbuild", "baseintermediateoutputpath",
}

func (e *evaluator) importElement(file string, element *node, context truth) {
	dir := filepath.Dir(file)
	condition := context.and(e.scope(file).evaluateCondition(element.attrValue("Condition"), dir))
	if strings.TrimSpace(element.attrValue("Condition")) != "" {
		e.reason("conditions in %s are evaluated statically", filepath.Base(file))
	}
	if name := strings.TrimSpace(element.attrValue("Sdk")); name != "" {
		// An undecided condition imports the SDK's files, as before
		// SDKs were read: the common imports are what most projects
		// need from them.
		ref := sdkReference{name: name, version: strings.TrimSpace(element.attrValue("Version"))}
		if condition == unknown {
			condition = isTrue
		}
		e.sdkImport(ref, strings.TrimSpace(element.attrValue("Project")), condition)
		return
	}
	switch implicitImportPoint(element) {
	case "props":
		if condition != isFalse {
			e.implicitProps()
		}
		return
	case "targets":
		if condition != isFalse {
			e.implicitTargets()
		}
		return
	}
	e.reason("%s imports other files", filepath.Base(file))
	if condition == isFalse {
		return
	}
	expanded := e.scope(file).expand(element.attrValue("Project"))
	path := strings.TrimSpace(expanded.Text)
	if !expanded.Known {
		e.gap("import %q in %s needs MSBuild evaluation", element.attrValue("Project"), filepath.Base(file))
		return
	}
	if path == "" {
		return
	}
	if strings.ContainsAny(path, "*?") {
		e.gap("wildcard import %q in %s needs MSBuild evaluation", path, filepath.Base(file))
		return
	}
	e.importFile(absoluteFrom(dir, path), file, ImportExplicit, condition)
}

func (e *evaluator) importFile(path, importer string, kind ImportKind, condition truth) {
	if e.imported[path] {
		return // MSBuild skips files that are already imported (MSB4011, MSB4210)
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		e.absent(path)
		if condition == isTrue {
			e.result.Errors = append(e.result.Errors, fmt.Errorf("missing import %s", path))
		}
		return
	}
	root, err := e.load(path)
	if err != nil {
		e.result.Errors = append(e.result.Errors, fmt.Errorf("cannot read import %s: %w", path, err))
		return
	}
	e.imported[path] = true
	chain := e.root
	if kind != ImportExplicit {
		chain = kind
	}
	e.result.Imports = append(e.result.Imports, Import{Path: path, Importer: importer, Kind: kind, Root: chain, Uncertain: condition == unknown || e.uncertain > 0})
	if condition == unknown {
		e.gap("import of %s depends on a condition", filepath.Base(path))
		e.uncertain++
		defer func() { e.uncertain-- }()
	}
	previous := e.root
	e.root = chain
	e.walk(path, root, isTrue)
	e.root = previous
}

// value reads a property for the implicit imports, which only see global
// and environment properties and what earlier files set.
func (e *evaluator) value(name string) value {
	return e.scope(e.projectPath).property(name)
}

func (e *evaluator) setDefault(name, defaultValue string) {
	if current := e.value(name); current.Known && current.Text == "" {
		e.props[strings.ToLower(name)] = &property{value: value{Text: defaultValue, Known: true}, set: true}
	}
}

func (e *evaluator) setKnown(name, text string) {
	e.props[strings.ToLower(name)] = &property{value: value{Text: text, Known: true}, set: true}
}

// implicitImport imports the file named by a path property of the common
// props or targets. Relative paths resolve against the SDK's own directory,
// which the static evaluator does not know.
func (e *evaluator) implicitImport(name string, kind ImportKind, enabled truth) string {
	path := e.value(name)
	if !path.Known {
		e.gap("%s needs MSBuild evaluation", name)
		return ""
	}
	if enabled == unknown {
		e.gap("the import switch for %s needs MSBuild evaluation", name)
		return ""
	}
	location := nativePath(strings.TrimSpace(path.Text))
	if enabled == isFalse || location == "" {
		return ""
	}
	if !filepath.IsAbs(location) {
		e.gap("%s is relative to SDK files: %s", name, location)
		return ""
	}
	location = filepath.Clean(location)
	// These imports are conditioned on Exists(), so a missing file is skipped.
	if info, err := os.Stat(location); err != nil || info.IsDir() {
		e.absent(location)
		return ""
	}
	before := len(e.result.Imports)
	e.importFile(location, "", kind, isTrue)
	if len(e.result.Imports) > before {
		return location
	}
	return ""
}

func (e *evaluator) switchEnabled(name string) truth {
	switchValue := e.value(name)
	if !switchValue.Known {
		return unknown
	}
	return truthOf(strings.EqualFold(switchValue.Text, "true"))
}

// implicitProps follows msbuild Microsoft.Common.props:13-36 and
// NuGet.props:21-39: Directory.Build.props, then Directory.Packages.props.
func (e *evaluator) implicitProps() {
	if e.propsDone {
		return
	}
	e.propsDone = true

	e.setDefault("ImportDirectoryBuildProps", "true")
	importBuildProps := e.switchEnabled("ImportDirectoryBuildProps")
	if importBuildProps == isTrue {
		e.locateImplicit("DirectoryBuildPropsPath", "_DirectoryBuildPropsFile", "_DirectoryBuildPropsBasePath", "Directory.Build.props", false)
	}
	e.customImport("CustomBeforeDirectoryBuildProps", ImportCustomBuildProps)
	e.result.DirectoryBuildProps = e.implicitImport("DirectoryBuildPropsPath", ImportDirectoryBuildProps, importBuildProps)
	e.customImport("CustomAfterDirectoryBuildProps", ImportCustomBuildProps)

	e.setDefault("ImportDirectoryPackagesProps", "true")
	importPackagesProps := e.switchEnabled("ImportDirectoryPackagesProps")
	if importPackagesProps == isTrue {
		e.locateImplicit("DirectoryPackagesPropsPath", "_DirectoryPackagesPropsFile", "_DirectoryPackagesPropsBasePath", "Directory.Packages.props", true)
	}
	if central := e.implicitImport("DirectoryPackagesPropsPath", ImportDirectoryPackagesProps, importPackagesProps); central != "" {
		e.result.DirectoryPackagesProps = central
		e.setKnown("CentralPackageVersionsFileImported", "true")
	}
}

// locateImplicit sets the path property of an implicit import the way the
// common props and targets and NuGet.props do when it is empty: the file
// name and base directory properties keep any value already set, the base
// directory defaults to the nearest directory above the project holding the
// file, and the path combines the two (Microsoft.Common.props:21-26,
// Microsoft.Common.targets:49-54, NuGet.props:31-35). NuGet normalizes its
// path; the common files combine theirs as written. A name or base directory
// static evaluation cannot decide is a gap rather than the default.
func (e *evaluator) locateImplicit(pathName, fileName, baseName, defaultFile string, normalize bool) {
	if path := e.value(pathName); !path.Known || path.Text != "" {
		return // implicitImport reports an unknown path
	}
	file, base := e.value(fileName), e.value(baseName)
	if !file.Known || !base.Known {
		e.gap("%s location needs MSBuild evaluation", defaultFile)
		return
	}
	if file.Text == "" {
		file.Text = defaultFile
	}
	if base.Text == "" {
		base.Text, _ = e.fileAbove(file.Text, filepath.Dir(e.projectPath))
	}
	if base.Text == "" {
		return
	}
	location := combine(base.Text, file.Text)
	if normalize {
		location = absoluteFrom(filepath.Dir(e.projectPath), location)
	}
	e.setKnown(baseName, base.Text)
	e.setKnown(pathName, location)
}

func (e *evaluator) customImport(name string, kind ImportKind) {
	path := e.value(name)
	if !path.Known {
		e.gap("%s needs MSBuild evaluation", name)
		return
	}
	if strings.TrimSpace(path.Text) == "" {
		return
	}
	location := nativePath(strings.TrimSpace(path.Text))
	if !filepath.IsAbs(location) {
		e.gap("%s is relative to SDK files: %s", name, location)
		return
	}
	// The common props import these without an Exists condition.
	e.importFile(filepath.Clean(location), "", kind, isTrue)
}

// implicitTargets marks where NuGet.targets expands GlobalPackageReference
// items, then follows msbuild Microsoft.Common.targets:45-62 for
// Directory.Build.targets, which MSBuild imports after NuGet.targets.
func (e *evaluator) implicitTargets() {
	if e.targetsDone {
		return
	}
	e.targetsDone = true
	e.propsDone = true

	// NuGet.targets:65 computes _CentralPackageVersionsEnabled here, before
	// Directory.Build.targets can change ManagePackageVersionsCentrally.
	e.cpm = e.switchEnabled("ManagePackageVersionsCentrally").and(e.switchEnabled("CentralPackageVersionsFileImported"))
	if e.cpm == isTrue {
		e.setKnown("_CentralPackageVersionsEnabled", "true")
	}
	e.items = append(e.items, itemElement{marker: true})

	e.setDefault("ImportDirectoryBuildTargets", "true")
	importTargets := e.switchEnabled("ImportDirectoryBuildTargets")
	if importTargets == isTrue {
		e.locateImplicit("DirectoryBuildTargetsPath", "_DirectoryBuildTargetsFile", "_DirectoryBuildTargetsBasePath", "Directory.Build.targets", false)
	}
	e.customImport("CustomBeforeDirectoryBuildTargets", ImportCustomBuildTargets)
	e.result.DirectoryBuildTargets = e.implicitImport("DirectoryBuildTargetsPath", ImportDirectoryBuildTargets, importTargets)
	e.customImport("CustomAfterDirectoryBuildTargets", ImportCustomBuildTargets)
}

func splitList(text string) []string {
	var values []string
	for _, part := range strings.Split(text, ";") {
		if part = strings.TrimSpace(part); part != "" {
			values = append(values, part)
		}
	}
	return values
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if strings.EqualFold(existing, value) {
			return values
		}
	}
	return append(values, value)
}
