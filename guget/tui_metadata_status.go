package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/toolrun"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// While the packages' registry data loads, the status row says so, with a
// spinner, what it waits for, and for how long. A source that sends
// nothing for metadataStallLimit is given up on, whichever ecosystem it
// serves, and the packages it owes are reported as not checked.

// metadataStallLimit is how long an ecosystem's lookups may go without an
// answer before the rest are given up: the CLI's metadata limit, so a
// silent source costs the same time in every ecosystem and in both. A
// variable for tests.
var metadataStallLimit = defaultMetadataTimeout

// loadingNoticeDelay is how long a load that follows an action runs before
// its loading line replaces the action's result on the status row; a
// cached answer takes less.
const loadingNoticeDelay = 500 * time.Millisecond

// errNoAnswer ends an ecosystem's lookups that got no answer for
// metadataStallLimit.
var errNoAnswer = errors.New("no answer")

// stallGuard cancels a context when no progress is reported for limit.
type stallGuard struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	mu     sync.Mutex
	timer  *time.Timer
	limit  time.Duration
}

func newStallGuard(parent context.Context, limit time.Duration) *stallGuard {
	ctx, cancel := context.WithCancelCause(parent)
	g := &stallGuard{ctx: ctx, cancel: cancel, limit: limit}
	if limit > 0 {
		g.timer = time.AfterFunc(limit, func() { cancel(errNoAnswer) })
	}
	return g
}

// progress restarts the limit.
func (g *stallGuard) progress() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.timer != nil {
		g.timer.Reset(g.limit)
	}
}

// gaveUp reports whether the limit ended the lookups.
func (g *stallGuard) gaveUp() bool { return errors.Is(context.Cause(g.ctx), errNoAnswer) }

func (g *stallGuard) stop() {
	g.mu.Lock()
	if g.timer != nil {
		g.timer.Stop()
	}
	g.mu.Unlock()
	g.cancel(nil)
}

// progressAdapter reports each answer of Assess to progress.
type progressAdapter struct {
	ecosystem.Adapter
	progress func()
}

func (a progressAdapter) Assess(ctx context.Context, projects []ecosystem.Project, report func(project, dep int, a ecosystem.Assessment)) {
	a.Adapter.Assess(ctx, projects, func(project, dep int, assessment ecosystem.Assessment) {
		a.progress()
		report(project, dep, assessment)
	})
}

// markUnanswered sets the error of every registry dependency the given-up
// lookups left without an answer, or answered only with the cancellation.
func markUnanswered(projects []ecosystem.Project, out [][]ecosystem.Assessment, limit time.Duration) {
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if i < len(out) && j < len(out[i]) {
				markUnansweredOne(dep, &out[i][j], limit)
			}
		}
	}
}

// markUnansweredOne is markUnanswered for one dependency's assessment.
func markUnansweredOne(dep ecosystem.Dependency, a *ecosystem.Assessment, limit time.Duration) {
	if !model.FromRegistry(dep) {
		return
	}
	// The registry clients word the cancellation differently: "context
	// canceled", "request canceled", or a bare "canceled".
	lower := strings.ToLower(a.Err)
	canceled := strings.Contains(lower, "canceled") || strings.Contains(lower, "cancelled") || strings.Contains(lower, "context deadline exceeded")
	if !canceled && (a.Err != "" || len(a.Versions) > 0) {
		return
	}
	host := a.SourceName
	if host == "" {
		host = registryHostOf(a.Source)
	}
	if host == "" {
		host = dep.SourceName
	}
	if host == "" {
		host = registryHostOf(dep.Source)
	}
	if host == "" {
		host = "the source"
	}
	a.Err = fmt.Sprintf("%s: no answer within %s", host, toolrun.FormatDuration(limit))
	a.AdvisoriesPending = false
}

// registryHostOf is the host of a registry URL, or "" when it has none.
func registryHostOf(source string) string {
	if u, err := url.Parse(source); err == nil && u.Host != "" {
		return u.Host
	}
	return ""
}

