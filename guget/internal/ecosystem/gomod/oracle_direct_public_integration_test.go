//go:build integration && realrepos

package gomod

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// TestOracleDirectPublic compares guget with the go command on public
// modules fetched from their repositories over the network
// (GOPROXY=direct). It runs only when GUGET_GO_DIRECT_PUBLIC=1;
// GUGET_GO_DIRECT_MODULES, space-separated, overrides the modules.
func TestOracleDirectPublic(t *testing.T) {
	if os.Getenv("GUGET_GO_DIRECT_PUBLIC") != "1" {
		t.Skip("set GUGET_GO_DIRECT_PUBLIC=1 to reach public repositories")
	}
	for _, tool := range []string{"git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	paths := strings.Fields(os.Getenv("GUGET_GO_DIRECT_MODULES"))
	if len(paths) == 0 {
		paths = []string{
			"github.com/google/uuid",                  // github.com, plain tags
			"golang.org/x/mod",                        // go-get meta to go.googlesource.com
			"gopkg.in/yaml.v3",                        // gopkg.in, .v3 suffix
			"github.com/go-chi/chi/v5",                // major suffix, tags at the root
			"github.com/aws/aws-sdk-go-v2/service/s3", // a module in a subdirectory
			"github.com/russross/blackfriday",         // +incompatible versions dropped (golang.org/issue/34189)
			"github.com/docker/docker",                // +incompatible versions only
		}
	}
	g := newGoTool(t, "direct")
	dir := writeTree(t, map[string]string{"go.mod": "module example.com/app\n\ngo 1.21\n"})
	a := New(Options{Env: envOf(map[string]string{"GOPROXY": "direct", DirectEnv: "1", "HOME": t.TempDir()}),
		OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	compareDirect(t, a, g, dir, []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}, paths)
}
