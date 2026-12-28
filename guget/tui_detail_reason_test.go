package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// detailOf is the detail panel of a project's first dependency, with its
// runs of blanks collapsed.
func detailOf(t *testing.T, p *ecoProject, width int) string {
	t.Helper()
	m := detailTestApp(t)
	m.eco.projects = []*ecoProject{p}
	m.detail.vp.SetWidth(width)
	row := m.ecoRows([]*ecoProject{p}, false)[0]
	return strings.Join(strings.Fields(text.Strip(m.renderDetail(row))), " ")
}

// A newer version the adapter keeps from u, such as another build
// flavour, has the adapter's reason; so has the latest stable version when the platforms
// cannot use it.
func TestDetailGivesTheAdapterReason(t *testing.T) {
	project := func(spec string, versions ...ecosystem.PublishedVersion) *ecoProject {
		return &ecoProject{
			project: ecosystem.Project{Ecosystem: ecosystem.Maven, Name: "app", Manifest: "/w/app/pom.xml", Platforms: []string{"11"},
				Dependencies: []ecosystem.Dependency{{Name: "com.example:lib", Spec: spec, EffectiveSpec: spec, Resolved: spec, VersionOwner: "/w/app/pom.xml",
					Source: "https://repo1.maven.org/maven2/", Edit: ecosystem.EditSupport{Supported: true}}}},
			adapter:     maven.New(maven.Options{}),
			assessments: []ecosystem.Assessment{{Advisories: []ecosystem.Advisory{}, Versions: versions}},
		}
	}
	got := detailOf(t, project("33.3.0-android",
		ecosystem.PublishedVersion{Version: "33.4.0-jre", Unlisted: true, Reason: "33.4.0-jre is not the android build this project uses."},
		ecosystem.PublishedVersion{Version: "33.3.0-android"}), 60)
	if !strings.Contains(got, "⇑ 33.4.0-jre is not the android build this project uses") {
		t.Errorf("withheld:\n%s", got)
	}

	got = detailOf(t, project("2.0.0",
		ecosystem.PublishedVersion{Version: "3.0.0", Compat: ecosystem.Incompatible, Reason: "3.0.0 needs Java 17, but this project builds for Java 11."},
		ecosystem.PublishedVersion{Version: "2.1.0", Compat: ecosystem.Compatible},
		ecosystem.PublishedVersion{Version: "2.0.0"}), 60)
	for _, want := range []string{"u 2.1.0 minor", "v 3.0.0 major ! not java 11", "! 3.0.0 needs Java 17, but this project builds for Java 11", "pom.xml 2.0.0 → 2.1.0"} {
		if !strings.Contains(got, want) {
			t.Errorf("detail lacks %q:\n%s", want, got)
		}
	}
}

// Without an adapter reason, a version the project's platform cannot use
// names the platform as the JSON's platform field does: "python >=3.8",
// not the bare ">=3.8".
func TestDetailNamesThePlatform(t *testing.T) {
	for _, tc := range []struct {
		eco       ecosystem.ID
		adapter   ecosystem.Adapter
		platforms []string
		old, new  string
		want      string
	}{
		{ecosystem.PyPI, pypi.New(pypi.Options{}), []string{">=3.8"}, "1.24.0", "2.5.5", "v 2.5.5 major ! not python >=3.8"},
		{ecosystem.Go, gomod.New(gomod.Options{}), []string{"go 1.20"}, "v1.24.0", "v1.25.5", "v v1.25.5 minor ! not go 1.20"},
	} {
		got := detailOf(t, &ecoProject{
			project: ecosystem.Project{Ecosystem: tc.eco, Name: "app", Manifest: "/w/app/manifest", Platforms: tc.platforms,
				Dependencies: []ecosystem.Dependency{{Name: "example.com/lib", Spec: tc.old, EffectiveSpec: tc.old, Resolved: tc.old, VersionOwner: "/w/app/manifest",
					Source: "https://registry.example", Edit: ecosystem.EditSupport{Supported: true}}}},
			adapter: tc.adapter,
			assessments: []ecosystem.Assessment{{Advisories: []ecosystem.Advisory{}, Versions: []ecosystem.PublishedVersion{
				{Version: tc.new, Compat: ecosystem.Incompatible}, {Version: tc.old, Compat: ecosystem.Compatible}}}},
		}, 60)
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s lacks %q:\n%s", tc.eco, tc.want, got)
		}
	}
}

