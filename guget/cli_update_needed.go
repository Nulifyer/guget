package main

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	xterm "golang.org/x/term"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// includeNeededFlag answers yes to update PACKAGE's question in advance.
const includeNeededFlag = "include-needed"

// alsoUpdateRow is one declaration update PACKAGE asks about: one of another
// package, which the version needs or which takes its version from the
// definition the update writes, or a pin of PACKAGE itself.
type alsoUpdateRow struct {
	Package string `json:"package"`
	From    string `json:"from"`
	To      string `json:"to"`
	// Pinned is set for an exact pin, or a pinned range the move leaves,
	// which --include-needed moves only with --include-pinned.
	Pinned bool   `json:"pinned"`
	Path   string `json:"path"`
	// ProjectPath is set for a declaration of a project not asked for,
	// and in is its name.
	ProjectPath string `json:"projectPath,omitempty"`
	in          string
	// spec is a pinned declaration as written, for the question, and own is
	// set for one of PACKAGE itself.
	spec string
	own  bool
}

// text is the row as the question and a refusal name it.
func (row alsoUpdateRow) text() string {
	text := row.Package + " " + row.From + " -> " + row.To
	if row.Pinned {
		text += fmt.Sprintf(" (pinned at %q)", row.spec)
	}
	if row.in != "" {
		text += " in " + row.in
	}
	return text
}

// alsoUpdateRows are the declarations the update asks about (ecoUpdate.asks,
// and with, which it always does), one row for each package, version, and file. show names a path as the document does; nil keeps it.
func alsoUpdateRows(up ecoUpdate, show func(string) string) []alsoUpdateRow {
	if show == nil {
		show = func(path string) string { return path }
	}
	versions := slices.Concat(up.versions, up.alongVersions)
	var rows []alsoUpdateRow
	for i, ref := range slices.Concat(up.edited, up.along) {
		sharer := i >= len(up.edited)
		needed := slices.Contains(up.with, ref)
		if !needed && !slices.Contains(up.asks, ref) {
			continue
		}
		dep := ref.project.project.Dependencies[ref.index]
		crosses, _ := model.HoldCrossing(dep, ref.project.adapter.Versioning(), versions[i])
		row := alsoUpdateRow{
			Package: dep.Name, From: newEcoPackageRow(ref.project, ref.index).eco.At(), To: versions[i],
			Pinned: dep.Pinned || crosses, Path: show(cmp.Or(dep.VersionOwner, ref.project.project.Manifest)), spec: dep.EffectiveSpec, own: !sharer && !needed,
		}
		if sharer && !slices.Contains(up.scope, ref.project) {
			row.ProjectPath, row.in = show(ref.project.project.Manifest), ecoProjectName(ref.project)
		}
		if !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
	}
	return rows
}

// isTerminalReader reports whether someone can type an answer to r.
var isTerminalReader = func(r io.Reader) bool {
	file, ok := r.(*os.File)
	return ok && xterm.IsTerminal(int(file.Fd()))
}

