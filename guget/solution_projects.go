package main

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/gitignore"
	"github.com/nulifyer/guget/internal/logging"
)

// solutionProjectLine is a project's line in a .sln file:
// Project("{type}") = "Name", "dir\Name.csproj", "{id}".
var solutionProjectLine = regexp.MustCompile(`(?m)^\s*Project\("[^"]*"\)\s*=\s*"[^"]*"\s*,\s*"([^"]*)"`)

// solutionProjects returns the project files a .sln or .slnx file lists. A
// .slnf only filters a solution, so it adds none.
func solutionProjects(path string) []string {
	var listed []string
	switch strings.ToLower(filepath.Ext(path)) {
	case ".sln":
		data, err := os.ReadFile(path)
		if err != nil {
			logging.Debug("Couldn't read %s; the projects it lists are not searched for: %v", path, err)
			return nil
		}
		for _, match := range solutionProjectLine.FindAllSubmatch(data, -1) {
			listed = append(listed, string(match[1]))
		}
	case ".slnx":
		data, err := os.ReadFile(path)
		if err != nil {
			logging.Debug("Couldn't read %s; the projects it lists are not searched for: %v", path, err)
			return nil
		}
		decoder := xml.NewDecoder(bytes.NewReader(data))
		for {
			token, err := decoder.Token()
			if err != nil {
				break
			}
			element, ok := token.(xml.StartElement)
			if !ok || element.Name.Local != "Project" {
				continue
			}
			for _, attr := range element.Attr {
				if attr.Name.Local == "Path" {
					listed = append(listed, attr.Value)
				}
			}
		}
	}
	var projects []string
	for _, project := range listed {
		project = strings.ReplaceAll(strings.TrimSpace(project), `\`, "/")
		if isProjectFile(project) {
			projects = append(projects, resolveRelative(filepath.Dir(path), project))
		}
	}
	return projects
}

// addSolutionProjects adds the projects the solutions found under root list
// in directories the walk does not enter, such as build/_build.csproj: a
// solution names a project on purpose, while those directories are skipped
// because they usually hold output. A project git ignores stays out.
func (w *workspaceWalker) addSolutionProjects(root string, repo *gitRepo, rules []gitignore.Rule) {
	ignored := map[string]bool{}
	for _, solution := range w.tree.SolutionFiles {
		for _, project := range solutionProjects(solution) {
			rel, err := filepath.Rel(root, project)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if !slices.ContainsFunc(parts[:len(parts)-1], shouldSkipProjectDir) {
				continue
			}
			if path := w.addSkippedProject(root, parts, repo, rules); path != "" && !ignored[path] {
				ignored[path] = true
				w.tree.GitIgnored++
			}
		}
	}
}

// addSkippedProject adds the project at parts below root, with the watched
// files beside and above it up to the directory the walk skipped. It returns
// the path git ignores when that keeps the project out.
func (w *workspaceWalker) addSkippedProject(root string, parts []string, repo *gitRepo, rules []gitignore.Rule) (gitIgnored string) {
	var watched []string
	dir, insideIgnored, skipped := root, false, false
	for i, part := range parts {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return ""
		}
		if !w.opts.IncludeIgnored {
			repo, rules = enterGitDir(dir, entries, repo, rules)
		}
		if skipped {
			for _, entry := range entries {
				path := filepath.Join(dir, entry.Name())
				if entry.IsDir() || !isWatchedWorkspaceFile(path) || isProjectFile(entry.Name()) {
					continue
				}
				if ignored, tracked := repo.ignores(rules, path, false, insideIgnored); !ignored || tracked {
					watched = append(watched, path)
				}
			}
		}
		last := i == len(parts)-1
		name := entryName(dir, entries, part, !last)
		if name == "" {
			return ""
		}
		path := filepath.Join(dir, name)
		ignored, tracked := repo.ignores(rules, path, !last, insideIgnored)
		if ignored && !tracked {
			return path
		}
		insideIgnored = ignored
		skipped = skipped || !last && shouldSkipProjectDir(part)
		dir = path
	}
	if slices.Contains(w.tree.ProjectFiles, dir) {
		return ""
	}
	w.tree.ProjectFiles = append(w.tree.ProjectFiles, dir)
	for _, path := range append(watched, dir) {
		if !slices.Contains(w.tree.WatchedFiles, path) {
			w.tree.WatchedFiles = append(w.tree.WatchedFiles, path)
		}
	}
	return ""
}

// entryName is name as dir's listing spells it, so a solution that spells a
// path in another case still finds the project on a file system that ignores
// case. It is empty when dir has no such file, or directory when isDir is
// set.
func entryName(dir string, entries []os.DirEntry, name string, isDir bool) string {
	for _, entry := range entries {
		if entry.Name() == name && entry.IsDir() == isDir {
			return name
		}
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		return ""
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), name) && entry.IsDir() == isDir {
			return entry.Name()
		}
	}
	return ""
}
