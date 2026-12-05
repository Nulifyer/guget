package nuget

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// NotRestoredError reports a project whose restored package graph could
// not be read because the project was never restored or its restore is out
// of date. Its text is dotnet's explanation, or guget's when FromAssets
// says guget read (or looked for) the project.assets.json itself.
type NotRestoredError struct {
	Problems   string
	FromAssets bool
}

func (e *NotRestoredError) Error() string { return e.Problems }

type NuGetGraphInspector struct {
	Runner msbuild.ProcessRunner
}

type graphDocument struct {
	Version  int `json:"version"`
	Problems []struct {
		Level string `json:"level"`
		Text  string `json:"text"`
	} `json:"problems"`
	Projects []struct {
		Path       string `json:"path"`
		Frameworks []struct {
			Framework        string `json:"framework"`
			TopLevelPackages []struct {
				ID               string `json:"id"`
				RequestedVersion string `json:"requestedVersion"`
				ResolvedVersion  string `json:"resolvedVersion"`
			} `json:"topLevelPackages"`
			TransitivePackages []struct {
				ID              string `json:"id"`
				ResolvedVersion string `json:"resolvedVersion"`
			} `json:"transitivePackages"`
		} `json:"frameworks"`
	} `json:"projects"`
}

// ResolveProject loads versioned dotnet package-list JSON without restoring.
// Missing or stale assets are returned as errors instead of being presented as
// a resolved graph.
func (i NuGetGraphInspector) ResolveProject(ctx context.Context, projectPath string, includeTransitive bool) ([]msbuild.PackageUse, error) {
	if i.Runner == nil {
		i.Runner = msbuild.ExecRunner{}
	}
	versionOutput, err := i.Runner.Run(ctx, "dotnet", "--version")
	if err != nil {
		return nil, fmt.Errorf("detect dotnet SDK: %w", err)
	}
	majorText, _, _ := strings.Cut(strings.TrimSpace(string(versionOutput)), ".")
	major, err := strconv.Atoi(majorText)
	if err != nil {
		return nil, fmt.Errorf("parse dotnet SDK version %q", strings.TrimSpace(string(versionOutput)))
	}
	var args []string
	if major >= 10 {
		args = []string{"package", "list", "--project", projectPath}
	} else {
		args = []string{"list", projectPath, "package"}
	}
	args = append(args, "--format", "json", "--output-version", "1", "--no-restore")
	if includeTransitive {
		args = append(args, "--include-transitive")
	}
	data, err := i.Runner.Run(ctx, "dotnet", args...)
	if err != nil {
		if problems := graphProblems(data); problems != "" {
			return nil, &NotRestoredError{Problems: problems}
		}
		return nil, fmt.Errorf("read restored package graph: %w", err)
	}
	var document graphDocument
	if err := msbuild.DecodeCommandJSON(data, &document); err != nil {
		return nil, fmt.Errorf("decode dotnet package-list JSON: %w", err)
	}
	if document.Version != 1 {
		return nil, fmt.Errorf("unsupported dotnet package-list output version %d", document.Version)
	}
	var uses []msbuild.PackageUse
	for _, project := range document.Projects {
		for _, framework := range project.Frameworks {
			for _, pkg := range framework.TopLevelPackages {
				uses = append(uses, msbuild.PackageUse{ProjectPath: project.Path, TargetFramework: framework.Framework, PackageID: pkg.ID, EvaluatedExpression: pkg.RequestedVersion, ResolvedVersion: pkg.ResolvedVersion, Direct: true})
			}
			if includeTransitive {
				for _, pkg := range framework.TransitivePackages {
					uses = append(uses, msbuild.PackageUse{ProjectPath: project.Path, TargetFramework: framework.Framework, PackageID: pkg.ID, ResolvedVersion: pkg.ResolvedVersion})
				}
			}
		}
	}
	return uses, nil
}

// graphProblems returns the problems a failed package list reported in its
// JSON output, such as a missing assets file, or "" when it reported none.
func graphProblems(output []byte) string {
	var document graphDocument
	if len(output) == 0 || msbuild.DecodeCommandJSON(output, &document) != nil {
		return ""
	}
	var texts []string
	for _, problem := range document.Problems {
		if text := strings.TrimSpace(problem.Text); text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "; ")
}