// vulnerableProject declares lib with an update to 2.0.0 and advisories.
func vulnerableProject(advisories ...ecosystem.Advisory) *ecoProject {
	return &ecoProject{
		project: ecosystem.Project{Ecosystem: ecosystem.NPM, Name: "web", Manifest: "/w/web/package.json", Lockfile: "/w/web/package-lock.json", Tool: "npm",
			Dependencies: []ecosystem.Dependency{{Name: "lib", Spec: "~1.0.0", EffectiveSpec: "~1.0.0", Resolved: "1.0.0", Held: true, VersionOwner: "/w/web/package.json",
				Source: "https://registry.npmjs.org", Edit: ecosystem.EditSupport{Supported: true}}}},
		adapter: npm.New(npm.Options{}),
		assessments: []ecosystem.Assessment{{Advisories: advisories, Versions: []ecosystem.PublishedVersion{
			{Version: "2.0.0"}, {Version: "1.4.0"}, {Version: "1.3.0"}, {Version: "1.0.5"}, {Version: "1.0.0"}}}},
	}
}

// Each key's row says how many of the vulnerabilities its version fixes,
// and v points to the lowest version that fixes them all. They are listed
// by severity, with the version that fixes each.
func TestDetailCountsTheVulnerabilitiesEachKeyFixes(t *testing.T) {
	got := detailOf(t, vulnerableProject(
		ecosystem.Advisory{ID: "GHSA-low", Severity: "low", Range: "<1.0.4", Fixed: "1.0.4"},
		ecosystem.Advisory{ID: "GHSA-high", Severity: "high", Range: "<1.3.0", Fixed: "1.3.0", Title: "Reads any file"},
	), 60)
	for _, want := range []string{
		"web pinned",
		"u 1.0.5 patch fixes 1/2 v 2.0.0 major fixes 2/2 past pin v 1.3.0 minor fixes 2/2 lowest",
		"package.json ~1.0.0 → ~1.0.5 package-lock.json 1.0.0 then",
		"▲ 1 high 1 low fixed in high GHSA-high",
		"Reads any file 1.3.0 low GHSA-low",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("detail lacks %q:\n%s", want, got)
		}
	}

	// Without a known fix no version counts, and v has nothing to offer.
	got = detailOf(t, vulnerableProject(ecosystem.Advisory{ID: "GHSA-open", Severity: "high"}), 60)
	if !strings.Contains(got, "v 2.0.0 major fixes 0/1") || strings.Contains(got, "lowest") {
		t.Errorf("an advisory without a fix:\n%s", got)
	}
}

