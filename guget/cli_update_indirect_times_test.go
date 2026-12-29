package main

import (
	"archive/zip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Logs what update --dry-run costs for a go.mod with 20 direct and 300
// indirect requirements, each with an update, and how many requests the proxy
// had at once, when it answers at once and after 20 ms (go test -v). Under the
// race detector it is 30 indirect ones.
func TestIndirectUpdateTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("asks for 320 modules")
	}
	modules := 320
	if underRace {
		modules = 50
	}
	for _, delay := range []time.Duration{0, 20 * time.Millisecond} {
		var mu sync.Mutex
		requests, now, most := 0, 0, 0
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			requests, now = requests+1, now+1
			most = max(most, now)
			mu.Unlock()
			defer func() { mu.Lock(); now--; mu.Unlock() }()
			time.Sleep(delay)
			mod, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/@v/")
			switch {
			case file == "list":
				fmt.Fprint(w, "v1.0.0\nv1.1.0\n")
			case strings.HasSuffix(file, ".mod"):
				fmt.Fprintf(w, "module %s\n\ngo 1.22\n", mod)
			case strings.HasSuffix(file, ".zip"):
				z := zip.NewWriter(w)
				z.Create(mod + "@" + strings.TrimSuffix(file, ".zip") + "/m.go")
				z.Close()
			default:
				http.NotFound(w, r)
			}
		}))
		isolateEcosystemHome(t)
		for name, value := range map[string]string{"GOPROXY": proxy.URL, "GOSUMDB": "off", "GOENV": "off"} {
			t.Setenv(name, value)
		}
		goMod := "module example.com/app\n\ngo 1.22\n\nrequire (\n"
		for i := range modules {
			goMod += fmt.Sprintf("\texample.com/m%d v1.0.0%s\n", i, map[bool]string{true: " // indirect"}[i >= 20])
		}
		root := t.TempDir()
		mustWriteFile(t, filepath.Join(root, "go.mod"), goMod+")\n")
		start := time.Now()
		code, stdout, stderr := runHermetic(t, "update", "--dry-run", "--project", root, "--format", "json")
		took := time.Since(start).Round(time.Millisecond)
		proxy.Close()
		if code != ExitSuccess {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		t.Logf("%d modules, answers after %v: %v, %d changes, %d requests, at most %d at once", modules, delay, took, len(decodePlan(t, stdout).Changes), requests, most)
	}
}
