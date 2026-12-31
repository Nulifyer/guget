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
	after, settled, err := a.tidyFiles(ctx, dir, data, before, changes, moves)
	var refusal *tidyRefusal
	if errors.As(err, &refusal) {
		return edit.Change{}, nil, false, refusal.why, nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	if settled.Path != "" && !ecosystem.SettleManifest(ctx, settled) {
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
// tidy leaves another one. A *tidyRefusal says what guget leaves to the go
// command.
func (a *Adapter) tidyFiles(ctx context.Context, dir string, data, oldSum []byte, changes []edit.Change, moves []ecosystem.LockMove) (sum []byte, settled edit.Change, err error) {
	r, err := a.newTidyRun(ctx, dir, data)
	if err != nil {
		return nil, settled, err
	}
	gomod := filepath.Join(dir, "go.mod")
	for _, m := range moves {
		if why := a.trees(ctx).goMods().unmatchedGet(gomod, module.Version{Path: m.Name, Version: m.Version}); why != "" {
			return nil, settled, refuse("%s", why)
		}
	}
	r.dropped = droppedRequires(changes, gomod, data, moves)
	if err := a.followGoGet(ctx, r, dir, changes); err != nil {
		return nil, settled, err
	}
	tidied, err := r.tidy(ctx)
	if err != nil {
		return nil, settled, err
	}
	if !bytes.Equal(tidied, data) {
		if settled, err = a.settleGoMod(ctx, r, gomod, tidied, changes, moves); err != nil {
			return nil, edit.Change{}, err
		}
	}
	sum, err = r.writeSum(ctx, oldSum)
	return sum, settled, err
}

// followGoGet does what go get does with changes' go.mod besides the edits:
// it raises the go line to what the graph of the go.mod on disk needs, and lays
// the requirements out again, which tidy starts from. It refuses a requirement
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
