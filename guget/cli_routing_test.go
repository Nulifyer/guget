package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestRouteCLIArgs(t *testing.T) {
	for _, test := range []struct {
		args []string
		want []string
		ok   bool
	}{
		{args: []string{"list"}, want: []string{"list"}, ok: true},
		{args: []string{"--project", ".", "list"}, want: []string{"list", "--project", "."}, ok: true},
		{args: []string{"--project=.", "list", "--format", "json"}, want: []string{"list", "--project=.", "--format", "json"}, ok: true},
		{args: []string{"--no-color", "sources"}, want: []string{"sources", "--no-color"}, ok: true},
		{args: []string{"--include-ignored", "--project", "src", "show", "X"}, want: []string{"show", "--include-ignored", "--project", "src", "X"}, ok: true},
		{args: []string{"--project", "list"}, ok: false},
		{args: []string{"--no-color"}, ok: false},
		{args: []string{"./src"}, ok: false},
		{args: []string{"--theme", "dark"}, ok: false},
		{args: []string{"-p", ".", "list"}, ok: false},
	} {
		got, ok := routeCLIArgs(test.args)
		if ok != test.ok || ok && strings.Join(got, "\x00") != strings.Join(test.want, "\x00") {
			t.Errorf("route(%q) = %q, %v; want %q, %v", test.args, got, ok, test.want, test.ok)
		}
	}
}

func TestTUIHelpIsDeterministicAndNamesCommands(t *testing.T) {
	capture := func() string {
		t.Helper()
		resetCLIParserForTest(t)
		registerCLIFlags(effectiveSettings())
		oldEpilogue := usageEpilogue
		usageEpilogue = tuiUsageEpilogue
		t.Cleanup(func() { usageEpilogue = oldEpilogue })
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		oldStdout := os.Stdout
		os.Stdout = writer
		PrintUsage()
		os.Stdout = oldStdout
		writer.Close()
		data, _ := io.ReadAll(reader)
		return string(data)
	}
	first := capture()
	for i := 0; i < 5; i++ {
		if again := capture(); again != first {
			t.Fatalf("TUI help changed between runs:\n%s\n---\n%s", first, again)
		}
	}
	if !strings.Contains(first, "Commands:\n  list, show") || strings.Index(first, "include-ignored") > strings.Index(first, "no-color") {
		t.Fatalf("help=%s", first)
	}
}

// Every alias routes like the verb it stands for, before or after global
// flags, and none is a verb of its own.
func TestCLIAliasesRouteToTheirVerbs(t *testing.T) {
	want := map[string]string{
		"ls": "list", "outdated": "list --outdated", "audit": "list --vulnerable --include-transitive", "info": "show",
		"upgrade": "update", "uninstall": "remove", "rm": "remove", "install": "restore",
	}
	if len(cliAliases) != len(want) {
		t.Fatalf("aliases = %+v; update this test with the registry", cliAliases)
	}
	for _, alias := range cliAliases {
		if lookupCLIVerb(alias.Name) != nil {
			t.Errorf("%s is both a verb and an alias", alias.Name)
		}
		if lookupCLIVerb(alias.Verb) == nil {
			t.Errorf("alias %s names no verb %s", alias.Name, alias.Verb)
		}
		routed, ok := routeCLIArgs([]string{"--project", ".", alias.Name, "X"})
		if !ok || strings.Join(routed, " ") != alias.Name+" --project . X" {
			t.Errorf("route %s = %q, %v", alias.Name, routed, ok)
		}
		resolved, got := resolveCLIAlias(routed)
		if got == nil || strings.Join(resolved, " ") != want[alias.Name]+" --project . X" {
			t.Errorf("resolve %s = %q", alias.Name, resolved)
		}
		if !strings.Contains(strings.Join(strings.Fields(cliUsage()), " "), " "+alias.Name+" "+want[alias.Name]+" ") {
			t.Errorf("guget help does not list alias %s", alias.Name)
		}
		if !strings.Contains(verbHelp(lookupCLIVerb(alias.Verb)), alias.Name) {
			t.Errorf("%s help does not list alias %s", alias.Verb, alias.Name)
		}
	}
	if args, alias := resolveCLIAlias([]string{"list", "--outdated"}); alias != nil || strings.Join(args, " ") != "list --outdated" {
		t.Fatalf("a verb resolved as an alias: %q", args)
	}
}