// confirmUpdate decides whether update PACKAGE, called name, may write
// versions and move doc.AlsoUpdates, as u's question does in the TUI:
// PACKAGE's own pins, and other packages. --include-needed says yes to the
// packages, and --include-pinned to pins; a dry run lists both. Otherwise it
// asks once, when someone can answer: on a terminal, and not for JSON output,
// which a program reads. When nobody can, it refuses, naming every one and the
// flags, and never waits.
//
// A source that failed is named in that question, or has one of its own. When
// nobody can answer it stops nothing: the update writes, warns and exits 7.
func (r *cliRuntime) confirmUpdate(ctx context.Context, inv *cliInvocation, doc *planDocument, name string, versions []string, failed []ecosystem.SourceProblem) ExitCode {
	what := updateNamed(name, versions)
	args := inv.args
	var pins, others []alsoUpdateRow
	for _, row := range doc.AlsoUpdates {
		if row.own {
			pins = append(pins, row)
		} else {
			others = append(others, row)
		}
	}
	var ask []string // the flags that would say yes
	if len(others) > 0 && !args.bools[includeNeededFlag] {
		ask = append(ask, "--"+includeNeededFlag)
	}
	if !args.bools["include-pinned"] && slices.ContainsFunc(doc.AlsoUpdates, func(row alsoUpdateRow) bool { return row.Pinned }) {
		ask = append(ask, "--include-pinned")
	}
	if len(ask) == 0 {
		if len(failed) == 0 || args.bools["dry-run"] || !r.canAsk(inv) {
			return ExitSuccess
		}
		head := logging.RedactCredentials(unansweredHead(failed))
		fmt.Fprintf(r.stderr, "%s\n%s [y/N] ", head, missingVersions(name))
		return r.answered(ctx, inv, "nothing changed: "+head)
	}
	them := func(n int) string { return map[bool]string{true: "it", false: "them"}[n == 1] }
	// short says why there is a question, and long names every row too.
	var short, long []string
	answer := "pass " + strings.Join(ask, " ") + " to "
	if len(pins) > 0 {
		specs := make([]string, len(pins))
		for i, row := range pins {
			specs[i] = fmt.Sprintf("%q in %s", row.spec, row.Path)
		}
		short = append(short, pins[0].Package+" is pinned")
		long = append(long, pins[0].Package+" is pinned at "+strings.Join(specs, ", "))
	}
	if len(others) > 0 {
		texts := make([]string, len(others))
		for i, row := range others {
			texts[i] = row.text()
		}
		needs := what + " needs " + plural(len(others), "more update")
		short, long = append(short, needs), append(long, needs+": "+strings.Join(texts, ", "))
	}
	why := strings.Join(short, "; ")
	makeThem, updateThem := "make "+them(len(doc.AlsoUpdates)), "update "+them(len(pins))
	if args.bools["dry-run"] {
		do := makeThem
		if len(others) == 0 {
			do = updateThem
		}
		if len(pins) > 0 {
			short[0] = long[0] // the note names the pins, and the plan the rest
		}
		note := strings.Join(short, "; ") + "; " + answer + do
		doc.Notes = append(doc.Notes, note)
		fmt.Fprintln(r.stderr, "guget: "+note)
		return ExitSuccess
	}
	if !r.canAsk(inv) {
		do := makeThem + " too"
		if len(others) == 0 {
			do = updateThem
		}
		return inv.fail(ExitRefused, "edit refused: %s; %s%s", strings.Join(long, "; "), answer, do)
	}
	question := fmt.Sprintf("Update all %d?", len(others)+1)
	if len(pins) > 0 {
		fmt.Fprintf(r.stderr, "%s is pinned:\n", pins[0].Package)
		spec := 0
		for _, row := range pins {
			spec = max(spec, len(row.spec))
		}
		for _, row := range pins {
			fmt.Fprintf(r.stderr, "  %-*s -> %s  %s\n", spec, row.spec, row.To, relOrAbs(doc.Workspace, row.Path))
		}
	}
	if len(others) > 0 {
		r.listNeeded(doc.Workspace, what, others)
	} else if question = "Move this pin?"; len(pins) > 1 {
		question = fmt.Sprintf("Move these %d pins?", len(pins))
	}
	if len(failed) > 0 {
		fmt.Fprintln(r.stderr, logging.RedactCredentials(missingVersionsNote(failed)))
	}
	fmt.Fprint(r.stderr, question+" [y/N] ")
	return r.answered(ctx, inv, "nothing changed: "+why)
}

// listNeeded prints the other packages the question asks about.
func (r *cliRuntime) listNeeded(workspace, what string, rows []alsoUpdateRow) {
	fmt.Fprintf(r.stderr, "%s also updates:\n", what)
	files := map[string]bool{}
	name, version := 0, 0
	for _, row := range rows {
		files[row.Path] = true
		name, version = max(name, len(row.Package)), max(version, len(row.From))
	}
	for _, row := range rows {
		line := fmt.Sprintf("  %-*s  %-*s -> %s", name, row.Package, version, row.From, row.To)
		if row.Pinned {
			line += "  pinned at " + row.spec
		}
		if row.in != "" {
			line += "  " + row.in
		} else if len(files) > 1 {
			line += "  " + relOrAbs(workspace, row.Path)
		}
		fmt.Fprintln(r.stderr, line)
	}
}

