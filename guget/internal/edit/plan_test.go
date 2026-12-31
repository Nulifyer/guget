package edit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/atomicfile"
)

func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func planPair(t *testing.T) (Plan, string, string) {
	t.Helper()
	// Resolved temp dirs (macOS's is reached through /var), so the paths
	// the plan reports are the files it writes; aliases have their own test.
	first, second := filepath.Join(resolvedTempDir(t), "A shared packages.props"), filepath.Join(resolvedTempDir(t), "B-世界.csproj")
	var changes []Change
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		change, err := ReadChange(path, []byte("guget"))
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, change)
	}
	plan, err := NewPlan(changes...)
	if err != nil {
		t.Fatal(err)
	}
	return plan, plan.Paths()[0], plan.Paths()[1]
}

func TestApplyPreservesExternalEditAfterPreflight(t *testing.T) {
	plan, first, second := planPair(t)
	result, err := plan.apply(func(path string, data []byte, mode os.FileMode) error {
		if path == first && string(data) == "guget" {
			if err := os.WriteFile(second, []byte("external"), 0o600); err != nil {
				return err
			}
		}
		return os.WriteFile(path, data, mode)
	})
	if !errors.Is(err, ErrStale) || len(result.Conflicting) != 1 || result.Conflicting[0] != second {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	if len(result.RolledBack) != 1 || result.RolledBack[0] != first || len(result.Unrecovered) != 0 {
		t.Fatalf("recovery = %+v", result)
	}
	for path, want := range map[string]string{first: "old", second: "external"} {
		data, readErr := os.ReadFile(path)
		if readErr != nil || string(data) != want {
			t.Fatalf("%s contents = %q, error = %v", path, data, readErr)
		}
	}
}

func TestRollbackPreservesExternalEdit(t *testing.T) {
	plan, first, second := planPair(t)
	failure := errors.New("injected B failure")
	result, err := plan.apply(func(path string, data []byte, mode os.FileMode) error {
		if path == second {
			if err := os.WriteFile(first, []byte("external"), 0o600); err != nil {
				return err
			}
			return failure
		}
		return os.WriteFile(path, data, mode)
	})
	if !errors.Is(err, failure) || !errors.Is(err, ErrStale) {
		t.Fatalf("error = %v, want apply failure and rollback conflict", err)
	}
	if len(result.RolledBack) != 0 || len(result.Unrecovered) != 1 || result.Unrecovered[0] != first || len(result.Conflicting) != 1 || result.Conflicting[0] != first {
		t.Fatalf("result = %+v", result)
	}
	data, _ := os.ReadFile(first)
	if string(data) != "external" {
		t.Fatalf("external revision overwritten: %q", data)
	}
}

func TestRollbackRechecksOnRetry(t *testing.T) {
	plan, first, second := planPair(t)
	failure := errors.New("injected B failure")
	result, err := plan.applyChecked(context.Background(), func(path string, data []byte, mode os.FileMode, check func() error) error {
		if err := check(); err != nil {
			return err
		}
		if path == second {
			return failure
		}
		if string(data) == "old" {
			// Rollback's first check succeeds. An editor saves before the next
			// attempt; the same revision callback must reject that retry.
			if err := os.WriteFile(path, []byte("external"), mode); err != nil {
				return err
			}
			return check()
		}
		return os.WriteFile(path, data, mode)
	})
	if !errors.Is(err, failure) || !errors.Is(err, ErrStale) || len(result.Unrecovered) != 1 || result.Unrecovered[0] != first {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	data, _ := os.ReadFile(first)
	if string(data) != "external" {
		t.Fatalf("rollback retry overwrote external revision: %q", data)
	}
}

func TestCancellationRollsBackCommittedFiles(t *testing.T) {
	plan, first, second := planPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result, err := plan.applyChecked(ctx, func(path string, data []byte, mode os.FileMode, check func() error) error {
		if err := check(); err != nil {
			return err
		}
		if path == first && string(data) == "guget" {
			cancel()
		}
		return os.WriteFile(path, data, mode)
	})
	if !errors.Is(err, context.Canceled) || len(result.RolledBack) != 1 || len(result.Unrecovered) != 0 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	for _, path := range []string{first, second} {
		data, _ := os.ReadFile(path)
		if string(data) != "old" {
			t.Fatalf("contents after cancellation = %q", data)
		}
	}
}

func TestPlanUsesResolvedSymlinkOwner(t *testing.T) {
	root := t.TempDir()
	owner, alias := filepath.Join(root, "owner.props"), filepath.Join(root, "alias.props")
	if err := os.WriteFile(owner, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(owner, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	change, err := ReadChange(alias, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewPlan(change)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.ApplyContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Lstat(alias)
	data, _ := os.ReadFile(owner)
	if info.Mode()&os.ModeSymlink == 0 || string(data) != "new" {
		t.Fatalf("alias mode = %v, owner contents = %q", info.Mode(), data)
	}
	second, _ := ReadChange(owner, []byte("other"))
	if _, err := NewPlan(change, second); err == nil {
		t.Fatal("accepted duplicate symlink owner")
	}
}

func TestNewPlanRejectsDuplicateHardLinkOwners(t *testing.T) {
	root := t.TempDir()
	owner, alias := filepath.Join(root, "owner.props"), filepath.Join(root, "alias.props")
	if err := os.WriteFile(owner, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(owner, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	first, _ := ReadChange(owner, []byte("new"))
	second, _ := ReadChange(alias, []byte("other"))
	if _, err := NewPlan(first, second); err == nil {
		t.Fatal("accepted duplicate hard-link owner")
	}
}

func TestPlanReportsRemovedOwnerAsConflict(t *testing.T) {
	plan, first, _ := planPair(t)
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	result, err := plan.ApplyContext(context.Background())
	if !errors.Is(err, ErrStale) || len(result.Conflicting) != 1 || result.Conflicting[0] != first || len(result.Changed) != 0 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
}

func TestPlanRefusesStaleFileBeforeWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "App.csproj")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	change, err := ReadChange(path, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewPlan(change)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("external"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.ApplyContext(context.Background()); !errors.Is(err, ErrStale) {
		t.Fatalf("Apply error = %v, want ErrStale", err)
	}
	data, _ := os.ReadFile(path)
	if got := string(data); got != "external" {
		t.Fatalf("contents = %q, want external edit preserved", got)
	}
}

func TestPlanRollsBackWriteThatFailedAfterReplace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "App.csproj")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	change, _ := ReadChange(path, []byte("new"))
	plan, err := NewPlan(change)
	if err != nil {
		t.Fatal(err)
	}
	path = plan.Paths()[0]
	writes := 0
	result, err := plan.apply(func(path string, data []byte, mode os.FileMode) error {
		writes++
		if writeErr := os.WriteFile(path, data, mode); writeErr != nil {
			return writeErr
		}
		if writes == 1 {
			return atomicfile.ErrAfterReplace
		}
		return nil
	})
	if !errors.Is(err, atomicfile.ErrAfterReplace) {
		t.Fatalf("error = %v, want ErrAfterReplace", err)
	}
	if len(result.Changed) != 1 || result.Changed[0] != path {
		t.Fatalf("Changed = %v, want [%s]", result.Changed, path)
	}
	if len(result.RolledBack) != 1 || result.RolledBack[0] != path {
		t.Fatalf("RolledBack = %v", result.RolledBack)
	}
	data, _ := os.ReadFile(path)
	if got := string(data); got != "old" {
		t.Fatalf("contents = %q, want old", got)
	}
}

func TestPlanReportsReplacedFileWhenRollbackFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "App.csproj")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	change, err := ReadChange(path, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewPlan(change)
	if err != nil {
		t.Fatal(err)
	}
	path = plan.Paths()[0]
	rollbackErr := errors.New("injected rollback failure")
	writes := 0
	result, err := plan.apply(func(path string, data []byte, mode os.FileMode) error {
		writes++
		if writes > 1 {
			return rollbackErr
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			return err
		}
		return atomicfile.ErrAfterReplace
	})
	if !errors.Is(err, atomicfile.ErrAfterReplace) || !errors.Is(err, rollbackErr) {
		t.Fatalf("error = %v, want replacement and rollback errors", err)
	}
	if len(result.Changed) != 1 || result.Changed[0] != path || len(result.RolledBack) != 0 {
		t.Fatalf("result = %+v", result)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "new" {
		t.Fatalf("contents = %q, err = %v", data, err)
	}
}

func TestPlanRollsBackEarlierFiles(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "Directory.Packages.props")
	second := filepath.Join(dir, "App.csproj")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	firstChange, _ := ReadChange(first, []byte("first-new"))
	secondChange, _ := ReadChange(second, []byte("second-new"))
	plan, err := NewPlan(firstChange, secondChange)
	if err != nil {
		t.Fatal(err)
	}
	first, second = plan.Paths()[0], plan.Paths()[1]
	writes := 0
	result, err := plan.apply(func(path string, data []byte, mode os.FileMode) error {
		writes++
		if writes == 2 {
			return errors.New("injected failure")
		}
		return os.WriteFile(path, data, mode)
	})
	if err == nil {
		t.Fatal("expected apply failure")
	}
	if len(result.RolledBack) != 1 || result.RolledBack[0] != first {
		t.Fatalf("RolledBack = %v, want [%s]", result.RolledBack, first)
	}
	data, _ := os.ReadFile(first)
	if got := string(data); got != "old" {
		t.Fatalf("first contents = %q, want rollback", got)
	}
	// The failed write left the second file as it was.
	data, _ = os.ReadFile(second)
	if got := string(data); got != "old" {
		t.Fatalf("second contents = %q, want it unchanged", got)
	}
}

func TestNewPlanRejectsDuplicateTargets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "App.csproj")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	change, _ := ReadChange(path, []byte("new"))
	if _, err := NewPlan(change, change); err == nil {
		t.Fatal("expected duplicate-target error")
	}
}

func TestApplyContextBufferedWritesAndRefusesStaleFiles(t *testing.T) {
	plan, first, second := planPair(t)
	if result, err := plan.ApplyContextBuffered(context.Background()); err != nil || len(result.Changed) != 2 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	for _, path := range []string{first, second} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "guget" {
			t.Fatalf("%s contents = %q, error = %v", path, data, err)
		}
	}
	stale, first, _ := planPair(t)
	if err := os.WriteFile(first, []byte("external"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := stale.ApplyContextBuffered(context.Background()); !errors.Is(err, ErrStale) {
		t.Fatalf("error = %v, want ErrStale", err)
	}
	if data, _ := os.ReadFile(first); string(data) != "external" {
		t.Fatalf("external edit overwritten: %q", data)
	}
}

// isolateLocks keeps the owner lock files a test's plan takes out of the
// user's cache folder.
func isolateLocks(t *testing.T) {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	t.Setenv("LocalAppData", cache)
}

func TestPlanDeletesFilesAndFoldersLeftEmpty(t *testing.T) {
	isolateLocks(t)
	root := t.TempDir()
	manifest := filepath.Join(root, "libman.json")
	kept := filepath.Join(root, "wwwroot", "lib", "keep.txt")
	deleted := []string{
		filepath.Join(root, "wwwroot", "lib", "jquery", "dist", "jquery.js"),
		filepath.Join(root, "wwwroot", "lib", "jquery", "jquery.min.js"),
	}
	for _, path := range append([]string{manifest, kept}, deleted...) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	edit, err := ReadChange(manifest, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	changes := []Change{edit}
	for _, path := range deleted {
		// The files are empty: a deletion is kept although Before equals
		// After.
		change, err := NewDeletion(path, root)
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, change)
	}
	plan, err := NewPlan(changes...)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Len() != 3 {
		t.Fatalf("plan has %d changes, want 3", plan.Len())
	}
	result, err := plan.ApplyContext(context.Background())
	if err != nil || len(result.Changed) != 3 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(root, "wwwroot", "lib", "jquery")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the emptied library folder is still there: %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a folder holding another file was removed: %v", err)
	}
	if data, _ := os.ReadFile(manifest); string(data) != "{}" {
		t.Errorf("manifest = %q", data)
	}
}

func TestPlanRestoresDeletedFileOnRollback(t *testing.T) {
	isolateLocks(t)
	root := t.TempDir()
	deleted := filepath.Join(root, "lib", "a", "a.js")
	other := filepath.Join(root, "App.csproj")
	if err := os.MkdirAll(filepath.Dir(deleted), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(deleted, []byte("library"), 0o640)
	os.WriteFile(other, []byte("old"), 0o644)
	deletion, err := NewDeletion(deleted, root)
	if err != nil {
		t.Fatal(err)
	}
	write, _ := ReadChange(other, []byte("new"))
	plan, err := NewPlan(deletion, write)
	if err != nil {
		t.Fatal(err)
	}
	result, err := plan.apply(func(path string, data []byte, mode os.FileMode) error {
		if string(data) == "new" {
			return errors.New("injected failure")
		}
		return os.WriteFile(path, data, mode)
	})
	if err == nil || len(result.RolledBack) != 1 || len(result.Unrecovered) != 0 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	data, err := os.ReadFile(deleted)
	if err != nil || string(data) != "library" {
		t.Fatalf("deleted file after rollback = %q, %v", data, err)
	}
}

func TestDeletionRefusesALinkAndAFileThatChanged(t *testing.T) {
	isolateLocks(t)
	root := t.TempDir()
	target := filepath.Join(root, "target.js")
	os.WriteFile(target, []byte("x"), 0o644)
	link := filepath.Join(root, "link.js")
	if err := os.Symlink(target, link); err == nil {
		if _, err := NewDeletion(link, root); err == nil {
			t.Error("a symbolic link was planned for deletion")
		}
	}
	change, err := NewDeletion(target, root)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewPlan(change)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(target, []byte("edited"), 0o644)
	if _, err := plan.ApplyContext(context.Background()); !errors.Is(err, ErrStale) {
		t.Fatalf("error = %v, want ErrStale", err)
	}
	if data, _ := os.ReadFile(target); string(data) != "edited" {
		t.Errorf("an edited file was deleted: %q", data)
	}
}

// A folder in the project that links elsewhere must not let a deletion
// reach outside the project.
func TestDeletionRefusesAFileOutsideThroughALinkedFolder(t *testing.T) {
	isolateLocks(t)
	project, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "jquery.js")
	os.WriteFile(victim, []byte("keep me"), 0o644)
	if err := os.MkdirAll(filepath.Join(project, "wwwroot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(project, "wwwroot", "lib")); err != nil {
		t.Skip("cannot create symlinks:", err)
	}
	change, err := NewDeletion(filepath.Join(project, "wwwroot", "lib", "jquery.js"), project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPlan(change); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("NewPlan error = %v, want a refusal", err)
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep me" {
		t.Errorf("the outside file changed: %q", data)
	}
}

func TestPlanCreatesAFileAndDeletesItOnRollback(t *testing.T) {
	isolateLocks(t)
	root := resolvedTempDir(t)
	created := filepath.Join(root, "libman.json")
	other := filepath.Join(root, "App.csproj")
	os.WriteFile(other, []byte("old"), 0o644)
	creation, err := NewCreation(created, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	write, _ := ReadChange(other, []byte("new"))
	plan, err := NewPlan(creation, write)
	if err != nil {
		t.Fatal(err)
	}
	result, err := plan.apply(func(path string, data []byte, mode os.FileMode) error {
		if string(data) == "new" {
			return errors.New("injected failure")
		}
		return os.WriteFile(path, data, mode)
	})
	if err == nil || len(result.RolledBack) != 1 || len(result.Unrecovered) != 0 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	if _, err := os.Stat(created); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created file after rollback: %v", err)
	}

	plan, err = NewPlan(creation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.ApplyContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(created); err != nil || string(data) != "{}" {
		t.Fatalf("created = %q, %v", data, err)
	}
	// A second creation of the same file finds it there.
	if _, err := plan.ApplyContext(context.Background()); !errors.Is(err, ErrStale) {
		t.Fatalf("second creation: %v", err)
	}
	if _, err := NewCreation(created, []byte("{}")); !errors.Is(err, ErrStale) {
		t.Fatalf("NewCreation over a file: %v", err)
	}
}

// A creation with folders makes the missing ones, also one that a deletion
// before it leaves empty and removes. A rollback takes them away again.
func TestPlanCreatesFolders(t *testing.T) {
	isolateLocks(t)
	root := resolvedTempDir(t)
	old, other := filepath.Join(root, "Scripts", "a-1.js"), filepath.Join(root, "App.csproj")
	mustWrite := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(old, "1")
	mustWrite(other, "old")
	deep := filepath.Join(root, "Scripts", "esm", "x", "b.js")
	if _, err := NewCreation(deep, nil); err == nil {
		t.Error("NewCreation in a missing folder")
	}
	var changes []Change
	for _, plan := range []func() (Change, error){
		func() (Change, error) { return NewDeletion(old, root) },
		func() (Change, error) { return NewCreationWithFolders(deep, []byte("b")) },
		func() (Change, error) {
			return NewCreationWithFolders(filepath.Join(root, "Scripts", "a-2.js"), []byte("2"))
		},
		func() (Change, error) { return ReadChange(other, []byte("new")) },
	} {
		change, err := plan()
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, change)
	}
	plan, err := NewPlan(changes...)
	if err != nil {
		t.Fatal(err)
	}
	result, err := plan.apply(func(path string, data []byte, mode os.FileMode) error {
		if string(data) == "new" {
			return errors.New("injected failure")
		}
		return os.WriteFile(path, data, mode)
	})
	if err == nil || len(result.RolledBack) != 3 || len(result.Unrecovered) != 0 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	if entries, err := os.ReadDir(filepath.Join(root, "Scripts")); err != nil || len(entries) != 1 || entries[0].Name() != "a-1.js" {
		t.Fatalf("after the rollback: %v, %v", entries, err)
	}
	if _, err := plan.ApplyContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(deep); err != nil || string(data) != "b" {
		t.Fatalf("created = %q, %v", data, err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the deleted file: %v", err)
	}
}
