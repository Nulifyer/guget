package main

import (
	"strings"
	"testing"

	text "github.com/nulifyer/guget/internal/ui/text"
)

// A reference on a preview that is newer than every listed stable version:
// neither the list nor the detail panel presents the older stable as an
// update, under any update-target policy.
func TestPreviewReferenceIsNotOfferedAnOlderStable(t *testing.T) {
	initTheme("auto-dark", false)
	for _, policy := range []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetStable, UpdateTargetCompatible} {
		t.Run(string(policy), func(t *testing.T) {
			m, _, _ := newActionTestAppFeed(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="11.0.0-preview.6"/></ItemGroup></Project>`, []goldenFeedPackage{
				{id: "A", versions: []goldenFeedVersion{{version: "10.6.0"}, {version: "10.7.0"}, {version: "11.0.0-preview.6"}}},
			})
			for _, p := range m.eco.projects {
				p.updateTarget = policy
			}
			m.rebuildPackageRows()
			m.selectPackageByName("A")
			row := selectedRow(m)
			if row.eco.Update != "" || row.eco.Stable != "" || row.statusIcon() != "✓" {
				t.Fatalf("update %q stable %q icon %s", row.eco.Update, row.eco.Stable, row.statusIcon())
			}
			if got := availableVersionText(row); strings.Contains(got, "10.") {
				t.Fatalf("Available = %q", got)
			}
			if len(row.eco.Blockers) != 0 {
				t.Fatalf("blockers of a version that is not an update: %v", row.eco.Blockers)
			}
			detail := text.Strip(m.renderEcoDetail(row))
			if strings.Contains(detail, "Newer version not offered") || strings.Contains(detail, "Press u") {
				t.Fatalf("detail offers an older version:\n%s", detail)
			}
		})
	}
}
