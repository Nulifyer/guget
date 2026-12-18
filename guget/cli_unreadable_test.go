package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A manifest Guget cannot read fails a listing of nothing else with exit 2,
// and makes a listing of other projects partial, naming the file once.
func TestListReportsUnreadableManifest(t *testing.T) {
	root := t.TempDir()
	bad := filepath.Join(root, "badnpm", "package.json")
	writeTestFile(t, bad, `{"name": "x", "dependencies": {`)

	code, _, stderr := runCLIForTest(t, "list", "--project", root, "--format", "json")
	if code != ExitWorkspace || strings.Count(stderr, "package.json") != 1 || !strings.Contains(stderr, "cannot read") {
		t.Fatalf("only an unreadable manifest: code=%d stderr=%s", code, stderr)
	}

	writeTestFile(t, filepath.Join(root, "goodnpm", "package.json"), `{"name": "y", "dependencies": {"left-pad": "1.0.0"}}`)
	code, stdout, stderr := runCLIForTest(t, "list", "--project", root, "--format", "json")
	if code != ExitPartial || strings.Count(stderr, "package.json") != 1 {
		t.Fatalf("one of two manifests unreadable: code=%d stderr=%s", code, stderr)
	}
	var doc struct {
		Status   string            `json:"status"`
		Packages []json.RawMessage `json:"packages"`
		Warnings []string          `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Status != "partial" || len(doc.Packages) != 1 || len(doc.Warnings) != 1 || !strings.Contains(doc.Warnings[0], "badnpm") {
		t.Fatalf("doc = %s", stdout)
	}
}
