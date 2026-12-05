package msbuild

import (
	"path/filepath"
	"testing"
)

// AssetsFilePath follows the SDK: ProjectAssetsFile, then
// MSBuildProjectExtensionsPath, then BaseIntermediateOutputPath, then the
// artifacts layout, then obj/ next to the project.
func TestAssetsFilePathFollowsTheSDK(t *testing.T) {
	const project = `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`
	for _, test := range []struct {
		name  string
		props string // Directory.Build.props body
		want  string // relative to the workspace
	}{
		{"default", ``, "src/App/obj/project.assets.json"},
		{"ProjectAssetsFile", `<ProjectAssetsFile>restore/assets.json</ProjectAssetsFile>`, "src/App/restore/assets.json"},
		{"MSBuildProjectExtensionsPath", `<MSBuildProjectExtensionsPath>$(MSBuildThisFileDirectory)ext/$(MSBuildProjectName)/</MSBuildProjectExtensionsPath>`, "ext/App/project.assets.json"},
		{"BaseIntermediateOutputPath", `<BaseIntermediateOutputPath>../../build/obj/</BaseIntermediateOutputPath>`, "build/obj/project.assets.json"},
		{"UseArtifactsOutput", `<UseArtifactsOutput>true</UseArtifactsOutput>`, "artifacts/obj/App/project.assets.json"},
		{"ArtifactsPath", `<ArtifactsPath>$(MSBuildThisFileDirectory)out</ArtifactsPath>`, "out/obj/App/project.assets.json"},
		{"ArtifactsProjectName", `<UseArtifactsOutput>true</UseArtifactsOutput><ArtifactsProjectName>Renamed</ArtifactsProjectName>`, "artifacts/obj/Renamed/project.assets.json"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{
				"Directory.Build.props": `<Project><PropertyGroup>` + test.props + `</PropertyGroup></Project>`,
				"src/App/App.csproj":    project,
			})
			parsed, err := ParseCsproj(filepath.Join(root, "src", "App", "App.csproj"))
			if err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(root, filepath.FromSlash(test.want)); parsed.AssetsFile != want {
				t.Errorf("AssetsFile = %s, want %s", parsed.AssetsFile, want)
			}
		})
	}
}
