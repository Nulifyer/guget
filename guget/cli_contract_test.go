package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
)

func runCLIWith(t *testing.T, runtime *cliRuntime, args ...string) (ExitCode, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	runtime.stdout, runtime.stderr = &stdout, &stderr
	code := runtime.dispatch(context.Background(), args)
	return code, stdout.String(), stderr.String()
}

func runHermetic(t *testing.T, args ...string) (ExitCode, string, string) {
	t.Helper()
	noDotnet(t)
	return runCLIWith(t, &cliRuntime{refresh: hermeticRefresh()}, args...)
}

// hermeticRefresh runs no package manager: a lockfile update or restore
// succeeds without running anything. A test that put a fake tool on PATH
// (installFakeTool) gets nil, which runs it.
func hermeticRefresh() func(context.Context, lockfileRefresh, io.Writer) error {
	if os.Getenv("GUGET_FAKE_TOOL") != "" {
		return nil
	}
	return func(context.Context, lockfileRefresh, io.Writer) error { return nil }
}

func TestVerbSpecFlagsAreDocumentedAndCompleted(t *testing.T) {
	bash, _ := completionScript("bash")
	zsh, _ := completionScript("zsh")
	fish, _ := completionScript("fish")
	usage := cliUsage()
	for _, spec := range cliVerbsInOrder() {
		help := verbHelp(spec)
		if !strings.Contains(usage, "  "+spec.Name) {
			t.Errorf("guget help does not list %s", spec.Name)
		}
		for _, script := range []string{bash, zsh, fish} {
			if !strings.Contains(script, spec.Name) {
				t.Errorf("completion does not offer verb %s", spec.Name)
			}
		}
		for _, flag := range spec.Flags {
			if !strings.Contains(help, "--"+flag.Name) {
				t.Errorf("%s help omits --%s", spec.Name, flag.Name)
			}
			if !strings.Contains(zsh, "--"+flag.Name) {
				t.Errorf("zsh completion omits --%s", flag.Name)
			}
			if !strings.Contains(fish, fmt.Sprintf("'__fish_seen_subcommand_from %s' -l %s", spec.Name, flag.Name)) {
				t.Errorf("fish completion omits %s --%s", spec.Name, flag.Name)
			}
			bashFlags := bashFlagWords(t, bash, spec.Name)
			if !containsFold(bashFlags, "--"+flag.Name) {
				t.Errorf("bash completion omits %s --%s (have %v)", spec.Name, flag.Name, bashFlags)
			}
			// Every documented flag parses; nothing else does.
			argv := []string{"--" + flag.Name}
			if flag.takesValue() {
				value := "x"
				if len(flag.Choices) > 0 {
					value = flag.Choices[0]
				}
				argv = append(argv, value)
			}
			for _, positional := range spec.Positionals {
				if !positional.Optional {
					argv = append(argv, "value")
				}
			}
			if _, err := parseVerbArgs(spec, argv); err != nil && strings.Contains(err.Error(), "unknown flag") {
				t.Errorf("%s rejects documented flag --%s: %v", spec.Name, flag.Name, err)
			}
		}
		if _, err := parseVerbArgs(spec, []string{"--definitely-undocumented"}); err == nil || !strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("%s accepted an undocumented flag: %v", spec.Name, err)
		}
	}
}

// bashFlagWords extracts the flag list offered for one verb.
func bashFlagWords(t *testing.T, script, verb string) []string {
	t.Helper()
	start := strings.Index(script, "\n    "+verb+")\n")
	if start < 0 {
		t.Fatalf("bash completion has no case for %s", verb)
	}
	section := script[start:]
	marker := `if [[ "$cur" == -* ]]; then COMPREPLY=($(compgen -W "`
	at := strings.Index(section, marker)
	if at < 0 {
		t.Fatalf("bash completion offers no flags for %s", verb)
	}
	words := section[at+len(marker):]
	return strings.Fields(words[:strings.Index(words, `"`)])
}

func TestBashCompletionFallsBackToFilesForFlagValues(t *testing.T) {
	bash, _ := completionScript("bash")
	if !strings.Contains(bash, "complete -o default -F _guget guget") {
		t.Fatal("bash completion must fall back to default file completion")
	}
	// Flags are offered only for words that start with "-".
	if strings.Count(bash, `if [[ "$cur" == -* ]]`) < len(cliVerbRegistry) {
		t.Fatal("bash completion offers flags without a leading dash")
	}
}

