package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/selfupdate"
)

// self-update --check names the release each build's track reaches, and the
// command that installs it.
func TestSelfUpdateTracks(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"tag_name":"v1.12.1"}`
		if strings.HasSuffix(req.URL.Path, "/releases") {
			body = `[{"tag_name":"v2.0.0-rc.10","prerelease":true},{"tag_name":"v1.12.1"}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	for _, c := range []struct {
		current string
		args    []string
		want    string
	}{
		{"1.12.0", nil, "guget 1.12.1 available; run guget self-update to install."},
		{"1.12.1", nil, "Guget is already current; no newer stable release is available."},
		{"1.12.1", []string{"--prerelease"}, "guget 2.0.0-rc.10 available; run guget self-update --prerelease to install."},
		{"2.0.0-rc.9", nil, "guget 2.0.0-rc.10 available; run guget self-update to install."},
		{"2.0.0-rc.10", nil, "Guget is already current; no newer release is available."},
	} {
		var stdout, stderr bytes.Buffer
		r := cliRuntime{stdout: &stdout, stderr: &stderr}
		args := append([]string{"--check"}, c.args...)
		executable := func() (string, error) { t.Fatal("--check looked up the executable"); return "", nil }
		if code := r.runSelfUpdate(context.Background(), args, selfupdate.New(c.current, client), executable); code != ExitSuccess {
			t.Fatalf("%s %v: code %d, stderr %q", c.current, args, code, stderr.String())
		}
		if got := strings.TrimSpace(stdout.String()); got != c.want {
			t.Errorf("%s %v:\n got %q\nwant %q", c.current, args, got, c.want)
		}
	}
}
