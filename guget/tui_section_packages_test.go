package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui/style"
	ansi "github.com/nulifyer/guget/internal/ui/text"
)

func TestDivergedPackageVersionsHaveAColumnGutter(t *testing.T) {
	m, _, _ := newActionTestAppFiles(t, map[string]string{
		"One/One.csproj": netProject("Polly", "8.0.0"),
		"Two/Two.csproj": netProject("Polly", "8.5.28"),
	}, []goldenFeedPackage{testFeedPackage("Polly", "8.0.0", "8.5.28", "9.0.0")})
	m.projects.cursor = 0
	m.rebuildPackageRows()
	m.selectPackageByName("Polly")
	row := selectedRow(m)
	columns := m.packageColumns(80)
	line := ansi.Strip(renderCurrentVersion(row, columns.currentW) + renderAvailableVersion(row))
	if strings.Contains(line, "8.0.0–8.0.0") {
		t.Fatalf("diverged version repeats its lower bound: %q", line)
	}
	if !strings.Contains(line, "8.0.0–8.5.28   9.0.0") {
		t.Fatalf("version columns lack the three-cell gutter: %q", line)
	}
}

func TestNarrowPackageColumnsBudgetDivergentAndPreviewVersions(t *testing.T) {
	m, _, _ := newActionTestAppFiles(t, map[string]string{
		"One/One.csproj": netProject("Newtonsoft.Json", "12.0.3", "Microsoft.Extensions.Logging.Abstractions", "9.0.0-rtm.24516.5"),
		"Two/Two.csproj": netProject("Newtonsoft.Json", "13.0.4"),
	}, []goldenFeedPackage{
		testFeedPackage("Newtonsoft.Json", "12.0.3", "13.0.4"),
		testFeedPackage("Microsoft.Extensions.Logging.Abstractions", "9.0.0-rtm.24516.5"),
	})
	m.projects.cursor = 0
	m.rebuildPackageRows()
	for _, w := range []int{40, 50, 70, 100} {
		columns := m.packageColumns(w)
		used := 4 + columns.nameW + columns.currentW
		if columns.showAvail {
			used += columns.availableW
		}
		if columns.showSource {
			used += columns.sourceW
		}
		if used > columns.innerW {
			t.Fatalf("width %d allocates %d cells inside %d", w, used, columns.innerW)
		}
		if columns.hideCurrent {
			if !columns.showAvail {
				t.Fatalf("width %d drops Requested without keeping Available", w)
			}
			continue
		}
		for _, row := range m.packages.rows {
			rendered := ansi.Strip(renderCurrentVersion(row, columns.currentW))
			if len(currentVersionText(row)) >= columns.currentW && !strings.Contains(rendered, "...") {
				t.Fatalf("width %d silently clips version: %q", w, rendered)
			}
			if style.Width(rendered) > columns.currentW {
				t.Fatalf("version exceeds its allocation: %q", rendered)
			}
		}
	}
}

// One precedence for every ecosystem: a deprecated row with an update shows
// the update glyph, and the tallies still count it as deprecated.
func TestDeprecatedRowWithAnUpdateShowsTheUpdateAndCountsAsDeprecated(t *testing.T) {
	initTheme("auto-dark", false)
	old := testFeedPackage("Old", "1.0.0", "2.0.0")
	old.versions[0].deprecation = "legacy"
	vuln := testFeedPackage("Vuln", "1.0.0", "2.0.0")
	vuln.versions[0].vulnerable = 3
	m, _, _ := newActionTestAppFeed(t, netProject("Old", "1.0.0", "Vuln", "1.0.0"), []goldenFeedPackage{old, vuln})
	if got := m.rowByName("Old").statusIcon(); got != "↑" {
		t.Errorf("deprecated with an update: %q, want ↑", got)
	}
	if got := m.rowByName("Vuln").statusIcon(); got != "▲" {
		t.Errorf("vulnerable with an update: %q, want ▲", got)
	}
	if got := ansi.Strip(sectionTallies(m.packages.rows)); got != "▲1 ~1 ↑1" {
		t.Errorf("tallies %q, want ▲1 ~1 ↑1", got)
	}
	if m.packages.rows[0].name != "Vuln" {
		t.Errorf("status sort put %s first, want the vulnerable row", m.packages.rows[0].name)
	}
}
