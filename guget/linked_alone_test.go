package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
)

// u in one project's view moves that project only, as the user chose, and
// the status warns about the projects linked to it by ProjectReference
// that it leaves lower. The log names them in one line, and says when restore may refuse it.
func TestUpdateInOneProjectWarnsAboutLinkedProjects(t *testing.T) {
	for _, c := range []struct {
		project, want, status, log string
	}{
		{"M", "M 2.0.0, S6 1.0.0, S8 1.0.0, T8 1.0.0",
			"S6.csproj and S8.csproj are linked and stay at 1.0.0; U updates them too",
			"Db: linked to a project updated alone and left at 1.0.0: S6.csproj, S8.csproj; restore may refuse a downgrade"},
		{"S8", "M 1.0.0, S6 1.0.0, S8 4.0.0, T8 1.0.0",
			"M.csproj is linked and stays at 1.0.0; U updates it too",
			"Db: linked to a project updated alone and left at 1.0.0: M.csproj"},
		{"T8", "M 1.0.0, S6 1.0.0, S8 1.0.0, T8 4.0.0", "", ""},
	} {
		t.Run(c.project, func(t *testing.T) {
			saved := logging.Current()
			t.Cleanup(func() { logging.Restore(saved) })
			var logged bytes.Buffer
			logging.SetOutput(&logged)
			logging.SetLevel(logging.LevelInfo)
			m, messages, root := newActionTestAppFiles(t, linkedFiles(), linkedFeed())
			for _, p := range m.eco.projects {
				if filepath.Base(p.project.Manifest) == c.project+".csproj" {
					m.selectProjectByKey(ecoProjectKey(p))
				}
			}
			m.rebuildPackageRows()
			m.focus = focusPackages
			m.selectPackageByName("Db")
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
			status := m.ctx.StatusLine
			finishActionReload(t, m, messages)
			if got := linkedVersionsOf(t, root); got != c.want {
				t.Fatalf("versions %s, want %s; status %q", got, c.want, status)
			}
			if c.status == "" {
				if strings.Contains(status, "linked") || strings.HasPrefix(status, "▲") {
					t.Errorf("status %q warns about linked projects", status)
				}
				return
			}
			if !strings.HasPrefix(status, "▲ Updated Db to") || !strings.Contains(status, c.status) {
				t.Errorf("status %q, want a warning with %q", status, c.status)
			}
			if log := logged.String(); !strings.Contains(log, c.log) {
				t.Errorf("log lacks %q:\n%s", c.log, log)
			}
		})
	}
}

// update PKG --file moves the projects named and warns about the ones
// linked to them that it leaves lower, as u in one project's view does.
func TestUpdateFileWarnsAboutLinkedProjects(t *testing.T) {
	for _, c := range []struct {
		files   []string
		want    string
		warning string
	}{
		{[]string{"M/M.csproj"}, "M 2.0.0, S6 1.0.0, S8 1.0.0, T8 1.0.0",
			"Db: S6.csproj and S8.csproj are linked and stay at 1.0.0; update Db --all updates them too"},
		{[]string{"S8/S8.csproj"}, "M 1.0.0, S6 1.0.0, S8 4.0.0, T8 1.0.0",
			"Db: M.csproj is linked and stays at 1.0.0; update Db --all updates it too"},
		{[]string{"M/M.csproj", "S6/S6.csproj", "S8/S8.csproj"}, "M 2.0.0, S6 2.0.0, S8 2.0.0, T8 1.0.0", ""},
		{[]string{"T8/T8.csproj"}, "M 1.0.0, S6 1.0.0, S8 1.0.0, T8 4.0.0", ""},
	} {
		t.Run(strings.Join(c.files, ","), func(t *testing.T) {
			root := linkedCLIRoot(t, linkedFiles(), linkedFeed())
			// The workspace is opened through a symlink, as a macOS temp
			// folder is (/var is /private/var): the plan names files by
			// their resolved path, the scan by the path given.
			workspace := filepath.Join(t.TempDir(), "ws")
			if err := os.Symlink(root, workspace); err != nil {
				workspace = root
			}
			args := []string{"update", "Db", "--latest", "--project", workspace, "--format", "json"}
			for _, file := range c.files {
				args = append(args, "--file", file)
			}
			code, stdout, stderr := runHermetic(t, args...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := linkedVersionsOf(t, root); got != c.want {
				t.Fatalf("versions %s, want %s\nstdout=%s", got, c.want, stdout)
			}
			var found []string
			for _, w := range decodePlan(t, stdout).Warnings {
				if strings.Contains(w, "linked") {
					found = append(found, w)
				}
			}
			if c.warning == "" {
				if len(found) > 0 {
					t.Fatalf("warnings %q", found)
				}
				return
			}
			if len(found) != 1 || found[0] != c.warning || !strings.Contains(stderr, c.warning) {
				t.Fatalf("warnings %q, want %q\nstderr=%s", found, c.warning, stderr)
			}
		})
	}
}