// Nothing the panel draws is wider than the panel, and the versions and
// fix counts stay at every width.
func TestDetailFitsEveryWidth(t *testing.T) {
	m := detailTestApp(t)
	p := vulnerableProject(
		ecosystem.Advisory{ID: "GHSA-9cwx-2883-4wfx", URL: "https://example.test/GHSA-9cwx-2883-4wfx", Severity: "moderate", Range: "<1.0.4", Fixed: "1.0.4", Title: strings.Repeat("long title ", 12)},
		ecosystem.Advisory{Severity: "high", Title: strings.Repeat("no id but a title ", 6)},
	)
	p.assessments[0].Deprecated = strings.Repeat("This package is no longer maintained. ", 16) + "; use other-lib instead"
	m.eco.projects = []*ecoProject{p}
	row := m.ecoRows([]*ecoProject{p}, false)[0]
	for width := 10; width <= 130; width++ {
		m.detail.vp.SetWidth(width)
		got := m.renderDetail(row)
		for _, line := range strings.Split(got, "\n") {
			if w := text.StringWidth(line); w > width {
				t.Fatalf("width %d: a row of %d cells: %q", width, w, text.Strip(line))
			}
		}
		if width < 28 {
			continue
		}
		flat := strings.Join(strings.Fields(text.Strip(got)), " ")
		for _, want := range []string{"1.0.5 patch fixes 1/2", "2.0.0 major fixes 1/2", "…"} {
			if !strings.Contains(flat, want) {
				t.Fatalf("width %d lacks %q:\n%s", width, want, text.Strip(got))
			}
		}
	}
	m.detail.vp.SetWidth(46)
	if got := text.Strip(m.renderDetail(row)); !strings.Contains(got, "  use other-lib instead") || strings.Count(got, "no longer maintained") > 3 {
		t.Errorf("a long deprecation:\n%s", got)
	}
}

// The head has the whole name, broken at its separators when it is long,
// and the source beside it or on a row of its own.
func TestDetailHeadKeepsTheWholeName(t *testing.T) {
	m := detailTestApp(t)
	p := vulnerableProject()
	p.project.Dependencies[0].Name = "Acme.Platform.Observability.OpenTelemetry.Instrumentation"
	row := m.ecoRows([]*ecoProject{p}, false)[0]
	head := strings.Split(text.Strip(strings.Join(detailHead(row.eco, 30), "\n")), "\n")
	if want := []string{"Acme.Platform.Observability.", "OpenTelemetry.Instrumentation"}; strings.Join(head, "|") != strings.Join(want, "|") {
		t.Errorf("head %q, want %q", head, want)
	}
	if where := text.Strip(strings.Join(m.detailWhere(row.eco, 30), "\n")); !strings.Contains(where, "npmjs") {
		t.Errorf("the source is nowhere: %q", where)
	}
	p.project.Dependencies[0].Name = "lib"
	row = m.ecoRows([]*ecoProject{p}, false)[0]
	if head := text.Strip(strings.Join(detailHead(row.eco, 30), "\n")); !strings.HasPrefix(head, "lib") || !strings.HasSuffix(head, " npmjs") {
		t.Errorf("head %q", head)
	}
	if where := text.Strip(strings.Join(m.detailWhere(row.eco, 30), "\n")); strings.Contains(where, "npmjs") {
		t.Errorf("the source is there twice: %q", where)
	}
}

// A description is its first paragraph, at most three lines: some go on
// to list every type in the package.
func TestDetailCutsTheDescription(t *testing.T) {
	listed := "Logging abstractions.\r\n\r\nCommonly Used Types:\r\nAcme.Logging.ILogger"
	if got := text.Strip(strings.Join(detailDescription(listed, 40), "\n")); got != "Logging abstractions." {
		t.Errorf("description with a list: %q", got)
	}
	long := detailDescription(strings.Repeat("many words ", 40), 40)
	if last := text.Strip(long[len(long)-1]); len(long) != maxDescriptionLines || !strings.HasSuffix(last, "…") {
		t.Errorf("long description: %d lines, last %q", len(long), last)
	}
}

// What a wide terminal adds goes mostly to the package list, whose names
// are cut first.
func TestWideTerminalWidensTheListFirst(t *testing.T) {
	m := detailTestApp(t)
	last := 0
	for _, width := range []int{140, 160, 200, 224} {
		m.ctx.Width = width
		_, mid, right := m.panelWidths()
		if mid < last || right > maxDetailBaseWidth {
			t.Errorf("width %d: list %d, detail %d", width, mid, right)
		}
		last = mid
	}
	if last < 130 {
		t.Errorf("the list has %d columns of 224", last)
	}
}
