package main

import (
	"context"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// resolvedAdapter answers from the version it is asked about, as a registry
// does: every version below 4.13.0 has one advisory, and 4.13.23 is the
// newest version.
type resolvedAdapter struct {
	versioningAdapter
	asked [][]string // the resolved versions of each Assess call
}

func (a *resolvedAdapter) ID() ecosystem.ID                       { return ecosystem.NPM }
func (a *resolvedAdapter) PackageURL(ecosystem.Dependency) string { return "" }

func (a *resolvedAdapter) Assess(_ context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	var asked []string
	out := make([][]ecosystem.Assessment, len(projects))
	for i, project := range projects {
		for _, dep := range project.Dependencies {
			asked = append(asked, dep.Name+"@"+dep.Resolved)
			assessment := ecosystem.Assessment{Versions: npmVersions("4.13.23")}
			if ecosystem.Newer(a.v, "4.13.0", dep.Resolved) {
				assessment.Advisories = []ecosystem.Advisory{{Title: "bypass in " + dep.Resolved, Severity: "high", Fixed: "4.13.0"}}
			}
			out[i] = append(out[i], assessment)
		}
	}
	a.asked = append(a.asked, asked)
	ecosystem.EmitAll(out, emit)
}

func behindDependency(name, spec, resolved string) ecosystem.Dependency {
	return ecosystem.Dependency{Name: name, Spec: spec, EffectiveSpec: spec, Resolved: resolved, Source: "https://registry.npmjs.org/", Edit: ecosystem.EditSupport{Supported: true}}
}

// assessedProject is a project with a lockfile, assessed as the TUI and
// the CLI assess it.
func assessedProject(t *testing.T, deps ...ecosystem.Dependency) (*ecoProject, *resolvedAdapter) {
	t.Helper()
	adapter := &resolvedAdapter{versioningAdapter: versioningAdapter{v: npm.Versioning{}}}
	p := &ecoProject{adapter: adapter, project: ecosystem.Project{
		Ecosystem: ecosystem.NPM, Name: "edge-api", Tool: "bun", Manifest: "/w/package.json", Lockfile: "/w/bun.lock", Dependencies: deps,
	}}
	assessments, installed := assessRequested(context.Background(), adapter, []ecosystem.Project{p.project})
	p.assessments = assessments[0]
	if installed != nil {
		p.installedAdvisories = installed[0]
	}
	return p, adapter
}

// After u the manifest asks for a version the lockfile does not have yet.
// The row describes the requested version, as a NuGet row does before
// restore: it is not vulnerable for the version the update left, it carries
// the lock tag until r runs, and it sorts with the rows that are current.
// An edit made outside guget leaves the same state and gets the same row.
func TestRowFollowsTheManifestWhileTheLockfileIsBehind(t *testing.T) {
	p, adapter := assessedProject(t,
		behindDependency("hono", "^4.13.23", "4.0.5"), // updated; bun.lock is behind
		behindDependency("zod", "^4.0.5", "4.0.5"),    // not updated, and vulnerable
	)
	if want := []string{"hono@4.13.23", "zod@4.0.5"}; strings.Join(adapter.asked[0], " ") != strings.Join(want, " ") {
		t.Fatalf("assessed %v, want %v", adapter.asked[0], want)
	}
	if want := "hono@4.0.5"; len(adapter.asked) != 2 || strings.Join(adapter.asked[1], " ") != want {
		t.Fatalf("installed versions asked about: %v, want one call for %s", adapter.asked[1:], want)
	}

	hono, zod := newEcoPackageRow(p, 0), newEcoPackageRow(p, 1)
	if hono.eco.Vulnerable() || hono.statusIcon() != "✓" {
		t.Errorf("hono: vulnerable %v, icon %q; want the requested version's ✓", hono.eco.Vulnerable(), hono.statusIcon())
	}
	if got := text.Strip(renderPackageName(hono, 30, false)); strings.TrimSpace(got) != "hono "+lockBehindTag {
		t.Errorf("hono's Package cell is %q, want the %s tag", got, lockBehindTag)
	}
	if got := currentVersionText(hono); got != "^4.13.23" {
		t.Errorf("hono's Requested cell is %q: the tag must not widen a version column", got)
	}
	if len(hono.eco.InstalledAdvisories) != 1 {
		t.Errorf("the installed 4.0.5's advisories were dropped: %v", hono.eco.InstalledAdvisories)
	}
	if !zod.eco.Vulnerable() || zod.statusIcon() != "▲" {
		t.Errorf("zod, which was not updated, lost its ▲: %q", zod.statusIcon())
	}
	if got := text.Strip(renderPackageName(zod, 30, false)); strings.Contains(got, lockBehindTag) {
		t.Errorf("zod has the tag without a lockfile behind: %q", got)
	}
	if hono.model().Rank() <= zod.model().Rank() {
		t.Errorf("hono (rank %d) sorts with the vulnerable rows, before zod (rank %d)", hono.model().Rank(), zod.model().Rank())
	}

	m, _ := newMixedEcosystemApp(t)
	m.ctx.Width, m.ctx.Height = 140, 40
	m.relayout()
	detail := strings.Join(strings.Fields(text.Strip(m.renderEcoDetail(hono))), " ")
	for _, want := range []string{
		"Lockfile behind",
		"bun.lock still has 4.0.5, older than the requested ^4.13.23.",
		"Installed 4.0.5 has 1 known vulnerability until the lockfile is updated.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "Vulnerabilities in") {
		t.Errorf("detail lists the installed version's advisories as the package's status:\n%s", detail)
	}

	// r updates the lockfile: the tag and the notice go.
	p, adapter = assessedProject(t, behindDependency("hono", "^4.13.23", "4.13.23"))
	if len(adapter.asked) != 1 {
		t.Errorf("a current lockfile was asked about twice: %v", adapter.asked)
	}
	hono = newEcoPackageRow(p, 0)
	if cell := text.Strip(renderPackageName(hono, 30, false)); strings.Contains(cell, lockBehindTag) || hono.statusIcon() != "✓" || hono.eco.InstalledAdvisories != nil {
		t.Errorf("after the lockfile update: cell %q, icon %q, installed advisories %v", cell, hono.statusIcon(), hono.eco.InstalledAdvisories)
	}
	if detail := text.Strip(m.renderEcoDetail(hono)); strings.Contains(detail, "Lockfile behind") {
		t.Errorf("the notice outlived the lockfile update:\n%s", detail)
	}
}

// A requested version that is itself vulnerable keeps its ▲, with the tag.
func TestBehindRowKeepsTheRequestedVersionsAdvisories(t *testing.T) {
	p, _ := assessedProject(t, behindDependency("hono", "^4.5.0", "4.0.5"))
	hono := newEcoPackageRow(p, 0)
	if !hono.eco.Vulnerable() || hono.statusIcon() != "▲" {
		t.Fatalf("4.5.0 is vulnerable; icon %q", hono.statusIcon())
	}
	if cell := text.Strip(renderPackageName(hono, 30, false)); !strings.Contains(cell, lockBehindTag) {
		t.Errorf("cell %q lacks the %s tag", cell, lockBehindTag)
	}
	m, _ := newMixedEcosystemApp(t)
	m.ctx.Width, m.ctx.Height = 140, 40
	m.relayout()
	if detail := text.Strip(m.renderEcoDetail(hono)); !strings.Contains(detail, "Vulnerabilities in 4.5.0") {
		t.Errorf("the list is not headed by the version it describes:\n%s", detail)
	}
}

// list, show, and update read the same assessment as the TUI's rows.
func TestCLIRowFollowsTheManifestWhileTheLockfileIsBehind(t *testing.T) {
	adapter := &resolvedAdapter{versioningAdapter: versioningAdapter{v: npm.Versioning{}}}
	p := &ecoProject{adapter: adapter, project: ecosystem.Project{
		Ecosystem: ecosystem.NPM, Name: "edge-api", Tool: "bun", Manifest: "/w/package.json", Lockfile: "/w/bun.lock",
		Dependencies: []ecosystem.Dependency{
			behindDependency("hono", "^4.13.23", "4.0.5"),
			behindDependency("zod", "^4.0.5", "4.0.5"),
		},
	}}
	assessCLIEcoProjects(context.Background(), []*ecoProject{p}, nil)
	hono, zod := ecoListRow(p, 0, true), ecoListRow(p, 1, true)
	if !hono.LockfileBehind || hono.Vulnerable == nil || *hono.Vulnerable || len(hono.Advisories) != 0 {
		t.Errorf("hono: lockfileBehind %v, vulnerable %v, advisories %v", hono.LockfileBehind, hono.Vulnerable, hono.Advisories)
	}
	if hono.UpdateTarget != nil {
		t.Errorf("hono is offered %q although the manifest already asks for it", *hono.UpdateTarget)
	}
	if hono.ResolvedVersion == nil || *hono.ResolvedVersion != "4.0.5" {
		t.Errorf("resolvedVersion must stay the lockfile's: %v", hono.ResolvedVersion)
	}
	if zod.LockfileBehind || zod.Vulnerable == nil || !*zod.Vulnerable {
		t.Errorf("zod: lockfileBehind %v, vulnerable %v", zod.LockfileBehind, zod.Vulnerable)
	}
	// Without an assessment the flag still says what the files say.
	if row := ecoListRow(p, 0, false); !row.LockfileBehind {
		t.Errorf("lockfileBehind needs no registry, but is false without --metadata")
	}
}
