package nuget

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// PackageOwner is the key of the file that sets packageID's version for
// project. It reads only immutable discovery state. Filesystem identity
// resolution happens while parsing; row rendering must never resolve symlinks.
func PackageOwner(project *msbuild.ParsedProject, packageID string) string {
	source := project.SourceFileForPackage(packageID)
	if identity := project.PackageOwnerIdentities[source]; identity != "" {
		return OwnerKey(identity)
	}
	// Synthetic/read-only snapshots can lack a resolved identity. Keep their
	// lexical identity without probing paths that may now be missing or remote.
	return OwnerKey(filepath.Clean(source))
}

// OwnerKey is path compared the way the platform's usual file system
// compares names.
func OwnerKey(path string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(path)
	}
	return path
}

// AffectedProjects are the projects that take packageID's version from the
// same file as one of the selected projects.
func AffectedProjects(projects, selected []*msbuild.ParsedProject, packageID string) []*msbuild.ParsedProject {
	owners := make(map[string]struct{}, len(selected))
	for _, project := range selected {
		owners[PackageOwner(project, packageID)] = struct{}{}
	}
	consumers := make([]*msbuild.ParsedProject, 0, len(selected))
	for _, project := range projects {
		if _, ok := owners[PackageOwner(project, packageID)]; ok {
			consumers = append(consumers, project)
		}
	}
	return consumers
}

// ReferencesPackage reports whether the project declares packageID.
func ReferencesPackage(project *msbuild.ParsedProject, packageID string) bool {
	for ref := range project.Packages {
		if strings.EqualFold(ref.Name, packageID) {
			return true
		}
	}
	return false
}
