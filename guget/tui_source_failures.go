package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
)

// notAudited says what packages lack when advisory data failed.
const notAudited = "not checked for vulnerabilities"

// unansweredOf are the sources that failed for one of refs while another
// source answered, each once (ecosystem.Assessment.Unanswered).
func unansweredOf(refs []ecoRef) []ecosystem.SourceProblem {
	var out []ecosystem.SourceProblem
	for _, ref := range refs {
		if ref.index >= len(ref.project.assessments) {
			continue
		}
		a := ref.project.assessments[ref.index]
		if a.Err != "" {
			continue
		}
		for _, u := range a.Unanswered {
			if !slices.ContainsFunc(out, func(o ecosystem.SourceProblem) bool { return o.Source == u.Source }) {
				out = append(out, u)
			}
		}
	}
	return out
}

// unansweredHead is "corp did not answer", or "corp, tools failed" when
// one of them answered with an error.
func unansweredHead(sources []ecosystem.SourceProblem) string {
	names, verb := make([]string, len(sources)), "did not answer"
	for i, s := range sources {
		names[i] = s.Source
		if !isUnreachable(s.Err) {
			verb = "failed"
		}
	}
	return strings.Join(names, ", ") + " " + verb
}

// unansweredNote is the status row for a package with nothing to update
// to, when a source that failed may have a newer version.
func unansweredNote(name string, sources []ecosystem.SourceProblem) string {
	return name + " may not be up to date: " + unansweredHead(sources) + "; ctrl+r retries · l for logs"
}

// sourceFailure is one package source that could not answer for some of
// an ecosystem's packages after an assessment.
type sourceFailure struct {
	key, line string
	// failed is set for a package source, rather than advisory data.
	failed bool
}

// sourceFailures groups the packages of projects that a source could not
// check, one entry per source of each ecosystem: the source, how many
// packages it left unchecked, and the first reason. Advisories that could
// not be checked, though the registry answered, are grouped the same way
// under "vulnerability data". A deliberate skip is not a failure.
func sourceFailures(projects []*ecoProject, name func(ecosystem.ID) string) []sourceFailure {
	type group struct {
		label    string
		what     string
		packages map[string]struct{}
		reasons  []string
		failed   bool
	}
	groups := map[string]*group{}
	var order []string
	add := func(id ecosystem.ID, label, what, pkg, reason string) {
		key := string(id) + "\x00" + what + "\x00" + label
		g := groups[key]
		if g == nil {
			g = &group{label: name(id) + " " + label, what: what, packages: map[string]struct{}{}, failed: what != notAudited}
			groups[key] = g
			order = append(order, key)
		}
		g.packages[strings.ToLower(pkg)] = struct{}{}
		reason = firstLine(logging.RedactCredentials(reason))
		// The line names the source already: "10.255.255.1:4873: no answer
		// within 30s" says it once.
		if rest, ok := strings.CutPrefix(reason, label+": "); ok && rest != "" {
			reason = rest
		}
		if !slices.Contains(g.reasons, reason) {
			g.reasons = append(g.reasons, reason)
		}
	}
	for _, p := range projects {
		for i, a := range p.assessments {
			if i >= len(p.project.Dependencies) || (i < len(p.stale) && p.stale[i]) {
				continue
			}
			dep := p.project.Dependencies[i]
			switch {
			case a.Err != "":
				add(p.project.Ecosystem, sourceLabel(a, dep), "not checked", dep.Name, a.Err)
			case a.AdvisoryErr != "" && !strings.HasPrefix(a.AdvisoryErr, ecosystem.NotChecked):
				add(p.project.Ecosystem, "vulnerability data", notAudited, dep.Name, a.AdvisoryErr)
			}
			if a.Err == "" {
				// Another source answered, so these have versions.
				for _, u := range a.Unanswered {
					add(p.project.Ecosystem, u.Source, "may lack newer versions", dep.Name, u.Err)
				}
			}
		}
	}
	out := make([]sourceFailure, 0, len(order))
	for _, key := range order {
		g := groups[key]
		line := fmt.Sprintf("%s: %s %s: %s", g.label, plural(len(g.packages), "package"), g.what, g.reasons[0])
		if others := len(g.reasons) - 1; others > 0 {
			line += fmt.Sprintf(" (and %s; the detail panel shows each package's)", plural(others, "other error"))
		}
		out = append(out, sourceFailure{key: key, line: line, failed: g.failed})
	}
	return out
}

// sourceLabel names the source of a failed assessment: the name the
// project's configuration gives it, or its host.
func sourceLabel(a ecosystem.Assessment, dep ecosystem.Dependency) string {
	if a.SourceName != "" {
		return a.SourceName
	}
	source := a.Source
	if source == "" {
		source = dep.Source
	}
	if u, err := url.Parse(source); err == nil && u.Host != "" {
		return u.Host
	}
	if source == "" {
		return "registry"
	}
	return source
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// logSourceFailures logs one line per source that could not answer for
// the packages of an ecosystem's projects, as an error, or as a warning
// when only advisories are missing, once per
// failure: a source that fails the same way after a reload is not logged
// again until it has answered or ctrl+r asked again.
func (m *App) logSourceFailures(projects []*ecoProject) {
	if len(projects) == 0 {
		return
	}
	id := projects[0].project.Ecosystem
	failures := sourceFailures(projects, m.ecosystemName)
	if m.eco.loggedFailures == nil {
		m.eco.loggedFailures = map[string]string{}
	}
	current := map[string]bool{}
	for _, f := range failures {
		current[f.key] = true
		if m.eco.loggedFailures[f.key] == f.line {
			continue
		}
		m.eco.loggedFailures[f.key] = f.line
		if f.failed {
			logging.Error("%s", f.line)
		} else {
			logging.Warn("%s", f.line)
		}
	}
	for key := range m.eco.loggedFailures {
		if strings.HasPrefix(key, string(id)+"\x00") && !current[key] {
			delete(m.eco.loggedFailures, key)
		}
	}
}
