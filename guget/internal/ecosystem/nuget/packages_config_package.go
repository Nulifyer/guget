package nuget

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// configAssets are what a package brings to a packages.config project of one
// target framework.
type configAssets struct {
	// id and version are as the .nuspec writes them. nuget.exe records them so
	// and unpacks the package to the folder id.version.
	id, version string
	development bool
	// kind is what the package has that guget does not write, "" for a package
	// of assemblies only.
	kind string
	// references are its assemblies under lib/ that a project references.
	references []projectedit.AssemblyReference
}

// The kinds of configAssets. Each says what guget would have to write.
const (
	kindContent   = "content files"
	kindBuild     = "build imports"
	kindScript    = "an install script"
	kindAnalyzers = "analyzers"
)

type configNuspec struct {
	Metadata struct {
		ID          string `xml:"id"`
		Version     string `xml:"version"`
		Development string `xml:"developmentDependency"`
		References  *struct {
			Plain  []configNuspecReference `xml:"reference"`
			Groups []struct {
				TargetFramework string                  `xml:"targetFramework,attr"`
				Files           []configNuspecReference `xml:"reference"`
			} `xml:"group"`
		} `xml:"references"`
	} `xml:"metadata"`
}

type configNuspecReference struct {
	File string `xml:"file,attr"`
}

// maxNuspecSize bounds a .nuspec, and maxAssemblySize an assembly, read from
// a .nupkg.
const (
	maxNuspecSize   = 16 << 20
	maxAssemblySize = 512 << 20
)

// folderName is what an ID, version or file name may be to go in a path.
var folderName = regexp.MustCompile(`^[\pL\pN_][\pL\pN_.+-]*$`)