// waitingSources are the hosts of the sources the running load still waits
// for, in the order the projects list them.
func (m *App) waitingSources() []string {
	var hosts []string
	add := func(host string) {
		if host != "" && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	for _, p := range m.eco.projects {
		for i, dep := range p.project.Dependencies {
			if _, waiting := m.eco.pending[dep.Name]; !waiting || !model.FromRegistry(dep) {
				continue
			}
			if i < len(p.assessments) && (i >= len(p.stale) || !p.stale[i]) && !p.assessments[i].AdvisoriesPending &&
				(p.assessments[i].Err == "" || m.eco.answered.Contains(dep.Name)) {
				// This declaration has its answer. A failed one an earlier
				// load left is asked again by Ctrl+R, which waits for it.
				continue
			}
			if host := registryHostOf(dep.Source); host != "" {
				add(host)
				continue
			}
			for _, host := range m.eco.registryHosts[ecoProjectKey(p)] {
				add(host)
			}
		}
	}
	return hosts
}

// loadingLine is the status row while package data loads, or "" when the
// row should show the status instead: "⠹ loading package data 7/30 ·
// waiting for registry.npmjs.org, crates.io · 45s".
func (m *App) loadingLine(width int) string {
	if m.ctx.LoadingDone >= m.ctx.LoadingTotal {
		return ""
	}
	elapsed := m.timeNow().Sub(m.eco.loadStarted)
	if m.ctx.StatusLine != "" && !m.eco.loadStarted.IsZero() && elapsed < loadingNoticeDelay {
		return ""
	}
	sep := styleMuted.Render(" · ")
	lead := m.ctx.Spinner.View() + " " + styleAccent.Render(fmt.Sprintf("loading package data %d/%d", m.ctx.LoadingDone, m.ctx.LoadingTotal))
	var tail []string
	if !m.eco.loadStarted.IsZero() && elapsed >= jobElapsedAfter {
		tail = append(tail, styleAccent.Render(toolrun.FormatDuration(elapsed.Truncate(time.Second))))
	}
	tail = append(tail, m.busyTail()...)
	// The status that the load follows, such as Ctrl+U's summary, in
	// shorter forms: its asides go first ("(NuGet 4 · Go 5)"), then it
	// is fitted to the room left, keeping its way forward ("; r
	// restores"), rather than the row cutting its end.
	statuses := []string{""}
	if status := m.ctx.StatusLine; status != "" {
		statuses = []string{status}
		if bare := dropAsides(status); bare != status {
			statuses = append(statuses, bare)
		}
	}
	render := func(status string) []string {
		if status == "" {
			return tail
		}
		return append(slices.Clone(tail), statusStyle(m.ctx.StatusLine, m.ctx.StatusIsErr).Render(status))
	}
	hosts := m.waitingSources()
	parts := func(n int) []string {
		parts := []string{lead}
		if n > 0 {
			waiting := "waiting for " + strings.Join(hosts[:n], ", ")
			if n < len(hosts) {
				waiting += " …"
			}
			parts = append(parts, styleAccent.Render(waiting))
		}
		return parts
	}
	for n := len(hosts); n >= 0; n-- {
		for _, status := range statuses {
			if line := strings.Join(append(parts(n), render(status)...), sep); style.Width(line) <= width {
				return line
			}
		}
	}
	shortest := statuses[len(statuses)-1]
	if shortest != "" {
		before := strings.Join(append(parts(0), tail...), sep) + sep
		if room := width - style.Width(before); room >= 24 {
			return before + statusStyle(m.ctx.StatusLine, m.ctx.StatusIsErr).Render(fitStatus(shortest, room))
		}
	}
	return strings.Join(append(parts(0), render(shortest)...), sep)
}

// joinLoadFailure is an action's result, prior, with the load's failure
// joined to it, in width cells when it can be: "✓ Updated 9 packages ·
// skipped 1 pinned; r restores · 6 of 17 packages not checked; ctrl+r
// retries · l for logs". When that does not fit, prior loses its asides,
// then the failure its total ("6 not checked"), then prior is cut after a
// whole word before its own "; r restores"; the failure and both ways
// forward are never cut.
func joinLoadFailure(prior string, failed, total int, recovery string, width int) string {
	long := fmt.Sprintf(" · %d of %s not checked", failed, plural(total, "package"))
	short := fmt.Sprintf(" · %d not checked", failed)
	bare := dropAsides(prior)
	for _, s := range []string{prior + long, bare + long, bare + short} {
		if style.Width(s+recovery) <= width {
			return s + recovery
		}
	}
	room := width - style.Width(short+recovery)
	head, hint := bare, ""
	if i := strings.LastIndex(bare, "; "); i > 0 {
		// prior's own way forward, "; r restores", stays too.
		head, hint = bare[:i], bare[i:]
	}
	if room-style.Width(hint) >= 12 {
		return clipWords(head, room-style.Width(hint)) + hint + short + recovery
	}
	return bare + short + recovery
}

// statusRoom is the width of the status row's text: the layout less its
// padding and border, and less the ecosystem filter when it shows.
func (m *App) statusRoom() int {
	width := m.layoutWidth() - 6
	if m.multiEcosystem() {
		width -= 16 // the short ecosystem filter, "e/E ‹all› 1/6"
	}
	return width
}

// failedLookup is a source whose lookups failed in a load.
type failedLookup struct {
	host     string
	packages []string
	problem  string
}

// checkLoadEnd reports a load that has just ended: an error on the status
// row when packages could not be checked, unless every one of them had
// failed the load before and the user did not ask to reload. The log's
// line per failing source is logSourceFailures'.
func (m *App) checkLoadEnd() {
	if !m.eco.loadEnded {
		return
	}
	m.eco.loadEnded = false
	failures, failedNames, total := m.failedLookups()
	report := m.eco.reportLoad
	m.eco.reportLoad = false
	known := m.eco.lastFailed
	m.eco.lastFailed = failedNames
	if len(failures) == 0 {
		m.reportUnanswered(report)
		return
	}
	m.eco.lastUnanswered = nil
	if !report && !slices.ContainsFunc(failedNames, func(name string) bool { return !slices.Contains(known, name) }) {
		return
	}
	hosts := make([]string, len(failures))
	unreachable, silent := true, true
	for i, f := range failures {
		hosts[i] = f.host
		unreachable = unreachable && isUnreachable(f.problem)
		silent = silent && isSilent(f.problem)
	}
	listed := hosts
	if len(listed) > 2 {
		listed = append(slices.Clone(hosts[:2]), "…")
	}
	where := strings.Join(listed, ", ")
	head := fmt.Sprintf("✗ %d of %s could not be checked", len(failedNames), plural(total, "package"))
	const recovery = "; ctrl+r retries · l for logs"
	var text string
	switch {
	case silent:
		// The source may have taken the connection; it sent nothing.
		text = head + ": no answer (" + where + ")"
	case unreachable && len(hosts) > 1:
		text = head + ": sources unreachable (" + where + ")"
	case unreachable:
		text = head + ": source unreachable (" + where + ")"
	default:
		// The source answered, with an error for these packages.
		text = head + " at " + where
	}
	if prior := m.ctx.StatusLine; prior != "" && !m.statusAt.Before(m.eco.loadStarted) && !strings.HasPrefix(prior, "✓ reloaded") {
		// An action's result came in while the load ran, as when a
		// lockfile command times out before a silent source is given up
		// on. The result stays, and the load's failure joins it.
		for _, tail := range []string{" · l for logs", "; l for logs"} {
			prior = strings.TrimSuffix(prior, tail)
		}
		m.setStatus(joinLoadFailure(prior, len(failedNames), total, recovery, m.statusRoom()), true)
		return
	}
	if style.Width(text+recovery) > m.layoutWidth()-6 {
		// The recovery matters more than the hosts, which the log names.
		text = head
		switch {
		case silent:
			text += ": no answer"
		case unreachable:
			text += ": sources unreachable"
		}
	}
	m.setStatus(text+recovery, true)
}

// reportUnanswered says on the status row that a source failed while
// others answered, so every package has versions but some may lack newer
// ones: after a load the user asked for, or when it did not fail before.
func (m *App) reportUnanswered(report bool) {
	var sources []ecosystem.SourceProblem
	var names []string
	for _, p := range m.eco.projects {
		for i, dep := range p.project.Dependencies {
			found := unansweredOf([]ecoRef{{p, i}})
			if len(found) > 0 && !slices.Contains(names, dep.Name) {
				names = append(names, dep.Name)
			}
			for _, u := range found {
				if !slices.ContainsFunc(sources, func(o ecosystem.SourceProblem) bool { return o.Source == u.Source }) {
					sources = append(sources, u)
				}
			}
		}
	}
	known := m.eco.lastUnanswered
	m.eco.lastUnanswered = nil
	for _, s := range sources {
		m.eco.lastUnanswered = append(m.eco.lastUnanswered, s.Source)
	}
	if len(sources) == 0 || !report && !slices.ContainsFunc(m.eco.lastUnanswered, func(s string) bool { return !slices.Contains(known, s) }) {
		return
	}
	const recovery = "; ctrl+r retries · l for logs"
	text := "✗ " + unansweredHead(sources) + ": " + plural(len(names), "package") + " may lack newer versions"
	if prior := m.ctx.StatusLine; prior != "" && !m.statusAt.Before(m.eco.loadStarted) && !strings.HasPrefix(prior, "✓ reloaded") {
		// An action's result came in while the load ran; it stays, and
		// the detail panel and the log say the rest.
		return
	}
	if style.Width(text+recovery) > m.statusRoom() {
		text = "✗ " + unansweredHead(sources)
	}
	m.setStatus(text+recovery, true)
}

// failedLookups groups the registry packages whose lookup failed by source,
// and counts the workspace's registry packages.
func (m *App) failedLookups() ([]failedLookup, []string, int) {
	var failures []failedLookup
	var names, all []string
	for _, p := range m.eco.projects {
		for i, dep := range p.project.Dependencies {
			if !model.FromRegistry(dep) || dep.Role == ecosystem.RoleDownload {
				continue
			}
			if !slices.Contains(all, dep.Name) {
				all = append(all, dep.Name)
			}
			if i >= len(p.assessments) || p.assessments[i].Err == "" {
				continue
			}
			a := p.assessments[i]
			if _, skipped := deliberateSkip(a.Err); skipped {
				continue // left out on purpose, not a failure
			}
			host := m.lookupHost(p, i)
			at := slices.IndexFunc(failures, func(f failedLookup) bool { return f.host == host })
			if at < 0 {
				failures = append(failures, failedLookup{host: host, problem: a.Err})
				at = len(failures) - 1
			}
			if !slices.Contains(failures[at].packages, dep.Name) {
				failures[at].packages = append(failures[at].packages, dep.Name)
			}
			if !slices.Contains(names, dep.Name) {
				names = append(names, dep.Name)
			}
		}
	}
	return failures, names, len(all)
}

// lookupHost names the source dependency i of p was looked up at: by the
// key its configuration gives it (a NuGet.Config key), else by its host,
// from the assessment, then the declaration, then the project's first
// registry; the ecosystem's name when none is known.
func (m *App) lookupHost(p *ecoProject, i int) string {
	if i < len(p.assessments) {
		if host := sourceNameOrHost(p.assessments[i].SourceName, p.assessments[i].Source); host != "" {
			return host
		}
	}
	dep := p.project.Dependencies[i]
	if host := sourceNameOrHost(dep.SourceName, dep.Source); host != "" {
		return host
	}
	if hosts := m.eco.registryHosts[ecoProjectKey(p)]; len(hosts) > 0 {
		return hosts[0]
	}
	return m.ecosystemName(p.project.Ecosystem)
}

// unansweredSources are the hosts of the sources that did not answer
// guget's own lookups for the packages of the projects of manifests in
// this load: the sources a tool working on those projects most likely
// waits for too.
func (m *App) unansweredSources(manifests []string) []string {
	var hosts []string
	for _, p := range m.eco.projects {
		if !slices.Contains(manifests, p.project.Manifest) {
			continue
		}
		for i, dep := range p.project.Dependencies {
			if i >= len(p.assessments) || (i < len(p.stale) && p.stale[i]) || !model.FromRegistry(dep) {
				continue
			}
			if a := p.assessments[i]; a.Err != "" && isUnreachable(a.Err) {
				if host := m.lookupHost(p, i); !slices.Contains(hosts, host) {
					hosts = append(hosts, host)
				}
			}
		}
	}
	return hosts
}

// isUnreachable reports whether a lookup error says the source could not
// be reached, or did not answer, rather than answered with an error.
func isUnreachable(problem string) bool {
	switch classifyProblem(problem) {
	case problemSilent, problemRefused, problemDNS, problemProxy, problemProxyRefused, problemNetwork:
		return true
	}
	return false
}

// isSilent reports whether a lookup error says the source took the
// connection, or may have, and sent no answer in time.
func isSilent(problem string) bool { return classifyProblem(problem) == problemSilent }

// problemKind is what a source lookup error says happened.
type problemKind int

const (
	problemOther problemKind = iota
	problemRateLimited
	problemProxyRefused
	problemProxy
	problemRefused
	problemDNS
	problemNetwork
	problemServer
	problemSilent
	problemCertificate
	problemCredentialsRefused
	problemNoCredentialsSent
	problemNoCredentials
	problemUnauthorized
	problemForbidden
	problemNotIndex
)

// classifyProblem reads a lookup error, as the registry clients word it.
func classifyProblem(problem string) problemKind {
	lower := strings.ToLower(problem)
	has := func(signs ...string) bool {
		for _, sign := range signs {
			if strings.Contains(lower, sign) {
				return true
			}
		}
		return false
	}
	switch {
	case has("rate limit", "too many requests") || hasStatus(lower, "429"):
		return problemRateLimited
	case has("proxyconnect") && has("refused"):
		return problemProxyRefused
	case has("proxyconnect"):
		return problemProxy
	case has("connection refused"):
		return problemRefused
	case has("no such host"):
		return problemDNS
	case has("network is unreachable", "no route to host", "connection reset", "host is unreachable"):
		return problemNetwork
	case serverStatus(lower) != "":
		return problemServer
	case has("no answer", "no response", "timeout", "timed out", "deadline exceeded"):
		return problemSilent
	case has("x509", "certificate"):
		return problemCertificate
	case has("credentials refused", "for these credentials"):
		return problemCredentialsRefused
	case has("no credentials were sent"):
		return problemNoCredentialsSent
	case has("none are set up", "none was found", "credentials missing"):
		return problemNoCredentials
	case hasStatus(lower, "401") || has("unauthorized"):
		return problemUnauthorized
	case hasStatus(lower, "403") || has("forbidden"):
		return problemForbidden
	case has("not a nuget v3 service index", "nuget v2 feed"):
		return problemNotIndex
	case has("eof"):
		return problemNetwork
	}
	return problemOther
}

// serverStatus is the 5xx status a lookup error names, as "500" or "Bad
// Gateway", or "".
func serverStatus(lower string) string {
	for _, code := range []string{"500", "502", "503", "504"} {
		if hasStatus(lower, code) {
			return code
		}
	}
	// A proxy that cannot reach the source answers CONNECT with a bare
	// "Bad Gateway" or "Gateway Timeout"; other names need their code.
	for _, name := range []string{"internal server error", "bad gateway", "gateway timeout"} {
		if strings.Contains(lower, name) {
			return name
		}
	}
	return ""
}

// sourceProblem words a registry lookup error for the status row, leading
// with what happened at which source rather than with Go's error chain:
// "api.nuget.org refused the connection through the proxy". who names the
// source; when it is empty, the error's own "source company failed: " or
// leading host is read for it. The log keeps the error itself.
func sourceProblem(who, problem string) string {
	if named, rest, ok := sourceNamed(problem); ok {
		who, problem = named, rest
	} else if who == "" {
		who = leadingHost(problem)
	}
	if who == "" {
		who = "the source"
	}
	switch classifyProblem(problem) {
	case problemRateLimited:
		return who + " is limiting requests (rate limited); try again in a few minutes"
	case problemProxyRefused:
		return "the proxy refused the connection to " + who
	case problemProxy:
		return "could not reach " + who + " through the proxy"
	case problemRefused:
		return who + " refused the connection"
	case problemDNS:
		return who + " could not be found (DNS)"
	case problemNetwork:
		return "could not reach " + who
	case problemServer:
		status := serverStatus(strings.ToLower(problem))
		if len(status) != 3 {
			status = http.StatusText(statusCode(status))
		}
		return who + " answered with a server error (" + status + ")"
	case problemSilent:
		return who + " did not answer"
	case problemCertificate:
		return who + "'s certificate is not trusted"
	case problemCredentialsRefused:
		return who + " refused the credentials"
	case problemNoCredentialsSent:
		return who + " refused access; no credentials were sent"
	case problemNoCredentials:
		return who + " wants credentials, and none were found for it"
	case problemUnauthorized:
		return who + " refused the request as unauthorized (credentials missing or refused)"
	case problemForbidden:
		return who + " refused access (403 Forbidden)"
	case problemNotIndex:
		return who + " is not a NuGet V3 service index"
	}
	return problem
}

// statusCode is the code of a status name serverStatus gives.
func statusCode(name string) int {
	for _, code := range []int{500, 502, 503, 504} {
		if strings.EqualFold(http.StatusText(code), name) {
			return code
		}
	}
	return 0
}

// describeProblem is sourceProblem for a package's lookup or advisory
// error: who failed and how, without the package's own name, which the
// registry clients often lead with. An error sourceProblem cannot read is
// kept, less that name.
func describeProblem(who, name, problem string) string {
	if name != "" && len(problem) > len(name)+2 && strings.EqualFold(problem[:len(name)], name) && problem[len(name):len(name)+2] == ": " {
		problem = problem[len(name)+2:]
	}
	return sourceProblem(who, problem)
}

// sourceNamed reads the source a NuGet failure names: "source company
// failed: …" or "sources company, tools failed: …".
func sourceNamed(problem string) (name, rest string, ok bool) {
	for _, lead := range []string{"source ", "sources "} {
		if after, found := strings.CutPrefix(problem, lead); found {
			if name, rest, found := strings.Cut(after, " failed: "); found && name != "" {
				return name, rest, true
			}
		}
	}
	return "", "", false
}

// leadingHost is the last host among the labels an error leads with, as
// "api.osv.dev" in "advisories: osv: api.osv.dev: proxyconnect tcp: …";
// "" when it leads with none.
func leadingHost(problem string) string {
	host := ""
	for {
		label, rest, found := strings.Cut(problem, ": ")
		if !found || label == "" || strings.ContainsAny(label, " \t\"") {
			return host
		}
		if strings.ContainsAny(label, ".:") || label == "localhost" {
			host = label
		}
		problem = rest
	}
}

// sourceHint is the next step for a NuGet source failure, for the CLI's
// warning, or "" when there is no step to suggest.
func sourceHint(problem string) string {
	if _, rest, ok := sourceNamed(problem); ok {
		problem = rest
	}
	switch classifyProblem(problem) {
	case problemNoCredentials, problemNoCredentialsSent, problemUnauthorized:
		return "add credentials for it to NuGet.Config, or install a credential provider"
	case problemCredentialsRefused, problemForbidden:
		return "check its credentials in NuGet.Config, or sign in again"
	case problemDNS:
		return "check its URL in NuGet.Config"
	case problemNotIndex:
		return "check that its URL in NuGet.Config is a NuGet V3 service index"
	case problemServer:
		return "try again later"
	}
	return ""
}

// deliberateSkip is the note for a lookup the adapter left out on purpose,
// such as a Go module GOPRIVATE names: "GOPRIVATE · GUGET_GO_LIST=1 looks
// it up". ok is false for a failure.
func deliberateSkip(problem string) (note string, ok bool) {
	if ecosystem.Deliberate(problem) {
		return strings.TrimPrefix(problem, ecosystem.NotChecked), true
	}
	return gomod.SkipNote(problem)
}

// silentFor is how long a source that did not answer was given, from its
// error: "30s" from "no answer within 30s", "20s" from "no response for
// 20s"; "" when the error does not say.
func silentFor(problem string) string {
	for _, lead := range []string{"no answer within ", "no response for "} {
		if _, after, found := strings.Cut(problem, lead); found {
			if field := strings.Fields(after); len(field) > 0 {
				return strings.TrimRight(field[0], ".;,)")
			}
		}
	}
	return ""
}

// hasStatus reports whether text names the HTTP status code as a word of
// its own, so that "401" matches "401 Unauthorized" and not "1.4019".
func hasStatus(text, code string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], code)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(code)
		before := start == 0 || !isWordByte(text[start-1]) && text[start-1] != '.'
		after := end == len(text) || !isWordByte(text[end]) && (text[end] != '.' || end+1 == len(text) || !isWordByte(text[end+1]))
		if before && after {
			return true
		}
		i = end
	}
}

func isWordByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z'
}

// rowLookupHost names the source a failed row was looked up at, by its
// configured key or its host (lookupHost).
func rowLookupHost(row packageRow) string {
	if row.eco == nil {
		return ""
	}
	for _, ref := range row.eco.refs {
		p := ref.project
		if p == nil || ref.index >= len(p.assessments) {
			continue
		}
		a, dep := p.assessments[ref.index], p.project.Dependencies[ref.index]
		if host := sourceNameOrHost(a.SourceName, a.Source); host != "" {
			return host
		}
		if host := sourceNameOrHost(dep.SourceName, dep.Source); host != "" {
			return host
		}
	}
	return ""
}

// sourceNameOrHost is name, the source's configured key, or else the
// host of its URL.
func sourceNameOrHost(name, source string) string {
	if name != "" {
		return name
	}
	return registryHostOf(source)
}
