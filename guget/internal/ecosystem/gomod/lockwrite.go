package gomod

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

var _ ecosystem.LockWriter = (*Adapter)(nil)

// WritesLock reports whether guget writes lockfile itself: a module's
// go.sum. go.work.sum is left to the builds that add to it.
func (a *Adapter) WritesLock(lockfile string) bool { return filepath.Base(lockfile) == "go.sum" }

// WriteLock writes an existing go.sum as go mod tidy would after changes
// (tidysum.go), and hands over the go.mod tidy leaves when that is not the one
// changes write (ecosystem.SettleManifest). It never creates a go.sum. moves
// need nothing more: go.mod's requirements choose the versions, and go.sum
// only checks them.
func (a *Adapter) WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, []string, bool, string, error) {
	if !a.WritesLock(lockfile) {
		return edit.Change{}, nil, false, filepath.Base(lockfile) + " is written by the go command", nil
	}
	for _, m := range moves {
		if m.Refresh {
			return edit.Change{}, nil, false, "go.sum chooses no versions", nil
		}
	}
	before, err := os.ReadFile(lockfile)
	if errors.Is(err, os.ErrNotExist) {
		return edit.Change{}, nil, false, "", nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	dir := filepath.Dir(lockfile)
	gomod := filepath.Join(dir, "go.mod")
	data, err := edit.ReadAfter(changes, gomod)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	after, settled, stays, err := a.tidyFiles(ctx, dir, data, before, changes, moves)
	var refusal *tidyRefusal
	if errors.As(err, &refusal) {
		return edit.Change{}, nil, false, refusal.why, nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	if settled.Path != "" && !ecosystem.SettleManifest(ctx, settled, stays...) {
		return edit.Change{}, nil, false, "go mod tidy would rewrite go.mod", nil
	}
	if string(after) == string(before) {
		return edit.Change{}, nil, true, "", nil
	}
	change, err := edit.NewChange(lockfile, before, after)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	return change, nil, true, "", nil
}

// tidyFiles is go.sum as go mod tidy writes it for the module in dir whose
// go.mod is data after changes, from oldSum, and the change to go.mod when
// tidy leaves another one, with the removed requirements it keeps. A *tidyRefusal says what guget leaves to the go
// command.
func (a *Adapter) tidyFiles(ctx context.Context, dir string, data, oldSum []byte, changes []edit.Change, moves []ecosystem.LockMove) (sum []byte, settled edit.Change, stays []ecosystem.Stay, err error) {
	gomod := filepath.Join(dir, "go.mod")
	if _, err := a.newTidyRun(ctx, dir, data); err != nil {
		return nil, settled, nil, err // before what the steps say of the same
	}
	for _, m := range moves {
		if why := a.trees(ctx).goMods().unmatchedGet(gomod, module.Version{Path: m.Name, Version: m.Version}); why != "" {
			return nil, settled, nil, refuse("%s", why)
		}
	}
	kept := moves
	joint := len(moves) > 1 && jointGet(gomod, changes, data, moves)
	var r *tidyRun
	var tidied []byte
	for {
		edited := data
		if joint {
			if edited, err = a.goGetAll(ctx, gomod, changes, kept); err != nil {
				return nil, settled, nil, err
			}
		}
		if r, tidied, err = a.tidyEdit(ctx, dir, edited, changes, kept); err != nil {
			return nil, settled, nil, err
		}
		rest, dropped := keptMoves(gomod, tidied, kept)
		for _, m := range moves {
			if !slices.Contains(kept, m) && requires(gomod, tidied, m.Name) {
				return nil, settled, nil, refuse("%s", unneeded(m.Name))
			}
		}
		if dropped == "" || len(rest) == 0 && len(kept) == len(moves) {
			break
		}
		if len(rest) == 0 || !joint {
			return nil, settled, nil, refuse("%s", unneeded(dropped))
		}
		kept = rest
	}
	if !bytes.Equal(tidied, data) {
		if settled, err = a.settleGoMod(ctx, r, gomod, tidied, changes, moves); err != nil {
			return nil, edit.Change{}, nil, err
		}
	}
	for _, name := range r.dropped {
		if v, ok := requiredAt(gomod, tidied, name); ok {
			stays = append(stays, ecosystem.Stay{Name: name, Version: v, By: r.neededBy(name)})
		}
	}
	sum, err = r.writeSum(ctx, oldSum)
	return sum, settled, stays, err
}

// tidyEdit is the go.mod go mod tidy leaves of data, which changes and moves
// made, and the run that has its packages and graph.
func (a *Adapter) tidyEdit(ctx context.Context, dir string, data []byte, changes []edit.Change, moves []ecosystem.LockMove) (*tidyRun, []byte, error) {
	r, err := a.newTidyRun(ctx, dir, data)
	if err != nil {
		return nil, nil, err
	}
	gomod := filepath.Join(dir, "go.mod")
	r.dropped = droppedRequires(changes, gomod, data, moves)
	if len(moves) == 0 && len(r.dropped) > 0 {
		// A removal alone is go mod edit -droprequire, which makes a line of
		// every block of one, and no go get.
		f, err := modfile.Parse(gomod, data, nil)
		if err != nil {
			return nil, nil, err
		}
		f.Cleanup()
		if r.laidOut, err = f.Format(); err != nil {
			return nil, nil, err
		}
	} else if err := a.followGoGet(ctx, r, dir, changes); err != nil {
		return nil, nil, err
	}
	tidied, err := r.tidy(ctx)
	return r, tidied, err
}

// keptMoves are those of moves whose requirement tidied has, and the first
// module of the others.
func keptMoves(path string, tidied []byte, moves []ecosystem.LockMove) (kept []ecosystem.LockMove, dropped string) {
	for _, m := range moves {
		if requires(path, tidied, m.Name) {
			kept = append(kept, m)
		} else if dropped == "" {
			dropped = m.Name
		}
	}
	return kept, dropped
}

// jointGet reports whether moves are all updates of requirements the go.mod at
// path has on disk, each named once, and changes, whose go.mod is data, remove
// none: they are then one go get.
func jointGet(path string, changes []edit.Change, data []byte, moves []ecosystem.LockMove) bool {
	disk, err := edit.ReadBefore(changes, path)
	if err != nil {
		return false
	}
	f, err := modfile.Parse(path, disk, keepVersion)
	if err != nil || slices.ContainsFunc(f.Require, func(r *modfile.Require) bool { return !requires(path, data, r.Mod.Path) }) {
		return false
	}
	seen := map[string]bool{}
	for _, m := range moves {
		if seen[m.Name] || !requires(path, disk, m.Name) {
			return false
		}
		seen[m.Name] = true
	}
	return true
}

// followGoGet does what go get does with changes' go.mod besides the edits:
// it raises the go line to what the graph of the go.mod on disk needs, and lays
// the requirements out again, which tidy starts from. A go.mod with tool lines
// gets go 1.24. It refuses a requirement
// that go get would first raise, as the go.mod on disk had it too low, and a
// removed one that the go.mod on disk needs without its line, whatever a
// later edit drops.
func (a *Adapter) followGoGet(ctx context.Context, r *tidyRun, dir string, changes []edit.Change) error {
	gomod := filepath.Join(dir, "go.mod")
	disk, err := edit.ReadBefore(changes, gomod)
	if err != nil || bytes.Equal(disk, r.data) {
		return err
	}
	old, err := a.newGraphRun(ctx, dir, disk, "guget writes go.sum")
	if err != nil {
		return err
	}
	if err := old.toolchainKnown(); err != nil {
		return err
	}
	g, err := old.graph(ctx, old.roots)
	if err != nil {
		return err
	}
	for _, m := range old.roots {
		v := selected(g, m.Path)
		if now, ok := r.rootVer[m.Path]; ok && cmpVersion(v, m.Version) > 0 && cmpVersion(now, v) < 0 {
			return refuse("go.mod needs %s raised to %s", m.Path, v)
		}
	}
	if r.goLine, err = old.graphGo(ctx, g, r.goLine); err != nil {
		return err
	}
	if len(r.dropped) > 0 {
		kept := slices.DeleteFunc(slices.Clone(old.roots), func(m module.Version) bool { return slices.Contains(r.dropped, m.Path) })
		if g, err = old.graph(ctx, kept); err != nil {
			return err
		}
		if err := r.checkDropped(g); err != nil {
			return err
		}
	}
	if len(r.file.Tool) > 0 && goBefore(r.goLine, "1.24") {
		r.goLine = "1.24" // the first with tool lines
	}
	f, err := modfile.Parse(gomod, r.data, nil)
	if err != nil {
		return err
	}
	if err := f.AddGoStmt(r.goLine); err != nil {
		return err
	}
	setRequires(f, f.Require)
	r.laidOut, err = f.Format()
	return err
}

// toolchainKnown refuses a go.mod with tool lines, a toolchain line and a go
// line below 1.24: which toolchain line go get leaves with the go 1.24 it
// writes depends on how it got there.
func (r *tidyRun) toolchainKnown() error {
	if len(r.file.Tool) > 0 && r.file.Toolchain != nil && goBefore(r.file.Go.Version, "1.24") {
		return refuse("go.mod has tool lines and a toolchain line, with go %s", r.file.Go.Version)
	}
	return nil
}

// settleGoMod is the change of the go.mod at path to tidied. It refuses
// where that is not what the user's edit ends with: changes do not edit the
// file, tidy drops what the edit adds or raises again what it lowers, or the go
// line has to stay (goLineHeld).
func (a *Adapter) settleGoMod(ctx context.Context, r *tidyRun, path string, tidied []byte, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, error) {
	disk, err := edit.ReadBefore(changes, path)
	if err != nil {
		return edit.Change{}, err
	}
	if bytes.Equal(disk, r.data) {
		return edit.Change{}, refuse("%s", r.goModDiff(tidied))
	}
	for _, m := range moves {
		edited, _ := requiredAt(path, r.data, m.Name)
		v, kept := requiredAt(path, tidied, m.Name)
		switch {
		case !kept && edited != "" && !requires(path, disk, m.Name):
			return edit.Change{}, refuse("%s", unneeded(m.Name))
		case kept && edited == m.Version && v != edited:
			return edit.Change{}, refuse("go mod tidy would raise %s to %s", m.Name, v)
		}
	}
	if r.goLine != r.file.Go.Version {
		if why := a.goLineHeld(path, r.goLine); why != "" {
			return edit.Change{}, refuse("%s", why)
		}
	}
	return edit.NewChange(path, disk, tidied)
}

// droppedRequires are the module paths the go.mod at path required before
// changes and data no longer does, or does at a lower version that moves do not
// ask for: a later edit added it again.
func droppedRequires(changes []edit.Change, path string, data []byte, moves []ecosystem.LockMove) []string {
	old, err := edit.ReadBefore(changes, path)
	if err != nil {
		return nil
	}
	was, err1 := modfile.Parse(path, old, keepVersion)
	now, err2 := modfile.Parse(path, data, keepVersion)
	if err1 != nil || err2 != nil {
		return nil
	}
	kept := map[string]string{}
	for _, r := range now.Require {
		kept[r.Mod.Path] = r.Mod.Version
	}
	asked := map[string]bool{}
	for _, m := range moves {
		asked[m.Name] = kept[m.Name] == m.Version
	}
	var out []string
	for _, r := range was.Require {
		v, ok := kept[r.Mod.Path]
		if asked[r.Mod.Path] || ok && cmpVersion(v, r.Mod.Version) >= 0 {
			continue
		}
		if !slices.Contains(out, r.Mod.Path) {
			out = append(out, r.Mod.Path)
		}
	}
	return out
}