func TestHelpBehavesTheSameForEveryVerb(t *testing.T) {
	for _, spec := range cliVerbsInOrder() {
		for _, args := range [][]string{{spec.Name, "--help"}, {spec.Name, "-h"}, {"help", spec.Name}} {
			code, stdout, stderr := runHermetic(t, args...)
			if code != ExitSuccess || stderr != "" || !strings.HasPrefix(stdout, "Usage: guget "+spec.Name) {
				t.Fatalf("args=%v code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
			}
		}
	}
}

func TestSearchHelpShowsDefaultTimeoutAndNoColorNote(t *testing.T) {
	help := verbHelp(lookupCLIVerb("search"))
	if !strings.Contains(help, "(default: 30s)") || !strings.Contains(help, "--no-color") || !strings.Contains(flagNoColor.Description, "other CLI output is never colored") {
		t.Fatalf("help=%s", help)
	}
	if !strings.Contains(cliUsage(), "--theme") {
		t.Fatal("guget help should mention TUI options")
	}
}

func TestParseCLIFormat(t *testing.T) {
	for _, test := range []struct {
		raw     string
		kind    cliFormatKind
		wantErr string
	}{
		{raw: "table", kind: formatTable},
		{raw: "TSV", kind: formatTSV},
		{raw: "json", kind: formatJSON},
		{raw: "jsonl", kind: formatJSONL},
		{raw: "{{.package}}", kind: formatTemplate},
		{raw: `table {{.package}}\t{{.version}}`, kind: formatTableTemplate},
		{raw: "yaml", wantErr: "invalid --format"},
		{raw: "{{.package", wantErr: "invalid --format template"},
		{raw: "{{nosuchfunc .package}}", wantErr: "invalid --format template"},
	} {
		format, err := parseCLIFormat(test.raw)
		if test.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Errorf("%q: err=%v", test.raw, err)
			}
			continue
		}
		if err != nil || format.kind != test.kind {
			t.Errorf("%q: kind=%v err=%v", test.raw, format.kind, err)
		}
	}
}

