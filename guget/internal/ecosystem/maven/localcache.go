package maven

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A graph reads the metadata of every module in it. Gradle keeps what it
// downloads under caches/modules-2 of its user home, and Maven in its local
// repository, so for a project that was built here guget reads those files,
// which the tool itself would use, before it asks a repository.

type localFilesKey struct{}

// localFiles returns the content of a published file, such as
// "guava-33.0.0-jre.pom", or nil.
type localFiles func(group, artifact, version, file string) []byte

// withLocalFiles marks ctx with what project's tool has already downloaded.
func (a *Adapter) withLocalFiles(ctx context.Context, project ecosystem.Project) context.Context {
	files := a.mavenLocalFiles()
	if project.Tool == "gradle" {
		files = a.gradleCachedFiles()
	}
	return context.WithValue(ctx, localFilesKey{}, files)
}

// localFile is file of a module as the tool ctx is for has downloaded it,
// or nil. A SNAPSHOT changes, so it is always asked for.
func localFile(ctx context.Context, group, artifact, version, file string) []byte {
	files, _ := ctx.Value(localFilesKey{}).(localFiles)
	if files == nil || strings.HasSuffix(version, "-SNAPSHOT") || !validCoord(group) || !validCoord(artifact) || !validCoord(version) ||
		slices.Contains([]string{group, artifact, version}, "..") {
		return nil
	}
	return files(group, artifact, version, file)
}

func (a *Adapter) gradleCachedFiles() localFiles {
	home := a.gradleUserHomeDir()
	if home == "" {
		return nil
	}
	root := filepath.Join(home, "caches", "modules-2", "files-2.1")
	read := func(group, artifact, version, file string) []byte {
		// Each file is in a folder named after its SHA-1.
		dir := filepath.Join(root, group, artifact, version)
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if data, err := os.ReadFile(filepath.Join(dir, e.Name(), file)); err == nil {
				return data
			}
		}
		return nil
	}
	return func(group, artifact, version, file string) []byte {
		data := read(group, artifact, version, file)
		if strings.HasSuffix(file, ".pom") && bytes.Contains(data, []byte(gmmMarker)) &&
			read(group, artifact, version, strings.TrimSuffix(file, ".pom")+".module") == nil {
			return nil // its metadata has to come from the same repository
		}
		return data
	}
}

func (a *Adapter) mavenLocalFiles() localFiles {
	settings := a.mavenSettingsPath()
	if settings == "" {
		return nil
	}
	root := filepath.Join(filepath.Dir(settings), "repository")
	if data, err := os.ReadFile(settings); err == nil {
		if doc, err := parseXML(data); err == nil {
			if dir := strings.TrimSpace(doc.childText("localRepository")); dir != "" {
				home, _ := os.UserHomeDir()
				root = filepath.FromSlash(strings.ReplaceAll(dir, "${user.home}", home))
			}
		}
	}
	return func(group, artifact, version, file string) []byte {
		data, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(strings.ReplaceAll(group, ".", "/")), artifact, version, file))
		return data
	}
}