// readConfigAssets reads the .nupkg in data as nuget.exe does for a
// packages.config project of target (PackageReaderBase, MSBuildNuGetProject).
func readConfigAssets(data []byte, target framework.TargetFramework) (configAssets, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return configAssets{}, errors.New("the package is not a zip archive")
	}
	files := map[string]*zip.File{}
	var names []string
	var spec *zip.File
	for _, f := range archive.File {
		name := strings.TrimPrefix(strings.ReplaceAll(f.Name, `\`, "/"), "/")
		if unescaped, err := url.PathUnescape(name); err == nil {
			name = unescaped
		}
		if name == "" || strings.HasSuffix(name, "/") {
			continue
		}
		if files[name] != nil {
			return configAssets{}, fmt.Errorf("the package has %s twice", name)
		}
		files[name], names = f, append(names, name)
		if !strings.Contains(name, "/") && strings.EqualFold(path.Ext(name), ".nuspec") {
			if spec != nil {
				return configAssets{}, errors.New("the package has more than one .nuspec")
			}
			spec = f
		}
	}
	if spec == nil {
		return configAssets{}, errors.New("the package has no .nuspec")
	}
	body, err := readEntry(spec, maxNuspecSize)
	if err != nil {
		return configAssets{}, err
	}
	var nuspec configNuspec
	if err := xml.Unmarshal(body, &nuspec); err != nil {
		return configAssets{}, fmt.Errorf("read its .nuspec: %w", err)
	}
	out := configAssets{
		id:          strings.TrimSpace(nuspec.Metadata.ID),
		version:     folderVersion(strings.TrimSpace(nuspec.Metadata.Version)),
		development: strings.EqualFold(strings.TrimSpace(nuspec.Metadata.Development), "true"),
	}
	if !folderName.MatchString(out.id) || !folderName.MatchString(out.version) {
		return configAssets{}, fmt.Errorf("its .nuspec has the id %q and the version %q", out.id, out.version)
	}
	if out.kind, err = kindOf(names, out.id, target); err != nil || out.kind != "" {
		return out, err
	}
	assemblies, err := libAssemblies(names, &nuspec, target)
	if err != nil {
		return configAssets{}, err
	}
	for _, name := range assemblies {
		data, err := readEntry(files[name], maxAssemblySize)
		if err != nil {
			return configAssets{}, err
		}
		reference, err := assemblyReference(name, data)
		if err != nil {
			return configAssets{}, err
		}
		if slices.ContainsFunc(out.references, func(r projectedit.AssemblyReference) bool {
			return strings.EqualFold(r.Assembly, reference.Assembly)
		}) {
			return configAssets{}, fmt.Errorf("the package has two files of %s", reference.Assembly)
		}
		reference.Path = out.id + "." + out.version + "/" + name
		out.references = append(out.references, reference)
	}
	return out, nil
}

// folderVersion is the text of version in the name of a package's folder: as
// written, or normalized for SemVer 2 (NuGetVersion.ToString).
func folderVersion(version string) string {
	if v := nugetversion.ParseSemVer(version); v.IsValid() && (v.Build != "" || strings.Contains(v.PreRelease, ".")) {
		return v.Normalized()
	}
	return version
}

func readEntry(f *zip.File, limit int64) ([]byte, error) {
	r, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Name, err)
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Name, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", f.Name, limit)
	}
	return data, nil
}

// assemblyReference is the Reference nuget.exe writes for the file name of a
// package: the assembly's full name, or the file's for one that is none.
func assemblyReference(name string, data []byte) (projectedit.AssemblyReference, error) {
	file := path.Base(name)
	out := projectedit.AssemblyReference{Assembly: strings.TrimSuffix(file, path.Ext(file))}
	if strings.EqualFold(path.Ext(file), ".winmd") {
		return out, fmt.Errorf("the package has %s, a Windows Runtime component", file)
	}
	if !folderName.MatchString(out.Assembly) {
		return out, fmt.Errorf("the package has an assembly named %q", file)
	}
	identity, err := clrname.Read(data)
	switch {
	case errors.Is(err, clrname.ErrNotAssembly):
		out.Include = out.Assembly
	case err != nil:
		return out, fmt.Errorf("read %s: %w", file, err)
	case !strings.EqualFold(identity.Name, out.Assembly):
		return out, fmt.Errorf("%s has the assembly %s", file, identity.Name)
	default:
		out.Include, out.AnyCPU = identity.String(), identity.AnyCPU
	}
	return out, nil
}

// fileGroup is the files of a package's folder for one target framework.
type fileGroup struct {
	framework framework.TargetFramework
	any       bool
	files     []string
}

// fileGroups are the files under folder by framework (GetFileGroups): a file
// right in folder/<framework>/ has that framework, any other file has any.
func fileGroups(names []string, folder string) []fileGroup {
	var out []fileGroup
	for _, name := range names {
		parts := strings.Split(name, "/")
		if len(parts) < 2 || !strings.EqualFold(parts[0], folder) {
			continue
		}
		group := fileGroup{framework: framework.ParsePackageFramework(""), any: true}
		if len(parts) == 3 {
			if f := framework.ParseTargetFramework(parts[1]); !f.IsUnsupported() && !framework.SameFramework(f, group.framework) {
				group = fileGroup{framework: f}
			}
		}
		at := slices.IndexFunc(out, func(g fileGroup) bool { return framework.SameFramework(g.framework, group.framework) })
		if at < 0 {
			at = len(out)
			out = append(out, group)
		}
		out[at].files = append(out[at].files, name)
	}
	return out
}

// nearestGroup is the group of groups NuGet uses for target, nil for none.
func nearestGroup(groups []fileGroup, target framework.TargetFramework) (*fileGroup, error) {
	candidates := make([]framework.TargetFramework, len(groups))
	for i, group := range groups {
		candidates[i] = group.framework
	}
	at, err := framework.Nearest(target, candidates)
	if err != nil {
		return nil, fmt.Errorf("guget cannot tell which of its folders NuGet uses for %s", target)
	}
	if at < 0 {
		return nil, nil
	}
	return &groups[at], nil
}

// kindOf is what the package id has that guget does not write.
func kindOf(names []string, id string, target framework.TargetFramework) (string, error) {
	var imports []string
	kind := ""
	for _, name := range names {
		lower := strings.ToLower(name)
		top, _, _ := strings.Cut(lower, "/")
		switch {
		case top == "content" && path.Base(lower) != "_._":
			return kindContent, nil
		case top == "tools" && slices.Contains([]string{"init.ps1", "install.ps1", "uninstall.ps1"}, path.Base(lower)):
			kind = kindScript
		case top == "analyzers" && kind == "" && path.Base(lower) != "_._":
			kind = kindAnalyzers
		case top == "build" && (path.Base(lower) == strings.ToLower(id)+".props" || path.Base(lower) == strings.ToLower(id)+".targets"):
			imports = append(imports, name)
		}
	}
	if len(imports) > 0 {
		group, err := nearestGroup(fileGroups(imports, "build"), target)
		if err != nil {
			return "", err
		}
		if group != nil {
			return kindBuild, nil
		}
	}
	return kind, nil
}

// libAssemblies are the files under lib/ a project of target references
// (GetReferenceItems), in the archive's order.
func libAssemblies(names []string, nuspec *configNuspec, target framework.TargetFramework) ([]string, error) {
	groups := fileGroups(names, "lib")
	if len(groups) == 0 {
		return nil, nil
	}
	nearest, err := nearestGroup(groups, target)
	if err != nil {
		return nil, err
	}
	if nearest == nil {
		return nil, fmt.Errorf("the package has no assemblies for %s", target)
	}
	if nearest.any && slices.ContainsFunc(nearest.files, func(name string) bool { return strings.Count(name, "/") > 1 }) {
		return nil, fmt.Errorf("the package has no assemblies for %s that guget can tell", target)
	}
	named, filtered := referencedFiles(nuspec, nearest.framework)
	var out []string
	for _, name := range nearest.files {
		file := strings.ToLower(path.Base(name))
		if ext := path.Ext(file); ext != ".dll" && ext != ".exe" && ext != ".winmd" || strings.HasSuffix(file, ".resources.dll") {
			continue
		}
		if !filtered || slices.Contains(named, file) {
			out = append(out, name)
		}
	}
	return out, nil
}

// referencedFiles are the lower-cased files nuspec's <references> names for
// the lib folder of f: its own group's, else those of the group without a
// framework. filtered is false when neither is there.
func referencedFiles(nuspec *configNuspec, f framework.TargetFramework) (files []string, filtered bool) {
	if nuspec.Metadata.References == nil {
		return nil, false
	}
	lower := func(refs []configNuspecReference) []string {
		out := []string{}
		for _, r := range refs {
			out = append(out, strings.ToLower(strings.TrimSpace(r.File)))
		}
		return out
	}
	var fallback []string
	if plain := nuspec.Metadata.References.Plain; len(plain) > 0 {
		fallback = lower(plain)
	}
	for _, group := range nuspec.Metadata.References.Groups {
		if strings.TrimSpace(group.TargetFramework) == "" {
			fallback = lower(group.Files)
		} else if framework.SameFramework(framework.ParseTargetFramework(group.TargetFramework), f) {
			return lower(group.Files), true
		}
	}
	return fallback, fallback != nil
}
