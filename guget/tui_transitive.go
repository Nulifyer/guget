package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/remediation"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// ecoTransitivePlanLimit is how many vulnerable transitive packages T plans
// fixes for; the rest are counted.
const ecoTransitivePlanLimit = 20

// ecoTransitiveFinding is one vulnerable transitive package and its fix
// plan.
type ecoTransitiveFinding struct {
	name, version string
	node          int
	severity      string
	advisories    int
	paths         []string
	steps         []remediation.Step
	notes         []string
}

// ecoTransitiveReport is T's assessment of a project's transitive
// packages.
type ecoTransitiveReport struct {
	assessed, failed int
	findings         []ecoTransitiveFinding
	unplanned        int
	vulnerable       map[int]bool
	// root is the workspace folder; a file a fix names is shown relative
	// to it.
	root string
}

// assessEcoTransitive assesses the packages of g that p does not declare,
// through p's adapter and under its privacy rule, and plans a fix for each
// vulnerable one. It asks registries and reads files; it runs no program
// and changes nothing, and it never runs on the event loop. The plans
// share one plan cache, so what an adapter must evaluate about p (NuGet's
// MSBuild evaluation of the project file) it evaluates once per T, not
// once per vulnerable package.
func assessEcoTransitive(ctx context.Context, p *ecoProject, g ecosystem.Graph) ecoTransitiveReport {
	ctx = ecosystem.WithPlanCache(ctx)
	set := newTransitiveSet(p, g, nil)
	report := ecoTransitiveReport{assessed: len(set.project.project.Dependencies), vulnerable: map[int]bool{}}
	if report.assessed == 0 {
		return report
	}
	assessCLIEcoProjects(ctx, []*ecoProject{set.project}, nil)
	for dep, d := range set.project.project.Dependencies {
		if ctx.Err() != nil {
			return report
		}
		if dep < len(set.project.assessments) && set.project.assessments[dep].Err != "" {
			report.failed++
		}
		vulns := set.vulnerabilities(dep)
		if len(vulns) == 0 {
			continue
		}
		report.vulnerable[set.nodes[dep]] = true
		if len(report.findings) >= ecoTransitivePlanLimit {
			report.unplanned++
			continue
		}
		f := ecoTransitiveFinding{name: d.Name, version: d.Resolved, node: set.nodes[dep], advisories: len(vulns)}
		for _, a := range vulns {
			if severityRank(a.Severity) > severityRank(f.severity) {
				f.severity = a.Severity
			}
		}
		f.paths, _ = set.paths(dep, 1)
		f.steps, f.notes = set.fixPlan(ctx, dep, "")
		report.findings = append(report.findings, f)
	}
	slices.SortStableFunc(report.findings, func(a, b ecoTransitiveFinding) int {
		if c := severityRank(b.severity) - severityRank(a.severity); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	return report
}

// severityRank orders advisory severities, unknown lowest.
func severityRank(severity string) int {
	switch strings.ToLower(severity) {
	case "critical":
		return 4
	case "high":
		return 3
	case "moderate", "medium":
		return 2
	case "low":
		return 1
	}
	return 0
}

// transitiveSummary is what T found, for its history entry: "2 vulnerable
// transitive · 14 transitive packages assessed".
func transitiveSummary(r ecoTransitiveReport) string {
	tally := transitiveTally(r)
	if vulnerable := len(r.findings) + r.unplanned; vulnerable > 0 {
		return fmt.Sprintf("%d vulnerable transitive · %s", vulnerable, tally)
	}
	return tally + "; none is vulnerable"
}

// transitiveTally is how many transitive packages T assessed, and how many
// of them it could not check.
func transitiveTally(r ecoTransitiveReport) string {
	tally := fmt.Sprintf("%s assessed", plural(r.assessed, "transitive package"))
	if r.failed > 0 {
		tally += fmt.Sprintf(", %d not checked", r.failed)
	}
	return tally
}

// renderEcoTransitive is the vulnerable transitive packages above T's tree:
// a tally, then each package with the path that brings it in and its fix
// plan, best first. The fix guget update PACKAGE applies is marked; a fix
// the package manager cannot make says why.
//
// file is the project's manifest as the fix command names it, relative to
// the workspace: the command runs as printed from the workspace's folder.
func renderEcoTransitive(r ecoTransitiveReport, file string, width int) string {
	vulnerable := len(r.findings) + r.unplanned
	tally := transitiveTally(r)
	if vulnerable == 0 {
		return styleMuted.Render(tally+"; none is vulnerable") + "\n"
	}
	lines := []string{
		clipStyled(styleRed.Render(statusGlyphs[model.StatusVulnerable].icon+" ")+styleAccentBold.Render(fmt.Sprintf("%d vulnerable transitive", vulnerable))+styleMuted.Render(" · "+tally), max(1, width)),
	}
	for _, f := range r.findings {
		head := "  " + styleText.Render(f.name) + " " + styleSubtle.Render(f.version)
		if f.severity != "" {
			head += " " + severityStyle(f.severity).Render(strings.ToLower(f.severity))
		}
		if f.advisories > 1 {
			head += styleMuted.Render(fmt.Sprintf(" (%d advisories)", f.advisories))
		}
		lines = append(lines, clipStyled(head, max(1, width)))
		if len(f.paths) > 0 {
			lines = append(lines, clipStyled(styleMuted.Render("    via "+f.paths[0]), max(1, width)))
		}
		chosen := remediation.Usable(f.steps)
		for k := range f.steps {
			s := &f.steps[k]
			line := fmt.Sprintf("    %d. %s", k+1, remediation.Describe(s.Fix))
			switch {
			case s == chosen:
				// The fix the CLI's update makes, as a command that runs
				// as printed; on its own lines, wrapped, when it does not
				// fit beside the step.
				command := fixCommand(f.name, file)
				if one := styleText.Render(line) + styleGreen.Render("  ← "+command); style.Width(one) <= width {
					lines = append(lines, one)
				} else {
					lines = append(lines, clipStyled(styleText.Render(line), max(1, width)))
					lines = append(lines, wrapHanging(styleGreen, 7, 9, "← "+command, max(1, width))...)
				}
			case s.Shared != nil:
				// The version is shared, so the fix is an update where
				// it is declared, which u or v on that row makes.
				text := fmt.Sprintf("%d. update %s to %s", k+1, s.Shared.Package, s.Shared.To)
				if s.Major {
					text += " (major)"
				}
				text += " in " + workspaceRelative(r.root, s.Shared.File) + " (u or v on its row)"
				lines = append(lines, wrapHanging(styleText, 4, 7, text, max(1, width))...)
			case s.Refused != "":
				// Why a fix cannot be made is wrapped, never cut.
				lines = append(lines, wrapHanging(styleMuted, 4, 7, strings.TrimLeft(line, " ")+": "+s.Refused, max(1, width))...)
			default:
				lines = append(lines, clipStyled(styleText.Render(line), max(1, width)))
			}
			if s.Note != "" {
				lines = append(lines, wrapHanging(styleMuted, 7, 7, s.Note, max(1, width))...)
			}
		}
		for _, note := range f.notes {
			lines = append(lines, wrapHanging(styleMuted, 4, 4, note, max(1, width))...)
		}
	}
	if r.unplanned > 0 {
		lines = append(lines, styleMuted.Render(fmt.Sprintf("  … %d more; guget list --include-transitive --vulnerable lists them", r.unplanned)))
	}
	return strings.Join(lines, "\n") + "\n"
}

// workspaceRelative is path relative to root, with forward slashes, when
// it is inside root; otherwise path itself.
func workspaceRelative(root, path string) string {
	if root != "" {
		if rel, err := filepath.Rel(root, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return path
}

// fixCommand is the guget update that applies a transitive fix to the
// project whose manifest is file: "guget update System.Text.Json --file
// src/Shop.Api/Shop.Api.csproj". update needs its scope named, so a
// command without --file would be refused.
func fixCommand(name, file string) string {
	command := "guget update " + shellWord(name)
	if file != "" {
		command += " --file " + shellWord(file)
	}
	return command
}

// shellWord quotes s for a POSIX shell or PowerShell when it holds a
// character either would split or expand.
func shellWord(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t'\"$`&|;<>()*?[]{}!#~%") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
