package main

import (
	"strings"
	"testing"
)

func TestSourcesOutputRedactsQuotedCredentials(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, root+"/NuGet.Config", `<configuration><packageSources><clear/>
		<add key="quoted" value="https://user:pa&apos;ss@feed.test/index.json"/>
		<add key="token" value="https://tok&apos;secret@other.test/index.json"/></packageSources></configuration>`)
	writeCLIProject(t, root, "App", minimalProject)
	for _, format := range []string{"json", "jsonl", "tsv", "table", "{{.url}}"} {
		code, stdout, stderr := runHermetic(t, "sources", "--project", root, "--format", format)
		if code != ExitSuccess || strings.Contains(stdout, "pa'ss") || strings.Contains(stdout, "secret") || strings.Contains(stderr, "secret") {
			t.Fatalf("%s: code=%d stdout=%s stderr=%s", format, code, stdout, stderr)
		}
		if !strings.Contains(stdout, "https://user:***@feed.test") || !strings.Contains(stdout, "https://***@other.test") {
			t.Fatalf("%s: redacted URLs missing:\n%s", format, stdout)
		}
	}
}
