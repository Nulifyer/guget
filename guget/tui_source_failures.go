package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
)

// sourceFailure is one package source that could not answer for some of
// an ecosystem's packages after an assessment.
type sourceFailure struct {
	key, line string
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
	}
	groups := map[string]*group{}
	var order []string
	add := func(id ecosystem.ID, label, what, pkg, reason string) {
		key := string(id) + "\x00" + what + "\x00" + label
		g := groups[key]
		if g == nil {
			g = &group{label: name(id) + " " + label, what: what, packages: map[string]struct{}{}}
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
				add(p.project.Ecosystem, "vulnerability data", "not checked for vulnerabilities", dep.Name, a.AdvisoryErr)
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
		out = append(out, sourceFailure{key: key, line: line})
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

// logSourceFailures logs, at warn level, one line per source that could
// not answer for the packages of an ecosystem's projects, once per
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
		logging.Warn("%s", f.line)
	}
	for key := range m.eco.loggedFailures {
		if strings.HasPrefix(key, string(id)+"\x00") && !current[key] {
			delete(m.eco.loggedFailures, key)
		}
	}
}
