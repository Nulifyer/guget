package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
)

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

// sharersUnanswered are the sources that failed for refs, or for what takes its
// version from the same place in projects, besides those in known: an update of
// refs chose without their versions.
func sharersUnanswered(projects []*ecoProject, refs []ecoRef, known []ecosystem.SourceProblem) []ecosystem.SourceProblem {
	return slices.DeleteFunc(unansweredOf(slices.Concat(refs, declarationsOf(projects, versionSharers(refs)))), func(u ecosystem.SourceProblem) bool {
		return slices.ContainsFunc(known, func(k ecosystem.SourceProblem) bool { return k.Source == u.Source })
	})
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

// missingVersions asks whether to update name without the versions of sources
// that failed, under or after unansweredHead.
func missingVersions(name string) string {
	return "Newer versions of " + name + " may be missing, and a restore may fail. Update anyway?"
}

// missingVersionsNote says the same in a question about something else.
func missingVersionsNote(sources []ecosystem.SourceProblem) string {
	return unansweredHead(sources) + "; newer versions may be missing"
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
// check, one entry per source of each ecosystem: the source by its key or
// host, how many packages it left unchecked, may have left without newer
// versions, or left with vulnerabilities not checked, and the first reason
// in sourceProblem's words, each worded reason once:
//
//	NuGet company: 1 package not checked, 1 package may lack newer versions: did not answer within 30s
//
// A deliberate skip is not a failure.
func sourceFailures(projects []*ecoProject, name func(ecosystem.ID) string) []sourceFailure {
	const (
		notChecked = iota
		mayLack
		notAudited
	)
	type group struct {
		eco      ecosystem.ID
		label    string
		packages [3]map[string]struct{}
		reasons  []string
	}
	groups := map[string]*group{}
	var order []string
	add := func(id ecosystem.ID, label string, kind int, pkg, reason string) {
		reason = firstLine(logging.RedactCredentials(reason))
		if named, _, ok := sourceNamed(reason); ok {
			label = named
		} else if label == "" {
			label = leadingHost(strings.TrimPrefix(reason, pkg+": "))
		}
		key := string(id) + "\x00" + label
		g := groups[key]
		if g == nil {
			g = &group{eco: id, label: label}
			groups[key] = g
			order = append(order, key)
		}
		if g.packages[kind] == nil {
			g.packages[kind] = map[string]struct{}{}
		}
		g.packages[kind][strings.ToLower(pkg)] = struct{}{}
		reason = logReason(label, pkg, reason)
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
				if _, skipped := deliberateSkip(a.Err); !skipped {
					add(p.project.Ecosystem, sourceLabel(a, dep), notChecked, dep.Name, a.Err)
				}
			case a.AdvisoryErr != "" && !ecosystem.Deliberate(a.AdvisoryErr):
				add(p.project.Ecosystem, "", notAudited, dep.Name, a.AdvisoryErr)
			}
			if a.Err == "" {
				// Another source answered, so these have versions.
				for _, u := range a.Unanswered {
					add(p.project.Ecosystem, u.Source, mayLack, dep.Name, u.Err)
				}
			}
		}
	}
	out := make([]sourceFailure, 0, len(order))
	for _, key := range order {
		g := groups[key]
		var counts []string
		for kind, what := range []string{"not checked", "may lack newer versions", ""} {
			if n := len(g.packages[kind]); n > 0 {
				if kind == notAudited {
					counts = append(counts, "vulnerabilities not checked for "+plural(n, "package"))
				} else {
					counts = append(counts, plural(n, "package")+" "+what)
				}
			}
		}
		head := name(g.eco)
		if g.label != "" {
			head += " " + g.label
		}
		line := fmt.Sprintf("%s: %s: %s", head, strings.Join(counts, ", "), g.reasons[0])
		if others := len(g.reasons) - 1; others > 0 {
			line += fmt.Sprintf(" (and %s)", plural(others, "other error"))
		}
		failed := len(g.packages[notChecked]) > 0 || len(g.packages[mayLack]) > 0
		out = append(out, sourceFailure{key: key, line: line, failed: failed})
	}
	return out
}

// logReason is a failure's reason for the log: sourceProblem's words less
// the source's name, which the line leads with, and how long a silent
// source was given: "did not answer within 30s". A reason sourceProblem
// cannot read is kept, less the package's name and the source's.
func logReason(label, pkg, reason string) string {
	if rest, ok := strings.CutPrefix(reason, pkg+": "); ok && rest != "" {
		reason = rest
	}
	who := label
	if who == "" {
		who = "the source"
	}
	worded := describeProblem(who, pkg, reason)
	if worded == reason {
		// The line names the source already: "10.255.255.1:4873: …" says
		// it once.
		if _, rest, ok := sourceNamed(reason); ok {
			reason = rest
		}
		if rest, ok := strings.CutPrefix(reason, label+": "); ok && rest != "" {
			reason = rest
		}
		return reason
	}
	if named, _, ok := sourceNamed(reason); ok {
		who = named
	}
	worded = strings.TrimPrefix(worded, who+" ")
	if isSilent(reason) {
		if d := silentFor(reason); d != "" {
			worded += " within " + d
		}
	}
	return worded
}

// sourceLabel names the source of a failed assessment: the name the
// project's configuration gives it, or its host; "" when neither is known.
func sourceLabel(a ecosystem.Assessment, dep ecosystem.Dependency) string {
	if a.SourceName != "" {
		return a.SourceName
	}
	source := a.Source
	if source == "" {
		source = dep.Source
	}
	if source == "" && dep.SourceName != "" {
		return dep.SourceName
	}
	if u, err := url.Parse(source); err == nil && u.Host != "" {
		return u.Host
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
