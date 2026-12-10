package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// assetsTarget is one framework of a fake project.assets.json: the
// project's references (name → requested version, as restore records
// them), and every library restore resolved ("Name/Version" → what it
// requires, name → range). A library whose ID starts with "project:" is a
// ProjectReference of the project.
type assetsTarget struct {
	framework string
	refs      map[string]string
	libraries map[string]map[string]string
}

// writeAssetsFile writes the obj/project.assets.json restore would write
// for project with these targets.
func writeAssetsFile(t *testing.T, project string, targets ...assetsTarget) {
	t.Helper()
	doc := map[string]any{"version": 3}
	allTargets := map[string]any{}
	groups := map[string][]string{}
	frameworks := map[string]any{}
	for _, target := range targets {
		libraries := map[string]any{}
		var group []string
		for id, deps := range target.libraries {
			kind := "package"
			if rest, ok := strings.CutPrefix(id, "project:"); ok {
				// The project references each project restore saw.
				kind, id = "project", rest
				name, version, _ := strings.Cut(id, "/")
				group = append(group, name+" >= "+version)
			}
			entry := map[string]any{"type": kind}
			if len(deps) > 0 {
				entry["dependencies"] = deps
			}
			libraries[id] = entry
		}
		allTargets[target.framework] = libraries
		dependencies := map[string]any{}
		for name, version := range target.refs {
			group = append(group, name+" >= "+strings.Trim(version, "[]"))
			dependencies[name] = map[string]any{"target": "Package", "version": restoreRange(version)}
		}
		sort.Strings(group)
		groups[target.framework] = group
		frameworks[target.framework] = map[string]any{"targetAlias": target.framework, "dependencies": dependencies}
	}
	doc["targets"] = allTargets
	doc["projectFileDependencyGroups"] = groups
	doc["project"] = map[string]any{"frameworks": frameworks}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(filepath.Dir(project), "obj", "project.assets.json"), string(data))
}

// restoreRange is a requested version as restore records it: a bare
// version as its minimum, a bracketed one as it is.
func restoreRange(version string) string {
	if strings.HasPrefix(version, "[") || strings.HasPrefix(version, "(") {
		return version
	}
	return "[" + version + ", )"
}

// noDotnet puts a dotnet first on PATH that fails every command, so a test
// that must not run the SDK cannot reach the real one. It returns the
// commands that dotnet was asked to run, one line of arguments each.
func noDotnet(t *testing.T) func() []string {
	t.Helper()
	dir := fakeDotnetOnPath(t, "", "dotnet is not available in this test")
	return func() []string {
		data, err := os.ReadFile(filepath.Join(dir, "calls.txt"))
		if err != nil {
			return nil
		}
		text := strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
		if text == "" {
			return nil
		}
		return strings.Split(text, "\n")
	}
}

// fakeDotnetMSBuild puts a dotnet first on PATH that answers every command
// with output, an MSBuild evaluation as dotnet msbuild -getProperty
// -getItem prints it.
func fakeDotnetMSBuild(t *testing.T, output string) {
	t.Helper()
	fakeDotnetOnPath(t, output, "")
}

// fakeDotnetOnPath puts a dotnet first on PATH that prints output, or
// fails saying problem when it is set. Every command it is given is
// appended to calls.txt in the returned directory.
func fakeDotnetOnPath(t *testing.T, output, problem string) string {
	t.Helper()
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "output.txt"), output)
	switch {
	case runtime.GOOS == "windows" && problem != "":
		mustWriteFile(t, filepath.Join(dir, "dotnet.cmd"), "@echo %*>>\"%~dp0calls.txt\"\r\n@echo "+problem+" 1>&2\r\n@exit /b 1\r\n")
	case runtime.GOOS == "windows":
		mustWriteFile(t, filepath.Join(dir, "dotnet.cmd"), "@echo %*>>\"%~dp0calls.txt\"\r\n@type \"%~dp0output.txt\"\r\n")
	default:
		script := "#!/bin/sh\necho \"$*\" >>\"$(dirname \"$0\")/calls.txt\"\ncat \"$(dirname \"$0\")/output.txt\"\n"
		if problem != "" {
			script = "#!/bin/sh\necho \"$*\" >>\"$(dirname \"$0\")/calls.txt\"\necho '" + problem + "' >&2\nexit 1\n"
		}
		mustWriteFile(t, filepath.Join(dir, "dotnet"), script)
		if err := os.Chmod(filepath.Join(dir, "dotnet"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}