// readYes reads one line from in and reports whether it says yes. ok is
// false when ctx ended first.
func readYes(ctx context.Context, in io.Reader) (yes, ok bool) {
	line, ok := readAnswer(ctx, in)
	line = strings.ToLower(line)
	return line == "y" || line == "yes", ok
}

// readAnswer reads one line from in, without the space around it. ok is
// false when ctx ended first.
func readAnswer(ctx context.Context, in io.Reader) (line string, ok bool) {
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(in).ReadString('\n')
		answer <- strings.TrimSpace(line)
	}()
	select {
	case line := <-answer:
		return line, true
	case <-ctx.Done():
		return "", false
	}
}

// updateNamed is "vitest 5.1.2": the package a command names and the
// version it moves to, or "vitest" when it moves to several.
func updateNamed(name string, versions []string) string {
	if distinct := slices.Compact(slices.Sorted(slices.Values(versions))); len(distinct) == 1 {
		return name + " " + distinct[0]
	}
	return name
}

// neededRefusal is why an update of name cannot go ahead when settling it
// found stop, a need nothing meets, or waiting, a package needed whose
// versions are not known.
func neededRefusal(inv *cliInvocation, projects []*ecoProject, name string, stop *model.Blocker, waiting string) ExitCode {
	needed := waiting
	if stop != nil && stop.Lack == "" {
		needed = stop.Name
	}
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if needed != "" && i < len(p.assessments) && p.assessments[i].Err != "" && samePackage(p.project.Ecosystem, dep.Name, needed) {
				reason := strings.TrimPrefix(p.assessments[i].Err, dep.Name+": ")
				return inv.fail(ExitSource, "%s needs a newer %s, and no registry supplied its metadata: %s; or pass --version to write the version anyway", name, dep.Name, logging.RedactCredentials(reason))
			}
		}
	}
	if stop == nil {
		return inv.fail(ExitSource, "%s needs a newer %s, and no registry supplied its metadata; or pass --version to write the version anyway", name, waiting)
	}
	return inv.fail(ExitRefused, "edit refused: %s; or pass --version to write the version anyway", stopConflict(projects, name, *stop))
}

// neededScope are the projects whose declarations an update of refs may
// have to move too: theirs, those that take a version from a file they
// share, such as a catalog, those a pin is for, and those that restore with
// theirs (ecosystem.LinkedBlockers). It is nil for an ecosystem whose adapter
// knows no such needs.
func neededScope(refs []ecoRef, projects []*ecoProject) []*ecoProject {
	out := slices.DeleteFunc(ecoProjectsIn(refs), func(p *ecoProject) bool {
		_, ok := p.adapter.(ecosystem.UpdateBlockers)
		return !ok
	})
	shared := map[string]bool{}
	pinned := map[string]bool{}
	for _, p := range out {
		for _, dep := range p.project.Dependencies {
			if dep.VersionOwner != "" && (p.project.Imported || dep.VersionOwner != p.project.Manifest) {
				shared[dep.VersionOwner] = true
			}
			for _, manifest := range dep.PinsFor {
				pinned[manifest] = true
			}
		}
	}
	out = withLinked(out, projects)
	for _, p := range projects {
		if len(shared) == 0 || slices.Contains(out, p) || !slices.ContainsFunc(out, func(q *ecoProject) bool { return q.adapter == p.adapter }) {
			continue
		}
		if pinned[p.project.Manifest] || slices.ContainsFunc(p.project.Dependencies, func(dep ecosystem.Dependency) bool { return shared[dep.VersionOwner] }) {
			out = append(out, p)
		}
	}
	return out
}

// withLinked is of with every project one of them restores with: those it
// references, those that reference it, and what those reference, where the
// adapter's projects do (ecosystem.LinkedBlockers).
func withLinked(of, projects []*ecoProject) []*ecoProject {
	out := slices.Clone(of)
	reach := func(p *ecoProject) {
		for _, other := range projects {
			if (other == p || other.adapter == p.adapter && resolvesWith(p, other.project.Manifest, true)) && !slices.Contains(out, other) {
				out = append(out, other)
			}
		}
	}
	for _, target := range of {
		if _, ok := target.adapter.(ecosystem.LinkedBlockers); !ok {
			continue
		}
		reach(target)
		for _, p := range projects {
			if p.adapter == target.adapter && resolvesWith(p, target.project.Manifest, true) {
				reach(p)
			}
		}
	}
	return out
}

