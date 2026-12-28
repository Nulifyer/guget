package gomod

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// An update planned after one whose raise adds a line to go.mod finds its
// own line and raises on top of it, as when the first had been written.
func TestUpdateVersionAfterAnAddedLine(t *testing.T) {
	srv := httptest.NewServer(sumProxy{modules: sumUniverse()})
	t.Cleanup(srv.Close)
	ctx := context.Background()
	dir := t.TempDir()
	disk := gomodFile("example.com/m", "1.22", "example.com/f v1.0.0", "example.com/p v1.0.0", "example.com/q v1.0.0")
	writeFiles(t, dir, map[string]string{"go.mod": disk, "main.go": goFile("main", "example.com/f", "example.com/p")})
	a := sumTestAdapter(t, srv.URL)
	project := loadOne(t, dir, "go.mod")

	// f v1.1.0 imports x, which go.mod does not require yet.
	first, err := manifestChange(a.UpdateVersion(ctx, nil, project, depIndex(t, project, "example.com/f"), "v1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if raised := a.Raised(first, "example.com/f"); len(raised) != 1 || !raised[0].Added {
		t.Fatalf("raised %+v, want one added requirement", raised)
	}
	up, err := a.UpdateVersion(ctx, []edit.Change{first}, project, depIndex(t, project, "example.com/p"), "v1.1.0")
	both, err := manifestChange(up, err)
	if err != nil {
		t.Fatal(err)
	}
	if string(both.Before) != disk {
		t.Errorf("planned from:\n%s\nwant the file on disk", both.Before)
	}
	if len(up.Lock) != 1 || up.Lock[0] != (ecosystem.LockMove{Name: "example.com/p", Version: "v1.1.0"}) {
		t.Errorf("Lock = %+v", up.Lock)
	}
	// As text the two edits meet where the requirements they add go.
	alone, err := manifestChange(a.UpdateVersion(ctx, nil, project, depIndex(t, project, "example.com/p"), "v1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, conflicts := edit.Merge([]edit.Change{first, alone}); len(conflicts) != 1 {
		t.Errorf("edit.Merge conflicts %v, want one: this test is about edits it cannot join", conflicts)
	}

	if err := os.WriteFile(filepath.Join(dir, "go.mod"), first.After, 0o644); err != nil {
		t.Fatal(err)
	}
	project = loadOne(t, dir, "go.mod")
	want, err := manifestChange(a.UpdateVersion(ctx, nil, project, depIndex(t, project, "example.com/p"), "v1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if string(both.After) != string(want.After) {
		t.Errorf("go.mod:\n%s\none written, then the other:\n%s", both.After, want.After)
	}
}
