package msbuild

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// SDK is an MSBuild project SDK that comes as a NuGet package, such as
// MSTest.Sdk or Microsoft.Build.Traversal, read from the NuGet global
// packages folder where MSBuild's NuGet SDK resolver puts it. Its Sdk.props
// and Sdk.targets are imported around the project, as MSBuild imports them,
// and the packages they declare are the SDK's: guget lists them, but they
// are not the project's to edit.
type SDK struct {
	Name    string
	Version string
	// Dir is the package's folder in the global packages folder.
	Dir string
}

// Owns reports whether path is one of the SDK's own files.
func (s SDK) Owns(path string) bool {
	rel, err := filepath.Rel(s.Dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// SDKOf returns the SDK whose package holds path, if any.
func (e *Evaluation) SDKOf(path string) (SDK, bool) {
	for _, sdk := range e.SDKs {
		if sdk.Owns(path) {
			return sdk, true
		}
	}
	return SDK{}, false
}

// sdkReference is an SDK a project names: in its Sdk attribute ("Name" or
// "Name/Version"), an Sdk element, or an Import's Sdk attribute.
type sdkReference struct {
	name, version string
}

// projectSDKs lists the SDKs of the Project element's Sdk attribute, then
// those of its Sdk elements, in the order MSBuild imports them.
func projectSDKs(root *node) []sdkReference {
	var refs []sdkReference
	for _, part := range strings.Split(root.attrValue("Sdk"), ";") {
		name, version, _ := strings.Cut(strings.TrimSpace(part), "/")
		if name = strings.TrimSpace(name); name != "" {
			refs = append(refs, sdkReference{name: name, version: strings.TrimSpace(version)})
		}
	}
	for _, child := range root.children {
		if child.name == "Sdk" {
			if name := strings.TrimSpace(child.attrValue("Name")); name != "" {
				refs = append(refs, sdkReference{name: name, version: strings.TrimSpace(child.attrValue("Version"))})
			}
		}
	}
	return refs
}

// builtInSDK reports whether name is one of the SDKs the .NET SDK carries
// in its Sdks folder (Microsoft.NET.Sdk and its Web, Razor, Worker and
// other flavors). guget does not read those files; it models the parts
// that decide package declarations: the common props and targets, and a
// few properties (sdkProps).
func builtInSDK(name string) bool {
	lower := strings.ToLower(name)
	return lower == "microsoft.net.sdk" || strings.HasPrefix(lower, "microsoft.net.sdk.")
}

// sdkProps are properties the .NET SDK's own props set, which the packages
// of SDKs and Directory.Build.targets commonly depend on, by when they are
// set: before Directory.Build.props, and after it.
func sdkProps(name string) (before, after map[string]string) {
	before = map[string]string{"UsingMicrosoftNETSdk": "true"}
	after = map[string]string{}
	switch strings.ToLower(name) {
	case "microsoft.net.sdk.web":
		// Sdk.Server.props, then Microsoft.NET.Sdk.Web.ProjectSystem.props.
		before["UsingMicrosoftNETSdkWeb"] = "true"
		after["OutputType"] = "Exe"
	case "microsoft.net.sdk.worker":
		after["OutputType"] = "Exe"
	}
	return before, after
}

// builtInProps imports the props of a .NET SDK flavor: the properties it
// sets, then Directory.Build.props and Directory.Packages.props through
// the common props, then its defaults.
func (e *evaluator) builtInProps(name string) {
	e.dotnetSDK = true
	if !slices.ContainsFunc(e.result.BuiltInSDKs, func(s string) bool { return strings.EqualFold(s, name) }) {
		e.result.BuiltInSDKs = append(e.result.BuiltInSDKs, name)
	}
	before, after := sdkProps(name)
	for property, text := range before {
		e.setSDKProperty(property, text, true)
	}
	e.implicitProps()
	for property, text := range after {
		e.setSDKProperty(property, text, true)
	}
	if e.restore {
		// Microsoft.NET.Sdk.props, after Directory.Build.props: restore
		// with no arguments evaluates Debug|AnyCPU.
		for _, d := range [][2]string{{"Configuration", "Debug"}, {"Platform", "AnyCPU"}} {
			if _, env := e.lookupEnv(d[0]); !env {
				e.setSDKProperty(d[0], d[1], false)
			}
		}
	}
	// Microsoft.NET.Sdk.props: OutputType defaults to Library.
	e.setSDKProperty("OutputType", "Library", false)
}

// builtInTargets imports the targets of a .NET SDK flavor: the framework
// properties Microsoft.NET.TargetFrameworkInference.targets derives from
// TargetFramework, then the common targets with Directory.Build.targets.
func (e *evaluator) builtInTargets() {
	if framework := e.value("TargetFramework"); framework.Known && strings.TrimSpace(framework.Text) != "" {
		tf := strings.TrimSpace(framework.Text)
		for property, method := range map[string]string{
			"TargetFrameworkIdentifier": "gettargetframeworkidentifier",
			"TargetFrameworkVersion":    "gettargetframeworkversion",
			"TargetPlatformIdentifier":  "gettargetplatformidentifier",
		} {
			derived := frameworkFunction(method, []string{tf})
			if property == "TargetFrameworkVersion" {
				derived.Text = "v" + derived.Text
			}
			e.setSDKProperty(property, derived.Text, false)
		}
	}
	e.implicitTargets()
}

// setSDKProperty sets a property as an SDK file does: always, or only when
// no file set it before (a Condition of '$(Name)' == ”). A global
// property keeps its value.
func (e *evaluator) setSDKProperty(name, text string, always bool) {
	if _, global := e.global(name); global {
		return
	}
	key := strings.ToLower(name)
	if p, ok := e.props[key]; ok && !always {
		if p.assigned && (!p.Known || p.Text != "") {
			return
		}
	}
	e.props[key] = &property{value: value{Text: text, Known: true}, set: true, assigned: true, origin: origin{why: "$(" + name + ") is set by the .NET SDK"}}
}

// sdkImport imports file ("Sdk.props" or "Sdk.targets") of the SDK ref.
// A .NET SDK flavor brings in the common props or targets; an SDK from a
// NuGet package has its own file read from the global packages folder.
// An SDK that is not there yet, before the project's first restore, is a
// gap, and only the common imports are modeled for it.
func (e *evaluator) sdkImport(ref sdkReference, file string, condition truth) {
	if condition == isFalse {
		return
	}
	targets := strings.EqualFold(file, "Sdk.targets")
	if !targets && !strings.EqualFold(file, "Sdk.props") {
		e.gap("SDK import %q of %s is not read statically", file, ref.name)
		return
	}
	if builtInSDK(ref.name) {
		if targets {
			e.builtInTargets()
		} else {
			e.builtInProps(ref.name)
		}
		return
	}
	sdk, ok := e.resolveSDK(ref)
	if !ok {
		if targets {
			e.implicitTargets()
		} else {
			e.implicitProps()
		}
		return
	}
	e.importFile(filepath.Join(sdk.Dir, "Sdk", file), "", ImportSDK, condition)
}

// resolveSDK finds an SDK that comes as a NuGet package in the global
// packages folder, as MSBuild's NuGet SDK resolver does: its version from
// the reference, else from the msbuild-sdks of the nearest global.json.
func (e *evaluator) resolveSDK(ref sdkReference) (SDK, bool) {
	for _, known := range e.result.SDKs {
		if strings.EqualFold(known.Name, ref.name) {
			return known, true
		}
	}
	version := ref.version
	if version == "" {
		version = e.globalJSONSDKVersion(ref.name)
	}
	if version == "" {
		e.sdkGap("SDK %s has no version in the project or global.json; its packages are not read", ref.name)
		return SDK{}, false
	}
	folder := e.globalPackagesFolder()
	if folder == "" {
		e.sdkGap("the NuGet global packages folder is unknown; the packages of SDK %s are not read", ref.name)
		return SDK{}, false
	}
	dir := filepath.Join(folder, strings.ToLower(ref.name), strings.ToLower(version))
	props := filepath.Join(dir, "Sdk", "Sdk.props")
	if info, err := os.Stat(props); err != nil || info.IsDir() {
		e.absent(props)
		e.sdkGap("SDK %s %s is not in the NuGet global packages folder; restore the project to read the packages it adds", ref.name, version)
		return SDK{}, false
	}
	sdk := SDK{Name: ref.name, Version: version, Dir: dir}
	e.result.SDKs = append(e.result.SDKs, sdk)
	return sdk, true
}

// sdkGap is a gap that leaves out the packages an SDK adds. It is also
// kept in SDKGaps, which the user is told about: unlike other gaps, rows
// go missing with nothing else to show for it.
func (e *evaluator) sdkGap(format string, args ...any) {
	e.gap(format, args...)
	message := fmt.Sprintf(format, args...)
	if !slices.Contains(e.result.SDKGaps, message) {
		e.result.SDKGaps = append(e.result.SDKGaps, message)
	}
}

// globalJSONSDKVersion reads the version of an SDK from the msbuild-sdks
// of the global.json nearest the project.
func (e *evaluator) globalJSONSDKVersion(name string) string {
	_, path := e.fileAbove("global.json", filepath.Dir(e.projectPath))
	if path == "" {
		return ""
	}
	data, err := e.read(path)
	if err != nil {
		return ""
	}
	if e.result != nil {
		if _, seen := e.result.Inputs[path]; !seen {
			e.result.Inputs[path] = sha256.Sum256(data)
		}
	}
	var document struct {
		SDKs map[string]string `json:"msbuild-sdks"`
	}
	if json.Unmarshal(data, &document) != nil {
		return ""
	}
	for key, version := range document.SDKs {
		if strings.EqualFold(key, name) {
			return strings.TrimSpace(version)
		}
	}
	return ""
}

// globalPackagesFolder is where NuGet keeps packages: NUGET_PACKAGES, else
// the globalPackagesFolder of the NuGet.Config files that apply to the
// project, else .nuget/packages in the user's home directory.
func (e *evaluator) globalPackagesFolder() string {
	if folder, ok := e.lookupEnv("NUGET_PACKAGES"); ok && strings.TrimSpace(folder) != "" {
		return filepath.Clean(strings.TrimSpace(folder))
	}
	if settings, err := nugetconfig.Load(filepath.Dir(e.projectPath), nugetconfig.Environment{LookupEnv: e.lookupEnv}); err == nil && settings.GlobalPackagesFolder != "" {
		return settings.GlobalPackagesFolder
	}
	names := []string{"HOME", "USERPROFILE"}
	if runtime.GOOS == "windows" {
		names = []string{"USERPROFILE", "HOME"}
	}
	for _, name := range names {
		if home, ok := e.lookupEnv(name); ok && strings.TrimSpace(home) != "" {
			return filepath.Join(strings.TrimSpace(home), ".nuget", "packages")
		}
	}
	return ""
}

// inSDK reports whether file is one of a resolved SDK package's files.
func (e *evaluator) inSDK(file string) bool {
	if e.result == nil {
		return false
	}
	_, ok := e.result.SDKOf(file)
	return ok
}

// implicitReference is the NETStandard.Library reference the .NET SDK adds
// to a project targeting .NET Standard before 2.1
// (Microsoft.NET.Sdk.DefaultItems.props, with its version from
// Microsoft.NET.Sdk.DefaultItems.targets), or false when it adds none or
// static evaluation cannot tell.
func (e *evaluator) implicitReference() (Package, bool) {
	if !e.dotnetSDK {
		return Package{}, false
	}
	framework := e.value("TargetFramework")
	disabled, known := e.setValue("DisableImplicitFrameworkReferences")
	if !framework.Known || !known || strings.EqualFold(strings.TrimSpace(disabled), "true") {
		return Package{}, false
	}
	tf := strings.TrimSpace(framework.Text)
	if !strings.EqualFold(frameworkFunction("gettargetframeworkidentifier", []string{tf}).Text, ".NETStandard") {
		return Package{}, false
	}
	version := frameworkFunction("gettargetframeworkversion", []string{tf}).Text
	if compareVersionText(version, "2.1") >= 0 {
		return Package{}, false
	}
	implicit, known := e.setValue("NETStandardImplicitPackageVersion")
	if !known {
		return Package{}, false
	}
	text := strings.TrimSpace(implicit)
	if text == "" {
		text = "2.0.3"
		if compareVersionText(version, "2.0") < 0 {
			text = "1.6.1"
		}
	}
	// From .NET Standard 2.0 the SDK makes the reference private.
	private := ""
	if compareVersionText(version, "2.0") >= 0 {
		private = "All"
	}
	return Package{ID: "NETStandard.Library", Version: text, VersionKnown: true, PrivateAssets: private, PrivateAssetsKnown: true, Implicit: true, SDK: "Microsoft.NET.Sdk"}, true
}

// compareVersionText compares dotted version numbers.
func compareVersionText(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(as), len(bs)); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// setValue is a property's value where no file setting it means empty:
// for properties only the project's own files and the .NET SDK's targets
// that default them set. known is false when a file sets it to a value
// static evaluation cannot decide.
func (e *evaluator) setValue(name string) (string, bool) {
	if v, ok := e.global(name); ok {
		return v, true
	}
	p, ok := e.props[strings.ToLower(name)]
	if !ok || !p.assigned && !p.set {
		return "", true
	}
	return p.Text, p.Known
}