func TestRenderTemplatesAndTables(t *testing.T) {
	resolved := "1.2.0"
	rows := []cliPackageRow{
		{Project: "App.csproj", Package: "Example.Core", ResolvedVersion: &resolved, TargetFrameworks: []string{"net8.0", "net9.0"}},
		{Project: "Lib.csproj", Package: "Other", TargetFrameworks: []string{}},
	}
	result := cliResult{Document: rows, Items: rows, Columns: packageColumns}
	render := func(raw string, noHeaders bool) string {
		t.Helper()
		format, err := parseCLIFormat(raw)
		if err != nil {
			t.Fatal(err)
		}
		data, err := renderCLIResult(format, noHeaders, result)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := render("{{.package}}@{{.resolvedVersion}}", false); got != "Example.Core@1.2.0\nOther@\n" {
		t.Fatalf("template=%q", got)
	}
	if got := render(`{{.package}} {{join .targetFrameworks ";"}} {{json .resolvedVersion}} {{upper .project}}`, false); got != "Example.Core net8.0;net9.0 \"1.2.0\" APP.CSPROJ\nOther  null LIB.CSPROJ\n" {
		t.Fatalf("funcs=%q", got)
	}
	table := render(`table {{.package}}\t{{.resolvedVersion}}`, false)
	if lines := strings.Split(table, "\n"); lines[0] != "PACKAGE       RESOLVEDVERSION" || lines[1] != "Example.Core  1.2.0" {
		t.Fatalf("table template=%q", table)
	}
	if got := render(`table {{.package}}\t{{.resolvedVersion}}`, true); strings.Contains(got, "PACKAGE") {
		t.Fatalf("no-headers table template=%q", got)
	}
	if got := render("tsv", false); !strings.HasPrefix(got, "PROJECT\tPACKAGE\tREQUESTED\tRESOLVED\tVERSION_OWNER\tFRAMEWORKS\n") || !strings.Contains(got, "net8.0,net9.0") {
		t.Fatalf("tsv=%q", got)
	}
	if got := render("tsv", true); strings.Contains(got, "PROJECT") {
		t.Fatalf("no-headers tsv=%q", got)
	}
	if got := render("table", true); strings.Contains(got, "PROJECT") || !strings.Contains(got, "Example.Core") {
		t.Fatalf("no-headers table=%q", got)
	}
	jsonl := render("jsonl", false)
	if lines := strings.Split(strings.TrimSpace(jsonl), "\n"); len(lines) != 2 || !strings.Contains(lines[1], `"resolvedVersion":null`) {
		t.Fatalf("jsonl=%q", jsonl)
	}
}

// A key a row leaves out when empty, such as paths, is a template field:
// validation accepts it, and a row without it renders it as null.
func TestTemplatesMayNameKeysSomeRowsLeaveOut(t *testing.T) {
	keys := cliTemplateKeys(cliPackageRow{})
	if !slices.Contains(keys, "paths") || !slices.Contains(keys, "approximate") || keys[0] != "ecosystem" {
		t.Fatalf("package row keys = %v", keys)
	}
	if keys := cliTemplateKeys(planDocument{}); keys[0] != "schemaVersion" || !slices.Contains(keys, "notes") || !slices.Contains(keys, "fixes") {
		t.Fatalf("plan document keys = %v", keys)
	}
	format, err := parseCLIFormat("{{.package}} {{json .paths}} {{.approximate}}")
	if err != nil {
		t.Fatal(err)
	}
	if err := format.validateTemplateFields(keys); err != nil {
		t.Fatal(err)
	}
	format.listKeys = templateListKeys(cliPackageRow{})
	rows := []cliPackageRow{{Package: "qs", Paths: []string{"express 4.17.1 > qs 6.7.0"}, Approximate: true}, {Package: "express"}}
	data, err := renderCLIResult(format, false, cliResult{Document: rows, Items: rows})
	if err != nil {
		t.Fatal(err)
	}
	// A list key the row leaves out is an empty list; any other key is null.
	if want := "qs [\"express 4.17.1 > qs 6.7.0\"] true\nexpress [] \n"; string(data) != want {
		t.Fatalf("rendered %q, want %q", data, want)
	}
	// Ranging over a list key works on rows that leave it out.
	ranged, err := parseCLIFormat("{{.package}}{{range .paths}} [{{.}}]{{end}}")
	if err != nil {
		t.Fatal(err)
	}
	ranged.listKeys = templateListKeys(cliPackageRow{})
	data, err = renderCLIResult(ranged, false, cliResult{Document: rows, Items: rows})
	if err != nil {
		t.Fatal(err)
	}
	if want := "qs [express 4.17.1 > qs 6.7.0]\nexpress\n"; string(data) != want {
		t.Fatalf("rendered %q, want %q", data, want)
	}
}

func TestInvalidFormatIsRejectedBeforeWorkspaceWork(t *testing.T) {
	calls := noDotnet(t)
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	for _, format := range []string{"{{.pacakge}}", "{{.package", "yaml"} {
		code, stdout, stderr := runCLIWith(t, &cliRuntime{}, "list", "--project", missing, "--format", format)
		if code != ExitUsage || stdout != "" || !strings.Contains(stderr, "--format") {
			t.Fatalf("format=%q code=%d stdout=%q stderr=%q", format, code, stdout, stderr)
		}
	}
	if ran := calls(); len(ran) != 0 {
		t.Fatalf("format validation ran dotnet: %v", ran)
	}
	// A dry run's template fields are plan rows; the result document's fields
	// are rejected there.
	code, _, stderr := runHermetic(t, "update", "Example", "--all", "--version", "2.0.0", "--dry-run", "--project", missing, "--format", "{{.status}}")
	if code != ExitUsage || !strings.Contains(stderr, `unknown field "status"`) {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestTemplateExecutionErrorsAreRejectedBeforeWork(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	for _, test := range []struct {
		args  []string
		valid bool
	}{
		{args: []string{"list", "--format", "{{.package.x}}"}},
		{args: []string{"list", "--format", "{{range .advisories}}{{.nope}}{{end}}"}},
		{args: []string{"list", "--format", "{{range .advisories}}{{.severity}}{{end}}{{.updateTarget}}"}, valid: true},
		{args: []string{"update", "Example", "--all", "--version", "2.0.0", "--format", "{{.status.x}}"}},
		{args: []string{"update", "Example", "--all", "--version", "2.0.0", "--format", "{{range .changes}}{{.version.x}}{{end}}"}},
		{args: []string{"update", "Example", "--all", "--version", "2.0.0", "--dry-run", "--format", "{{.path.x}}"}},
		{args: []string{"update", "Example", "--all", "--version", "2.0.0", "--format", "{{len .changed}} {{.error}}"}, valid: true},
		{args: []string{"sources", "--format", "{{.patterns.x}}"}},
	} {
		code, stdout, stderr := runHermetic(t, append(test.args, "--project", missing)...)
		if test.valid {
			// A valid template gets as far as the missing workspace.
			if code != ExitWorkspace {
				t.Errorf("%v: code=%d stderr=%q", test.args, code, stderr)
			}
			continue
		}
		if code != ExitUsage || stdout != "" || !strings.Contains(stderr, "invalid --format template") {
			t.Errorf("%v: code=%d stdout=%q stderr=%q", test.args, code, stdout, stderr)
		}
	}
}

func TestOutputFailureAfterAnEditExitsWithWriteError(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/></packageSources></configuration>`)
	project := writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	before, _ := os.ReadFile(project)
	code, _, stderr := runHermetic(t, "update", "Example", "--file", project, "--version", "2.0.0", "--project", root, "--format", "{{.status.x}}")
	if after, _ := os.ReadFile(project); code != ExitUsage || !bytes.Equal(before, after) {
		t.Fatalf("invalid template: code=%d stderr=%q, project changed=%v", code, stderr, !bytes.Equal(before, after))
	}
	// The sample row's empty status skips this branch, so only the applied
	// result fails to render: the edit is in place and the exit is 5.
	code, _, stderr = runHermetic(t, "update", "Example", "--file", project, "--version", "2.0.0", "--project", root, "--format", `{{if eq .status "changed"}}{{.status.x}}{{end}}`)
	after, _ := os.ReadFile(project)
	if code != ExitWrite || !strings.Contains(string(after), `Version="2.0.0"`) || !strings.Contains(stderr, "package changes were applied") {
		t.Fatalf("code=%d stderr=%q project=%s", code, stderr, after)
	}
}

func TestDefaultFormatIsTableOnlyForATerminal(t *testing.T) {
	old := isTerminalWriter
	t.Cleanup(func() { isTerminalWriter = old })
	for _, test := range []struct {
		terminal bool
		output   string
		want     cliFormatKind
	}{
		{terminal: true, want: formatTable},
		{terminal: true, output: "-", want: formatTable},
		{terminal: true, output: "result.tsv", want: formatTSV},
		{terminal: false, want: formatTSV},
	} {
		isTerminalWriter = func(io.Writer) bool { return test.terminal }
		if got := defaultCLIFormat(io.Discard, test.output).kind; got != test.want {
			t.Errorf("terminal=%v output=%q: got %v want %v", test.terminal, test.output, got, test.want)
		}
	}
}

func TestJSONFailuresStillProduceADocument(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	code, stdout, stderr := runHermetic(t, "list", "--project", missing, "--format", "json")
	if code != ExitWorkspace || stderr == "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if !strings.HasPrefix(stdout, "{\n  \"schemaVersion\": 1,\n  \"command\": \"list\",\n  \"status\": \"failed\",\n  \"error\": ") {
		t.Fatalf("stdout=%s", stdout)
	}
	var document listDocument
	if err := json.Unmarshal([]byte(stdout), &document); err != nil || document.Packages == nil || document.Warnings == nil || document.Error == nil {
		t.Fatalf("document=%+v err=%v", document, err)
	}

	// Usage errors and non-JSON formats keep stdout empty.
	for _, args := range [][]string{
		{"list", "--project", missing, "--format", "json", "--bogus"},
		{"list", "--project", missing, "--format", "jsonl"},
		{"list", "--project", missing, "--format", "{{.package}}"},
	} {
		if _, stdout, stderr := runHermetic(t, args...); stdout != "" || stderr == "" {
			t.Fatalf("args=%v stdout=%q stderr=%q", args, stdout, stderr)
		}
	}
}

func TestRefusedEditReportsJSONStatus(t *testing.T) {
	root := t.TempDir()
	project := writeCLIProject(t, root, "App", `<Project><ItemGroup><PackageReference Include="Other" Version="1.0.0" /></ItemGroup></Project>`)
	code, stdout, _ := runHermetic(t, "update", "Example", "--project", root, "--file", project, "--version", "2.0.0", "--format", "json")
	var document planDocument
	if err := json.Unmarshal([]byte(stdout), &document); err != nil {
		t.Fatalf("stdout=%s err=%v", stdout, err)
	}
	// App.csproj does not declare Example, so update looks for it in the
	// project's restored graph, which it does not have either.
	if code != ExitRefused || document.Status != "refused" || document.Error == nil || !strings.Contains(*document.Error, "not declared by any project") {
		t.Fatalf("code=%d document=%+v", code, document)
	}
}

func TestExitCodeMapping(t *testing.T) {
	root := t.TempDir()
	project := writeCLIProject(t, root, "App", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="test" value="https://packages.example.test/index.json"/><add key="local" value="./local-feed"/></packageSources></configuration>`)
	blocking := func(ctx context.Context, _ nugetconfig.Source) (*feed.NugetService, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	t.Run("timeout", func(t *testing.T) {
		code, stdout, stderr := runCLIWith(t, &cliRuntime{newService: blocking}, "search", "Example", "--project", root, "--timeout", "20ms", "--format", "json")
		if code != ExitTimeout || !strings.Contains(stderr, "guget: timed out after 20ms") || !strings.Contains(stdout, `"status": "timed-out"`) {
			t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
		}
	})
	t.Run("interrupt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		service := func(ctx context.Context, _ nugetconfig.Source) (*feed.NugetService, error) {
			cancel()
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var stdout, stderr bytes.Buffer
		runtime := &cliRuntime{stdout: &stdout, stderr: &stderr, newService: service}
		code := runtime.dispatch(ctx, []string{"search", "Example", "--project", root, "--timeout", "1h"})
		if code != ExitInterrupted || !strings.Contains(stderr.String(), "interrupted") {
			t.Fatalf("code=%d stderr=%s", code, stderr.String())
		}
	})
	t.Run("unknown source", func(t *testing.T) {
		code, _, stderr := runHermetic(t, "search", "Example", "--project", root, "--source", "typo")
		if code != ExitUsage || !strings.Contains(stderr, `unknown --source "typo"`) {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
	})
	t.Run("restore-only source skipped", func(t *testing.T) {
		service := func(_ context.Context, source nugetconfig.Source) (*feed.NugetService, error) {
			return nil, errors.New("offline")
		}
		code, _, stderr := runCLIWith(t, &cliRuntime{newService: service}, "search", "Example", "--project", root, "--source", "local")
		if code != ExitUsage || !strings.Contains(stderr, "restore-only") {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
	})
	t.Run("invalid version", func(t *testing.T) {
		code, _, stderr := runHermetic(t, "update", "Example", "--project", root, "--file", project, "--version", "not-a-version")
		if code != ExitUsage || !strings.Contains(stderr, "invalid --version") {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
	})
	t.Run("conflicting scope", func(t *testing.T) {
		code, _, _ := runHermetic(t, "update", "Example", "--project", root, "--file", project, "--all", "--version", "2.0.0")
		if code != ExitUsage {
			t.Fatalf("code=%d", code)
		}
	})
	t.Run("bad project", func(t *testing.T) {
		code, _, _ := runHermetic(t, "sources", "--project", filepath.Join(root, "missing"))
		if code != ExitWorkspace {
			t.Fatalf("code=%d", code)
		}
	})
	t.Run("SDK project needs no dotnet", func(t *testing.T) {
		dir := t.TempDir()
		path := writeCLIProject(t, dir, "Sdk", `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
		useNuGetFeed(t, dir, "Example")
		code, _, stderr := runHermetic(t, "update", "Example", "--project", dir, "--file", path, "--version", "2.0.0")
		if data, _ := os.ReadFile(path); code != ExitSuccess || !strings.Contains(string(data), `Version="2.0.0"`) {
			t.Fatalf("code=%d stderr=%s project=%s", code, stderr, data)
		}
	})
	t.Run("computed version", func(t *testing.T) {
		dir := t.TempDir()
		path := writeCLIProject(t, dir, "Computed", `<Project><PropertyGroup><ExampleVersion>$([System.String]::Copy('1.0.0'))</ExampleVersion></PropertyGroup><ItemGroup><PackageReference Include="Example" Version="$(ExampleVersion)" /></ItemGroup></Project>`)
		before, _ := os.ReadFile(path)
		code, _, stderr := runHermetic(t, "update", "Example", "--project", dir, "--file", path, "--version", "2.0.0")
		after, _ := os.ReadFile(path)
		if code != ExitRefused || !strings.Contains(stderr, "is not written in any file guget can edit") || !bytes.Equal(before, after) {
			t.Fatalf("code=%d stderr=%s project=%s", code, stderr, after)
		}
	})
}

func TestShowUnreferencedPackageIsEmptySuccess(t *testing.T) {
	root := t.TempDir()
	writeCLIProject(t, root, "App", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	code, stdout, stderr := runHermetic(t, "show", "Missing.Package", "--project", root, "--format", "json")
	var document listDocument
	if err := json.Unmarshal([]byte(stdout), &document); err != nil {
		t.Fatal(err)
	}
	if code != ExitSuccess || len(document.Packages) != 0 || document.Packages == nil || !strings.Contains(stderr, "is not referenced") {
		t.Fatalf("code=%d document=%+v stderr=%s", code, document, stderr)
	}
}

func TestListRowsAreCompleteAndSortedInBothModes(t *testing.T) {
	root := t.TempDir()
	restoredProject := writeCLIProject(t, root, "Restored", `<Project><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="zeta" Version="1.0.0" /><PackageReference Include="Alpha" Version="2.0.0" /></ItemGroup></Project>`)
	writeCLIProject(t, root, "Unrestored", `<Project><PropertyGroup><TargetFrameworks>net9.0;net8.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="Alpha" Version="2.0.0" /></ItemGroup></Project>`)
	refs := map[string]string{"Alpha": "2.0.0", "zeta": "1.0.0"}
	libraries := map[string]map[string]string{"Alpha/2.0.0": nil, "zeta/1.0.0": nil}
	writeAssetsFile(t, restoredProject, assetsTarget{"net8.0", refs, libraries}, assetsTarget{"net9.0", refs, libraries})
	calls := noDotnet(t)
	code, stdout, stderr := runCLIWith(t, &cliRuntime{}, "list", "--project", root, "--format", "jsonl")
	if code != ExitPartial || !strings.Contains(stderr, "Unrestored.csproj: resolved versions unavailable") || !strings.Contains(stderr, "Restore it with:") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if ran := calls(); len(ran) != 0 {
		t.Fatalf("list ran dotnet: %v", ran)
	}
	// The hint's relative path uses forward slashes on every system, as the
	// other paths relative to the workspace do.
	if !strings.Contains(stderr, " --file Unrestored/Unrestored.csproj") {
		t.Errorf("restore hint does not name Unrestored/Unrestored.csproj:\n%s", stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	var got []string
	for _, line := range lines {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		for _, key := range cliRowKeys(cliPackageRow{}) {
			if _, ok := row[key]; !ok {
				t.Fatalf("row lacks %q: %s", key, line)
			}
		}
		got = append(got, fmt.Sprintf("%s %s %v %v", row["package"], row["project"], row["targetFramework"], row["resolvedVersion"]))
	}
	want := []string{
		"Alpha Restored.csproj net8.0 2.0.0",
		"Alpha Restored.csproj net9.0 2.0.0",
		"Alpha Unrestored.csproj net8.0 <nil>",
		"Alpha Unrestored.csproj net9.0 <nil>",
		"zeta Restored.csproj net8.0 1.0.0",
		"zeta Restored.csproj net9.0 1.0.0",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestReadVerbOutputCannotOverwriteWorkspaceInputs(t *testing.T) {
	root := t.TempDir()
	project := writeCLIProject(t, root, "App", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	config := filepath.Join(root, "NuGet.Config")
	mustWriteFile(t, config, `<configuration><packageSources><clear /></packageSources></configuration>`)
	for _, args := range [][]string{
		{"list", "--project", root, "--output", project},
		{"show", "Example", "--project", root, "--output", project},
		{"sources", "--project", root, "--output", config},
		{"search", "Example", "--project", root, "--output", config},
		{"restore", "--all", "--project", root, "--output", project, "--format", "json"},
	} {
		beforeProject, _ := os.ReadFile(project)
		beforeConfig, _ := os.ReadFile(config)
		code, stdout, stderr := runHermetic(t, args...)
		if code != ExitWrite || !strings.Contains(stderr, "overwrite a workspace input") {
			t.Fatalf("args=%v code=%d stderr=%s", args, code, stderr)
		}
		afterProject, _ := os.ReadFile(project)
		afterConfig, _ := os.ReadFile(config)
		if !bytes.Equal(beforeProject, afterProject) || !bytes.Equal(beforeConfig, afterConfig) {
			t.Fatalf("args=%v overwrote a workspace input", args)
		}
		if args[len(args)-1] == "json" && !strings.Contains(stdout, `"status": "failed"`) {
			t.Fatalf("refused output should report on stdout: %q", stdout)
		}
	}
}

func TestOutputCannotReplaceLockSolutionOrGlobalJSONFiles(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "repo")
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear /></packageSources></configuration>`)
	writeCLIProject(t, filepath.Join(root, "sub"), "App", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	named := writeCLIProject(t, root, "My Lib", `<Project><PropertyGroup><NuGetLockFilePath>locks/custom.lock.json</NuGetLockFilePath></PropertyGroup></Project>`)
	protected := []string{
		filepath.Join(root, "sub", "App", "packages.lock.json"),     // exists
		filepath.Join(root, "sub", "App", "packages.App.lock.json"), // may be created by restore
		filepath.Join(root, "My Lib", "packages.My_Lib.lock.json"),
		filepath.Join(filepath.Dir(named), "locks", "custom.lock.json"),
		filepath.Join(root, "repo.sln"),
		filepath.Join(root, "sub", "Filter.slnf"),
		filepath.Join(root, "sub", "New.slnx"),
		filepath.Join(root, "global.json"),
		filepath.Join(parent, "global.json"),
		filepath.Join(root, "sub", "App", "global.json"),
	}
	for _, path := range protected[:1] {
		mustWriteFile(t, path, `{"version":1}`)
	}
	for _, path := range protected[4:] {
		mustWriteFile(t, path, "keep")
	}
	if err := os.MkdirAll(filepath.Join(filepath.Dir(named), "locks"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range protected {
		before, _ := os.ReadFile(path)
		code, _, stderr := runHermetic(t, "list", "--project", root, "--format", "json", "--output", path)
		after, _ := os.ReadFile(path)
		if code != ExitWrite || !strings.Contains(stderr, "overwrite a workspace input") || !bytes.Equal(before, after) {
			t.Errorf("--output %s: code=%d stderr=%s", path, code, stderr)
		}
	}
}

func TestCLINeverPrintsSourceCredentials(t *testing.T) {
	root := t.TempDir()
	writeCLIProject(t, root, "App", `<Project />`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="private" value="https://user:s3cr3t@feed.example.test/index.json"/></packageSources></configuration>`)
	service := func(_ context.Context, source nugetconfig.Source) (*feed.NugetService, error) {
		return nil, fmt.Errorf("Get %q: connection refused", source.URL)
	}
	for _, args := range [][]string{
		{"sources", "--project", root, "--format", "json"},
		{"sources", "--project", root, "--format", "table"},
		{"search", "Example", "--project", root, "--format", "json"},
	} {
		_, stdout, stderr := runCLIWith(t, &cliRuntime{newService: service}, args...)
		if strings.Contains(stdout+stderr, "s3cr3t") || !strings.Contains(stdout+stderr, "user:***@feed.example.test") {
			t.Fatalf("args=%v leaked or lost the URL:\nstdout=%s\nstderr=%s", args, stdout, stderr)
		}
	}
}

func TestUpdateAsksForExactPins(t *testing.T) {
	setup := func(t *testing.T) (string, string, string) {
		root := t.TempDir()
		pinned := writeCLIProject(t, root, "Pinned", `<Project><ItemGroup><PackageReference Include="Example" Version="[1.0.0]" /></ItemGroup></Project>`)
		useNuGetFeed(t, root, "Example")
		floating := writeCLIProject(t, root, "Floating", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
		return root, pinned, floating
	}
	t.Run("asks for pins", func(t *testing.T) {
		root, pinned, floating := setup(t)
		argv := []string{"update", "Example", "--all", "--version", "2.0.0", "--project", root, "--format", "json"}
		for _, dry := range []bool{false, true} {
			args, want := argv, ExitRefused
			if dry {
				args, want = append(slices.Clone(argv), "--dry-run"), ExitSuccess
			}
			code, stdout, stderr := runHermetic(t, args...)
			document := decodePlan(t, stdout)
			if code != want || len(document.AlsoUpdates) != 1 || document.AlsoUpdates[0].Path != pinned || !document.AlsoUpdates[0].Pinned || !strings.Contains(stderr, "--include-pinned") {
				t.Fatalf("dry run %v: code=%d document=%+v stderr=%s", dry, code, document, stderr)
			}
			if projectVersion(t, pinned) != "[1.0.0]" || projectVersion(t, floating) != "1.0.0" {
				t.Fatal("wrote before the answer")
			}
		}
		code, _, stderr := runHermetic(t, append(argv, "--include-pinned")...)
		if code != ExitSuccess || projectVersion(t, pinned) != "[2.0.0]" || projectVersion(t, floating) != "2.0.0" {
			t.Fatalf("code=%d pinned %s, floating %s: %s", code, projectVersion(t, pinned), projectVersion(t, floating), stderr)
		}
	})
	t.Run("explicit pin refused", func(t *testing.T) {
		root, pinned, _ := setup(t)
		code, _, stderr := runHermetic(t, "update", "Example", "--file", pinned, "--version", "2.0.0", "--project", root)
		if code != ExitRefused || !strings.Contains(stderr, "--include-pinned") {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
		code, _, stderr = runHermetic(t, "update", "Example", "--file", pinned, "--version", "2.0.0", "--project", root, "--include-pinned")
		// The editor keeps the pin's exact-version form.
		if data, _ := os.ReadFile(pinned); code != ExitSuccess || !strings.Contains(string(data), `Version="[2.0.0]"`) {
			t.Fatalf("code=%d stderr=%s project=%s", code, stderr, data)
		}
	})
	t.Run("bulk includes pins on request", func(t *testing.T) {
		root, pinned, _ := setup(t)
		code, _, stderr := runHermetic(t, "update", "Example", "--all", "--version", "2.0.0", "--project", root, "--include-pinned")
		if data, _ := os.ReadFile(pinned); code != ExitSuccess || !strings.Contains(string(data), `Version="[2.0.0]"`) {
			t.Fatalf("code=%d stderr=%s project=%s", code, stderr, data)
		}
	})
}

func TestAllScopeIgnoresUnrelatedProjects(t *testing.T) {
	root := t.TempDir()
	referencing := writeCLIProject(t, root, "App", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	writeCLIProject(t, root, "Unrelated", `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Other" Version="1.0.0" /></ItemGroup></Project>`)
	useNuGetFeed(t, root, "Example")
	for _, verb := range []string{"update", "remove"} {
		args := []string{verb, "Example", "--all", "--project", root, "--dry-run", "--format", "json"}
		if verb == "update" {
			args = append(args, "--version", "2.0.0")
		}
		code, stdout, stderr := runHermetic(t, args...)
		var document planDocument
		if err := json.Unmarshal([]byte(stdout), &document); err != nil || code != ExitSuccess {
			t.Fatalf("%s code=%d stdout=%s stderr=%s", verb, code, stdout, stderr)
		}
		if len(document.Changes) != 1 || document.Changes[0].Path != referencing {
			t.Fatalf("%s changes=%+v", verb, document.Changes)
		}
	}
}

func TestDryRunRestoreIsReportedAsSkipped(t *testing.T) {
	root := t.TempDir()
	project := writeCLIProject(t, root, "App", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	useNuGetFeed(t, root, "Example")
	code, stdout, _ := runHermetic(t, "update", "Example", "--file", project, "--version", "2.0.0", "--project", root, "--dry-run", "--restore", "--format", "json")
	if code != ExitSuccess || !strings.Contains(stdout, `"restore": "skipped-dry-run"`) || !strings.HasPrefix(stdout, "{\n  \"schemaVersion\": 1,") {
		t.Fatalf("code=%d stdout=%s", code, stdout)
	}
}

func TestRestoreContinuesPastFailures(t *testing.T) {
	root := t.TempDir()
	first := writeCLIProject(t, root, "A", `<Project />`)
	second := writeCLIProject(t, root, "B", `<Project />`)
	var restored []string
	runtime := &cliRuntime{runCommand: func(_ context.Context, _ string, args []string, _ io.Reader, _, _ io.Writer) error {
		restored = append(restored, args[1])
		if args[1] == first {
			return errors.New("feed unavailable")
		}
		return nil
	}}
	code, stdout, stderr := runCLIWith(t, runtime, "restore", "--all", "--project", root, "--format", "json")
	if code != ExitRestore || len(restored) != 2 || !strings.Contains(stderr, "feed unavailable") {
		t.Fatalf("code=%d restored=%v stderr=%s", code, restored, stderr)
	}
	var document restoreDocument
	if err := json.Unmarshal([]byte(stdout), &document); err != nil {
		t.Fatal(err)
	}
	if document.Status != "failed" || len(document.Projects) != 2 || document.Projects[0].Status != "failed" || document.Projects[0].Error == nil || document.Projects[1].Status != "succeeded" || document.Projects[1].ProjectPath != second {
		t.Fatalf("document=%+v", document)
	}
	code, stdout, _ = runCLIWith(t, &cliRuntime{runCommand: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error { return nil }}, "restore", "--all", "--project", root, "--format", "{{.project}} {{.status}}")
	if code != ExitSuccess || stdout != "A.csproj succeeded\nB.csproj succeeded\n" {
		t.Fatalf("code=%d stdout=%q", code, stdout)
	}
}

func TestPathsMatchAcrossListAndPlan(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeCLIProject(t, real, "App", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	useNuGetFeed(t, real, "Example")
	_, listOutput, _ := runHermetic(t, "list", "--project", alias, "--format", "{{.projectPath}}")
	_, planOutput, _ := runHermetic(t, "update", "Example", "--all", "--version", "2.0.0", "--project", alias, "--dry-run", "--format", "{{.path}}")
	want := filepath.Join(alias, "App", "App.csproj") + "\n"
	if listOutput != want || planOutput != want {
		t.Fatalf("list=%q plan=%q want=%q", listOutput, planOutput, want)
	}
}

func TestTimeoutFlagValidation(t *testing.T) {
	code, _, stderr := runHermetic(t, "list", "--timeout", "soon")
	if code != ExitUsage || !strings.Contains(stderr, "invalid --timeout") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	spec := lookupCLIVerb("search")
	inv, err := (&cliRuntime{stdout: io.Discard}).prepareInvocation(spec, []string{"x"})
	if err != nil || inv.timeout != 30*time.Second {
		t.Fatalf("search default timeout=%v err=%v", inv.timeout, err)
	}
}

func TestConfigShowUsesSharedRenderer(t *testing.T) {
	path := useSettingsFile(t, "theme = \"nord\"\n")
	code, stdout, _ := runHermetic(t, "config", "show", "--format", "{{.key}}={{.value}}")
	if code != ExitSuccess || !strings.HasPrefix(stdout, "theme=nord\n") || !strings.Contains(stdout, "mouse=true\n") {
		t.Fatalf("template code=%d stdout=%q", code, stdout)
	}
	code, stdout, _ = runHermetic(t, "config", "show", "--format", "tsv", "--no-headers")
	if code != ExitSuccess || strings.Contains(stdout, "KEY") || !strings.HasPrefix(stdout, "theme\tnord\tfile\tauto\t") {
		t.Fatalf("tsv code=%d stdout=%q", code, stdout)
	}
	code, _, stderr := runHermetic(t, "config", "show", "--format", "{{.nope}}")
	if code != ExitUsage || !strings.Contains(stderr, `unknown field "nope"`) {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	// --output may not replace the settings file; the JSON error goes to stdout.
	before, _ := os.ReadFile(path)
	code, stdout, stderr = runHermetic(t, "config", "show", "--format", "json", "--output", path)
	after, _ := os.ReadFile(path)
	if code != ExitWrite || !strings.Contains(stderr, "overwrite a workspace input") || !bytes.Equal(before, after) || !strings.Contains(stdout, `"status": "failed"`) {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

func TestConfigCompletionOffersKeysAfterKeySubcommands(t *testing.T) {
	bash, _ := completionScript("bash")
	if !strings.Contains(bash, `1) case "$last" in get|set|unset) COMPREPLY=($(compgen -W "theme sort mouse`) {
		t.Fatalf("bash completion does not limit keys to get, set, and unset:\n%s", bash)
	}
	zsh, _ := completionScript("zsh")
	if !strings.Contains(zsh, `'2::key:{[[ ${words[2]} == (get|set|unset) ]] && compadd -- theme`) {
		t.Fatal("zsh completion does not offer keys after get, set, and unset")
	}
	fish, _ := completionScript("fish")
	if !strings.Contains(fish, `-n '__fish_seen_subcommand_from config; and __fish_seen_subcommand_from get set unset' -a 'theme`) {
		t.Fatal("fish completion does not offer keys after get, set, and unset")
	}
}