// An alias prints its verb's help and runs its verb.
func TestCLIAliasesDispatchAsTheirVerbs(t *testing.T) {
	for _, alias := range cliAliases {
		for _, args := range [][]string{{alias.Name, "--help"}, {"help", alias.Name}} {
			code, stdout, stderr := runHermetic(t, args...)
			if code != ExitSuccess || stderr != "" || !strings.HasPrefix(stdout, "Usage: guget "+alias.Verb) {
				t.Fatalf("%v: code=%d stdout=%.80q stderr=%q", args, code, stdout, stderr)
			}
		}
	}
	root := t.TempDir()
	writeCLIProject(t, root, "App", `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
	for _, pair := range [][2][]string{
		{{"ls"}, {"list"}},
		{{"info", "Example"}, {"show", "Example"}},
	} {
		aliasCode, aliasOut, _ := runHermetic(t, append(pair[0], "--project", root, "--format", "{{.project}} {{.package}}")...)
		verbCode, verbOut, _ := runHermetic(t, append(pair[1], "--project", root, "--format", "{{.project}} {{.package}}")...)
		if aliasCode != verbCode || aliasOut != verbOut || aliasOut == "" {
			t.Errorf("%v = %d %q; %v = %d %q", pair[0], aliasCode, aliasOut, pair[1], verbCode, verbOut)
		}
	}
	// outdated and audit carry their filter: outdated lists the projects
	// behind (an exact pin too), audit nothing (the feed has no advisories).
	feedRoot, _ := latestWorkspace(t)
	for name, want := range map[string]string{"outdated": "Behind.csproj Example\nPinned.csproj Example\n", "audit": ""} {
		code, stdout, stderr := runHermetic(t, name, "--project", feedRoot, "--format", "{{.project}} {{.package}}")
		if stdout != want || code != ExitPartial && code != ExitSuccess {
			t.Errorf("%s: code=%d stdout=%q stderr=%s", name, code, stdout, stderr)
		}
	}
	// install is restore: a package argument is a usage error that says
	// how to add one.
	code, _, stderr := runHermetic(t, "install", "left-pad", "--project", root)
	if code != ExitUsage || !strings.Contains(stderr, "guget restore") || !strings.Contains(stderr, "guget add PACKAGE") {
		t.Fatalf("install PACKAGE: code=%d stderr=%s", code, stderr)
	}
	code, _, stderr = runHermetic(t, "upgrade", "Example", "--all", "--version", "2.0.0", "--update-target", "stable", "--project", root)
	if code != ExitUsage || !strings.Contains(stderr, "guget update:") {
		t.Fatalf("upgrade validates as update: code=%d stderr=%s", code, stderr)
	}
}

// The TUI footers name actions with the registry's labels.
func TestTUIFooterLabelsComeFromTheRegistry(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	for _, focus := range []focusPanel{focusProjects, focusPackages, focusDetail} {
		for _, key := range m.panelFooterKeys(focus) {
			for _, action := range tuiActions {
				// r/R's label says what the selection restores.
				if key.k == action.Keys && key.k != "r/R" && key.v != action.Label {
					t.Errorf("footer %s = %q, registry says %q", key.k, key.v, action.Label)
				}
			}
		}
	}
	if got := tuiActionKey("u/U"); got.v != "update/all" {
		t.Fatalf("u/U label = %q", got.v)
	}
	if got := tuiActionKey("a/A"); got.v != "stable/all" {
		t.Fatalf("a/A label = %q", got.v)
	}
}
