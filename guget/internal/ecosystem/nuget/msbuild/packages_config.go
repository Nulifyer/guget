package msbuild

import (
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// PackagesConfig is the packages.config NuGet restores a project from. Its
// entries are kept apart from the project's PackageReference items: restore,
// the graph and the limits of those never read them.
type PackagesConfig struct {
	// Path is the file: packages.config, or packages.<ProjectName>.config
	// when there is no packages.config.
	Path     string
	Packages []ConfigPackage
	// Problem says what in the file could not be read, or is "". Packages
	// has the rest.
	Problem string
}

// ConfigPackage is one package element of a packages.config.
type ConfigPackage struct {
	ID              string
	Version         string
	AllowedVersions string // the range an update may choose from, or ""
	TargetFramework string // the project's framework when it was installed, or ""
	Development     bool
}

// UsesPackagesConfig reports whether NuGet restores the project from its
// packages.config.
func (pp *ParsedProject) UsesPackagesConfig() bool { return pp.PackagesConfig != nil }

// PackagesConfigPaths are the files NuGet looks for beside the project at
// path. It takes packages.config before packages.<ProjectName>.config
// (BuildTasksUtility.GetPackagesConfigFilePath).
func PackagesConfigPaths(path string) []string {
	dir, file := filepath.Split(path)
	name := strings.TrimSuffix(file, filepath.Ext(file))
	return []string{filepath.Join(dir, "packages.config"), filepath.Join(dir, "packages."+name+".config")}
}

// usesPackageReference reports whether NuGet restores the project from its
// PackageReference items and ignores a packages.config beside it: it says so
// with RestoreProjectStyle, is SDK-style, or has a PackageReference item
// (BuildTasksUtility.GetProjectRestoreStyle).
func usesPackageReference(project *ParsedProject, evaluation *Evaluation) bool {
	style, _, _ := evaluation.Property("RestoreProjectStyle")
	if style = strings.TrimSpace(style); style != "" {
		return !strings.EqualFold(style, "PackagesConfig")
	}
	return evaluation.UsesSDK || project.Packages.Len() > 0
}

// readPackagesConfig reads the packages.config beside project, if NuGet
// would, and records the names it looked for.
func readPackagesConfig(project *ParsedProject, evaluation *Evaluation, read func(string) ([]byte, error)) error {
	if project.UsesPackageReference = usesPackageReference(project, evaluation); project.UsesPackageReference {
		return nil
	}
	for _, path := range PackagesConfigPaths(evaluation.ProjectPath) {
		data, err := read(path)
		if errors.Is(err, fs.ErrNotExist) {
			if !slices.Contains(project.AbsentInputs, path) {
				project.AbsentInputs = append(project.AbsentInputs, path)
			}
			continue
		}
		if err != nil {
			return err
		}
		project.InputRevisions[path] = sha256.Sum256(data)
		config := ParsePackagesConfig(data)
		config.Path = path
		project.PackagesConfig = config
		break
	}
	slices.Sort(project.AbsentInputs)
	return nil
}

// ParsePackagesConfig reads the package elements NuGet does
// (PackagesConfigReader). NuGet refuses the whole file for what is a Problem
// here.
func ParsePackagesConfig(data []byte) *PackagesConfig {
	var file struct {
		XMLName  xml.Name
		Packages []struct {
			ID              string `xml:"id,attr"`
			Version         string `xml:"version,attr"`
			AllowedVersions string `xml:"allowedVersions,attr"`
			TargetFramework string `xml:"targetFramework,attr"`
			Development     string `xml:"developmentDependency,attr"`
		} `xml:"package"`
	}
	config := &PackagesConfig{}
	if err := xml.Unmarshal(data, &file); err != nil {
		config.Problem = "parse XML: " + err.Error()
		return config
	}
	if file.XMLName.Local != "packages" {
		config.Problem = "parse XML: expected a packages root element"
		return config
	}
	problem := func(format string, args ...any) {
		if config.Problem == "" {
			config.Problem = fmt.Sprintf(format, args...)
		}
	}
	seen := map[string]bool{}
	for _, p := range file.Packages {
		id, version := strings.TrimSpace(p.ID), strings.TrimSpace(p.Version)
		switch key := strings.ToLower(id); {
		case id == "":
			problem("a package has no id")
			continue
		case !nugetversion.ParseSemVer(version).IsValid():
			problem("%s has no valid version: %q", id, version)
			continue
		case seen[key]:
			problem("%s is listed twice", id)
			continue
		default:
			seen[key] = true
		}
		allowed := strings.TrimSpace(p.AllowedVersions)
		if _, ok := nugetversion.ParseVersionRange(allowed); allowed != "" && !ok {
			problem("%s has no valid allowedVersions: %q", id, allowed)
			allowed = ""
		}
		config.Packages = append(config.Packages, ConfigPackage{
			ID: id, Version: version, AllowedVersions: allowed,
			TargetFramework: strings.TrimSpace(p.TargetFramework),
			Development:     strings.EqualFold(strings.TrimSpace(p.Development), "true"),
		})
	}
	return config
}
