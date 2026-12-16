package main

import (
	"path/filepath"
	"slices"
	"testing"
)

const solutionText = "\xef\xbb\xbf\r\nMicrosoft Visual Studio Solution File, Format Version 12.00\r\n" +
	"Project(\"{2150E333-8FDC-42A3-9474-1A3956D46DE8}\") = \"Solution Items\", \"Solution Items\", \"{A}\"\r\nEndProject\r\n" +
	"Project(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"App\", \"src\\App\\App.csproj\", \"{B}\"\r\nEndProject\r\n" +
	"Project(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"_build\", \"build\\_build.csproj\", \"{C}\"\r\nEndProject\r\n" +
	"Project(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Gone\", \"build\\Gone.csproj\", \"{D}\"\r\nEndProject\r\n" +
	"Project(\"{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}\") = \"Outside\", \"..\\build\\Outside.csproj\", \"{E}\"\r\nEndProject\r\n"

// A project a solution lists is found in a directory the search skips, and
// nothing else there is.
func TestWalkFindsSolutionProjectsInSkippedDirectories(t *testing.T) {
	isolateGitExcludes(t, "")
	for _, test := range []struct{ name, file, text string }{
		{"sln", "All.sln", solutionText},
		{"slnx", "All.slnx", `<Solution><Folder Name="/eng/"><Project Path="build/_build.csproj" /></Folder><Project Path="src\App\App.csproj" /></Solution>`},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "repo")
			mustWriteFile(t, filepath.Join(root, test.file), test.text)
			mustWriteFile(t, filepath.Join(root, "src", "App", "App.csproj"), "<Project />")
			mustWriteFile(t, filepath.Join(root, "build", "_build.csproj"), "<Project />")
			mustWriteFile(t, filepath.Join(root, "build", "Directory.Build.props"), "<Project />")
			mustWriteFile(t, filepath.Join(root, "build", "Unlisted.csproj"), "<Project />")
			mustWriteFile(t, filepath.Join(parent, "build", "Outside.csproj"), "<Project />")

			tree := mustWalk(t, root, workspaceScanOptions{})
			if got, want := relPaths(t, root, tree.ProjectFiles), []string{"build/_build.csproj", "src/App/App.csproj"}; !slices.Equal(got, want) {
				t.Errorf("projects = %v, want %v", got, want)
			}
			want := []string{"build/Directory.Build.props", "build/_build.csproj", "src/App/App.csproj"}
			if got := relPaths(t, root, tree.WatchedFiles); !slices.Equal(got, want) {
				t.Errorf("watched = %v, want %v", got, want)
			}
		})
	}
}

// Git's ignore rules still keep out a project a solution lists.
func TestWalkLeavesOutIgnoredSolutionProjects(t *testing.T) {
	isolateGitExcludes(t, "")
	root := t.TempDir()
	initFakeRepo(t, root)
	mustWriteFile(t, filepath.Join(root, ".gitignore"), "build/\n")
	mustWriteFile(t, filepath.Join(root, "All.sln"), solutionText)
	mustWriteFile(t, filepath.Join(root, "build", "_build.csproj"), "<Project />")

	if tree := mustWalk(t, root, workspaceScanOptions{}); len(tree.ProjectFiles) != 0 || tree.GitIgnored != 1 {
		t.Errorf("projects = %v, git ignored %d; want none and 1", relPaths(t, root, tree.ProjectFiles), tree.GitIgnored)
	}
	tree := mustWalk(t, root, workspaceScanOptions{IncludeIgnored: true})
	if got := relPaths(t, root, tree.ProjectFiles); !slices.Equal(got, []string{"build/_build.csproj"}) {
		t.Errorf("projects with IncludeIgnored = %v", got)
	}
}
