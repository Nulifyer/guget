package nuget

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// SharedOwner is a file that holds one package's version for several
// projects, such as Directory.Packages.props or an imported props file, whose
// projects resolve packages from different NuGet source scopes. A version
// written there must be available from the sources of every one of them.
type SharedOwner struct {
	Path      string
	Consumers []*msbuild.ParsedProject
	Scopes    []int
}

func (o SharedOwner) ConsumerNames() string {
	names := make([]string, len(o.Consumers))
	for i, project := range o.Consumers {
		names[i] = project.FileName
	}
	return strings.Join(names, ", ")
}

func (o SharedOwner) ConsumerPaths() []string {
	paths := make([]string, len(o.Consumers))
	for i, project := range o.Consumers {
		paths[i] = project.FilePath
	}
	return paths
}

// SharedOwnersFor returns the version owners an update of packageID in the
// targets writes whose consumers, every project taking the package's version
// from that owner whether targeted or not, span more than one source scope.
// An owner all of whose consumers share one scope is not returned.
func SharedOwnersFor(mapping *nugetconfig.PackageSourceMapping, projects, targets []*msbuild.ParsedProject, packageID string) []SharedOwner {
	var owners []SharedOwner
	seen := make(map[string]bool)
	for _, target := range targets {
		if !ReferencesPackage(target, packageID) {
			continue
		}
		key := PackageOwner(target, packageID)
		if seen[key] {
			continue
		}
		seen[key] = true
		consumers := AffectedProjects(projects, []*msbuild.ParsedProject{target}, packageID)
		if !slices.Contains(consumers, target) {
			consumers = append(consumers, target)
		}
		owners = appendSharedOwner(owners, mapping, target.SourceFileForPackage(packageID), consumers)
	}
	return owners
}

// SharedAddOwners returns the central package files an add of packageID to
// the targets writes a new PackageVersion to, when the targets using that
// file span more than one source scope. A file that already has the version
// is not written, so it is not returned.
func SharedAddOwners(mapping *nugetconfig.PackageSourceMapping, targets []*msbuild.ParsedProject, packageID string) []SharedOwner {
	groups := make(map[string][]*msbuild.ParsedProject)
	var order []string
	for _, target := range targets {
		central := ProjectCPMTarget(target)
		if central == "" || ReferencesPackage(target, packageID) {
			continue
		}
		if _, defined := target.CentralVersions[strings.ToLower(packageID)]; defined {
			continue
		}
		key := OwnerKey(filepath.Clean(central))
		if groups[key] == nil {
			order = append(order, central)
		}
		groups[key] = append(groups[key], target)
	}
	var owners []SharedOwner
	for _, central := range order {
		owners = appendSharedOwner(owners, mapping, central, groups[OwnerKey(filepath.Clean(central))])
	}
	return owners
}

func appendSharedOwner(owners []SharedOwner, mapping *nugetconfig.PackageSourceMapping, path string, consumers []*msbuild.ParsedProject) []SharedOwner {
	owner := SharedOwner{Path: path, Consumers: consumers}
	owner.Scopes = mapping.ScopesForPaths(owner.ConsumerPaths()...)
	if len(owner.Scopes) < 2 {
		return owners
	}
	return append(owners, owner)
}

// VersionListed reports whether info lists a version the expression names:
// that version by NuGet version equality, or for a range or float, a version
// inside it.
func VersionListed(info *feed.PackageInfo, expression string) bool {
	if info == nil {
		return false
	}
	var versions []nugetversion.SemVer
	for _, v := range info.Versions {
		if !v.Unlisted {
			versions = append(versions, v.SemVer)
		}
	}
	return versionAmong(versions, expression)
}

func versionAmong(versions []nugetversion.SemVer, expression string) bool {
	exact := nugetversion.ParseSemVer(expression)
	requested, isRange := nugetversion.ParseVersionRange(expression)
	for _, v := range versions {
		if exact.IsValid() && !strings.ContainsAny(expression, "[]()*,") {
			if v.Equal(exact) {
				return true
			}
			continue
		}
		if isRange && requested.Satisfies(v) && (!requested.IsFloating() || requested.Float.Satisfies(v)) {
			return true
		}
	}
	return false
}

// MetadataAnswered reports whether the sources answered: they supplied the
// package, or every one said it does not have it. A failed source leaves
// the answer unknown.
func MetadataAnswered(metadata feed.PackageMetadata) bool {
	return metadata.Info != nil || len(metadata.Failures) == 0 && errors.Is(metadata.Err, feed.ErrPackageNotFound)
}

// SharedOwnerVersionProblem explains why version must not be written to a
// shared owner, given each consumer's metadata (metadataFor), or returns "".
// missing reports that a consumer had no metadata, so availability is unknown.
func SharedOwnerVersionProblem(owner SharedOwner, packageID, version string, metadataFor func(*msbuild.ParsedProject) feed.PackageMetadata) (problem string, missing bool) {
	var lacking, unknown []string
	for _, consumer := range owner.Consumers {
		metadata := metadataFor(consumer)
		switch {
		case !MetadataAnswered(metadata):
			unknown = append(unknown, consumer.FileName)
		case !VersionListed(metadata.Info, version):
			lacking = append(lacking, consumer.FileName)
		}
	}
	name := filepath.Base(owner.Path)
	switch {
	case len(lacking) > 0:
		return fmt.Sprintf("%s %s is not available from the NuGet sources of %s, which take its version from %s (shared by %s)", packageID, version, strings.Join(lacking, ", "), name, owner.ConsumerNames()), false
	case len(unknown) > 0:
		return fmt.Sprintf("cannot check that %s %s is available to every project sharing %s: no source supplied metadata for %s", packageID, version, name, strings.Join(unknown, ", ")), true
	}
	return "", false
}
