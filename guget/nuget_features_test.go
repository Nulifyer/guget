package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
)

// Search asks the source for prereleases with --prerelease or when the
// update target is compatible, and reports downloads and the verified flag
// when the source does.
func TestSearchPrereleaseDownloadsAndVerified(t *testing.T) {
	root := t.TempDir()
	writeCLIProject(t, root, "App", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="test" value="https://packages.example.test/index.json"/></packageSources></configuration>`)
	var mu sync.Mutex
	var prerelease []string
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		mu.Lock()
		prerelease = append(prerelease, request.URL.Query().Get("prerelease"))
		mu.Unlock()
		body := `{"totalHits":2,"data":[` +
			`{"id":"Example.Core","version":"2.0.0-beta","totalDownloads":1700000,"verified":true},` +
			`{"id":"Example.Other","version":"1.0.0"}]}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: request}, nil
	})
	newService := func(_ context.Context, source nugetconfig.Source) (*feed.NugetService, error) {
		return feed.NewServiceWithEndpoints(feed.Endpoints{SourceName: source.Name, SourceURL: source.URL, SearchBase: "https://packages.example.test/search", RegBase: "https://packages.example.test/registration/", Client: &http.Client{Transport: transport}}), nil
	}
	for _, test := range []struct {
		target string
		args   []string
		want   string
	}{
		{"stable", nil, "false"},
		{"stable", []string{"--prerelease"}, "true"},
		{"compatible", nil, "true"},
		{"compatible-stable", nil, "false"},
	} {
		t.Setenv("GUGET_UPDATE_TARGET", test.target)
		prerelease = nil
		code, stdout, stderr := runCLIWith(t, &cliRuntime{newService: newService}, append([]string{"search", "Example", "--project", root, "--format", "json"}, test.args...)...)
		if code != ExitSuccess {
			t.Fatalf("%s %v: code %d, stderr %s", test.target, test.args, code, stderr)
		}
		if strings.Join(prerelease, ",") != test.want {
			t.Errorf("%s %v: prerelease=%v, want %s", test.target, test.args, prerelease, test.want)
		}
		var document struct {
			Results []map[string]any `json:"results"`
		}
		if err := json.Unmarshal([]byte(stdout), &document); err != nil {
			t.Fatal(err)
		}
		if len(document.Results) != 2 {
			t.Fatalf("results = %v", document.Results)
		}
		first, second := document.Results[0], document.Results[1]
		if first["downloads"] != float64(1700000) || first["verified"] != true {
			t.Errorf("reported values lost: %v", first)
		}
		if downloads, ok := second["downloads"]; !ok || downloads != nil {
			t.Errorf("unreported downloads should be null: %v", second)
		}
		if verified, ok := second["verified"]; !ok || verified != nil {
			t.Errorf("unreported verified should be null: %v", second)
		}
	}
}
