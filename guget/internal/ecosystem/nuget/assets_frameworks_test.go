package nuget

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// An assets file restored for another target framework is out of date, as
// one restored for another version is: RestoredGraph says to restore.
func TestRestoredGraphRefusesARestoreForAnotherFramework(t *testing.T) {
	f := newAssetsFixture(t)
	f.write("NuGet.Config", `<configuration><packageSources><clear/><add key="feed" value="https://feed.example.test/v3/index.json"/></packageSources></configuration>`)
	project := func(frameworks string) string {
		return `<Project><PropertyGroup><TargetFrameworks>` + frameworks + `</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="Top" Version="1.0.0" /></ItemGroup></Project>`
	}
	app := f.write("App/App.csproj", project("net8.0"))
	f.assets(app, map[string]map[string]map[string]string{"net8.0": {"Top/1.0.0": nil}}, map[string]string{"Top": "1.0.0"})
	a := New(Options{})
	if _, err := a.RestoredGraph(context.Background(), f.load(a, "App.csproj")); err != nil {
		t.Fatalf("a current restore: %v", err)
	}
	for frameworks, want := range map[string]string{
		"net9.0":        "targets net9.0",
		"net8.0;net9.0": "targets net9.0",
	} {
		f.write("App/App.csproj", project(frameworks))
		a = New(Options{})
		_, err := a.RestoredGraph(context.Background(), f.load(a, "App.csproj"))
		var notRestored *NotRestoredError
		if !errors.As(err, &notRestored) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "net8.0") {
			t.Errorf("%s: err = %v", frameworks, err)
		}
	}
	f.assets(app, map[string]map[string]map[string]string{"net8.0": {"Top/1.0.0": nil}, "net9.0": {"Top/1.0.0": nil}}, map[string]string{"Top": "1.0.0"})
	f.write("App/App.csproj", project("net9.0"))
	a = New(Options{})
	if _, err := a.RestoredGraph(context.Background(), f.load(a, "App.csproj")); err == nil || !strings.Contains(err.Error(), "no longer targets net8.0") {
		t.Errorf("a framework dropped since the restore: err = %v", err)
	}
}