// uncheckedWarning names the packages of projects no registry answered
// for, other than name: whether they must move with it is not known. ""
// when every one was read.
func uncheckedWarning(projects []*ecoProject, name string) string {
	var failed []string
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if i < len(p.assessments) && p.assessments[i].Err != "" && model.FromRegistry(dep) && !samePackage(p.project.Ecosystem, dep.Name, name) && !slices.Contains(failed, dep.Name) {
				failed = append(failed, dep.Name)
			}
		}
	}
	if len(failed) == 0 {
		return ""
	}
	list := strings.Join(failed, ", ")
	if len(failed) > 3 {
		list = fmt.Sprintf("%s (+%d more)", strings.Join(failed[:3], ", "), len(failed)-3)
	}
	return fmt.Sprintf("could not read %s to check what must move with %s", list, name)
}

// movesRead are the moves whose needs were read before an update, in the TUI
// and the CLI. What failed would fail again, so once a read failed only moves
// chosen since are read; the update goes ahead with what is known of the rest.
type movesRead struct {
	asked    map[string]bool
	failures []ecosystem.ReadFailure
}

func moveKey(move ecosystem.PlannedMove) string {
	return fmt.Sprintf("%s\x00%d\x00%s", move.Project.Manifest, move.Dep, move.To)
}

// skips reports whether move is not read again.
func (r *movesRead) skips(move ecosystem.PlannedMove) bool {
	return len(r.failures) > 0 && r.asked[moveKey(move)]
}

// add records a read of moves, and returns those of failures not known yet.
func (r *movesRead) add(moves []ecosystem.PlannedMove, failures []ecosystem.ReadFailure) (added []ecosystem.ReadFailure) {
	if r.asked == nil {
		r.asked = map[string]bool{}
	}
	for _, move := range moves {
		r.asked[moveKey(move)] = true
	}
	for _, f := range failures {
		if !slices.ContainsFunc(r.failures, func(known ecosystem.ReadFailure) bool { return known.Name == f.Name }) {
			r.failures, added = append(r.failures, f), append(added, f)
		}
	}
	return added
}

// readNeeded reads what the updates settle returns need through packages
// nothing declares, for the adapters that can (ecosystem.UpdateReader), and
// lets it settle again until nothing more is to read. It returns the packages
// no source supplied.
func readNeeded(ctx context.Context, prereleases bool, settle func() ecoUpdate) []ecosystem.ReadFailure {
	var read movesRead
	for {
		up := settle()
		var readers []ecosystem.UpdateReader
		moves := map[ecosystem.UpdateReader][]ecosystem.PlannedMove{}
		for i, move := range plannedMoves(up) {
			reader, ok := up.edited[i].project.adapter.(ecosystem.UpdateReader)
			if !ok || read.skips(move) {
				continue
			}
			if moves[reader] == nil {
				readers = append(readers, reader)
			}
			moves[reader] = append(moves[reader], move)
		}
		readers = slices.DeleteFunc(readers, func(reader ecosystem.UpdateReader) bool { return !reader.Unread(moves[reader], prereleases) })
		if len(readers) == 0 || ctx.Err() != nil {
			return read.failures
		}
		for _, reader := range readers {
			read.add(moves[reader], reader.ReadForUpdate(ctx, moves[reader], prereleases))
		}
	}
}

// plannedMoves are the edits of up as an UpdateReader takes them.
func plannedMoves(up ecoUpdate) []ecosystem.PlannedMove {
	moves := make([]ecosystem.PlannedMove, len(up.edited))
	for i, ref := range up.edited {
		moves[i] = ecosystem.PlannedMove{Project: ref.project.project, Dep: ref.index, To: up.versions[i], Linked: true}
	}
	return moves
}
