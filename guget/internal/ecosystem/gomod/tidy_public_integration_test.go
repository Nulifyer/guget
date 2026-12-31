//go:build integration

package gomod

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// publicCase is an edit of a module that imports public ones.
type publicCase struct {
	name string
	// goVersion and requires are the go.mod before the first go mod tidy.
	goVersion string
	requires  []string
	files     map[string]string
	// mod rewrites go.mod, and later the files, before the edits.
	mod   func(string) string
	later map[string]string
	edits []tidyEdit
	// get is one go get in place of one for each of edits, without those of
	// requirements that go mod tidy drops.
	get string
	why string // guget's reason to leave it, or ""
}

const goProxy = "https://proxy.golang.org"

var publicCases = []publicCase{
	{name: "single", goVersion: "1.21", requires: []string{"github.com/spf13/cobra v1.8.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/cobra")},
		edits: []tidyEdit{{"github.com/spf13/cobra", "v1.8.1"}}},
	{name: "test-only", goVersion: "1.21", requires: []string{"github.com/stretchr/testify v1.8.4"},
		files: map[string]string{"main.go": goFile("main"), "main_test.go": goFile("main", "github.com/stretchr/testify/require")},
		edits: []tidyEdit{{"github.com/stretchr/testify", "v1.9.0"}}},
	{name: "bulk", goVersion: "1.21", requires: []string{"github.com/spf13/cobra v1.7.0", "golang.org/x/text v0.13.0", "github.com/stretchr/testify v1.8.1", "google.golang.org/grpc v1.58.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/cobra", "golang.org/x/text/language", "google.golang.org/grpc"), "main_test.go": goFile("main", "github.com/stretchr/testify/assert")},
		edits: []tidyEdit{{"github.com/spf13/cobra", "v1.9.1"}, {"golang.org/x/text", "v0.21.0"}, {"github.com/stretchr/testify", "v1.10.0"}, {"google.golang.org/grpc", "v1.67.1"}}},
	{name: "go-line", goVersion: "1.21", requires: []string{"google.golang.org/grpc v1.60.0"},
		files: map[string]string{"main.go": goFile("main", "google.golang.org/grpc")},
		edits: []tidyEdit{{"google.golang.org/grpc", "v1.72.0"}}},
	{name: "go-line-toolchain", goVersion: "1.21", requires: []string{"golang.org/x/crypto v0.17.0"},
		files: map[string]string{"main.go": goFile("main", "golang.org/x/crypto/ssh")},
		mod: func(s string) string {
			return strings.Replace(s, "\ngo 1.21\n", "\ngo 1.21\n\ntoolchain go1.22.3\n", 1)
		},
		edits: []tidyEdit{{"golang.org/x/crypto", "v0.36.0"}}},
	{name: "lowered", goVersion: "1.21", requires: []string{"golang.org/x/text v0.20.0", "github.com/spf13/pflag v1.0.5"},
		files: map[string]string{"main.go": goFile("main", "golang.org/x/text/language", "github.com/spf13/pflag")},
		edits: []tidyEdit{{"golang.org/x/text", "v0.14.0"}}},
	{name: "lowered-grpc", goVersion: "1.21", requires: []string{"google.golang.org/grpc v1.65.0"},
		files: map[string]string{"main.go": goFile("main", "google.golang.org/grpc")},
		edits: []tidyEdit{{"google.golang.org/grpc", "v1.60.0"}}},
	{name: "removed", goVersion: "1.21", requires: []string{"github.com/spf13/cobra v1.8.0", "github.com/google/uuid v1.6.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/cobra"), "id.go": goFile("main", "github.com/google/uuid")},
		later: map[string]string{"id.go": ""},
		edits: []tidyEdit{{"github.com/google/uuid", "none"}}},
	{name: "removed-with-its-own", goVersion: "1.21", requires: []string{"github.com/spf13/cobra v1.8.0", "github.com/google/uuid v1.6.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/cobra"), "id.go": goFile("main", "github.com/google/uuid")},
		later: map[string]string{"main.go": goFile("main")},
		edits: []tidyEdit{{"github.com/spf13/cobra", "none"}}},
	{name: "unused", goVersion: "1.21", requires: []string{"go.uber.org/zap v1.26.0", "github.com/google/uuid v1.5.0"},
		files: map[string]string{"main.go": goFile("main", "go.uber.org/zap"), "id.go": goFile("main", "github.com/google/uuid")},
		later: map[string]string{"id.go": ""},
		edits: []tidyEdit{{"go.uber.org/zap", "v1.27.0"}}},
	{name: "missing-indirect", goVersion: "1.21", requires: []string{"github.com/prometheus/client_golang v1.19.0", "github.com/google/uuid v1.5.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/prometheus/client_golang/prometheus", "github.com/google/uuid")},
		mod:   withoutLines("github.com/prometheus/common", "github.com/beorn7/perks"),
		edits: []tidyEdit{{"github.com/google/uuid", "v1.6.0"}}},
	{name: "missing-indirect-update", goVersion: "1.21", requires: []string{"github.com/prometheus/client_golang v1.19.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/prometheus/client_golang/prometheus/promhttp")},
		mod:   withoutLines("github.com/prometheus/common", "golang.org/x/sys"),
		edits: []tidyEdit{{"github.com/prometheus/client_golang", "v1.20.5"}}},
	{name: "build-tags", goVersion: "1.21", requires: []string{"golang.org/x/sys v0.15.0", "github.com/fsnotify/fsnotify v1.7.0", "github.com/stretchr/testify v1.8.4"},
		files: map[string]string{"main.go": goFile("main", "github.com/fsnotify/fsnotify"), "main_windows.go": goFile("main", "golang.org/x/sys/windows"),
			"it_test.go": "//go:build integration\n\n" + goFile("main", "github.com/stretchr/testify/assert"), "gen.go": "//go:build ignore\n\n" + goFile("main", "golang.org/x/tools/go/packages")},
		edits: []tidyEdit{{"golang.org/x/sys", "v0.28.0"}, {"github.com/fsnotify/fsnotify", "v1.8.0"}}},
	{name: "transitive", goVersion: "1.21", requires: []string{"google.golang.org/grpc v1.60.0"},
		files: map[string]string{"main.go": goFile("main", "google.golang.org/grpc")},
		edits: []tidyEdit{{"golang.org/x/net", "v0.33.0"}}},
	{name: "added", goVersion: "1.21", requires: []string{"github.com/spf13/cobra v1.8.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/cobra")},
		later: map[string]string{"zap.go": goFile("main", "go.uber.org/zap")},
		edits: []tidyEdit{{"go.uber.org/zap", "v1.27.0"}}},
	{name: "gin", goVersion: "1.21", requires: []string{"github.com/gin-gonic/gin v1.9.1"},
		files: map[string]string{"main.go": goFile("main", "github.com/gin-gonic/gin")},
		edits: []tidyEdit{{"github.com/gin-gonic/gin", "v1.10.0"}}},
	{name: "viper", goVersion: "1.21", requires: []string{"github.com/spf13/viper v1.18.2", "github.com/spf13/cobra v1.8.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/viper", "github.com/spf13/cobra")},
		edits: []tidyEdit{{"github.com/spf13/viper", "v1.20.0"}}},
	{name: "viper-bulk", goVersion: "1.21", requires: []string{"github.com/spf13/viper v1.10.0", "github.com/spf13/cobra v1.4.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/viper", "github.com/spf13/cobra")},
		edits: []tidyEdit{{"github.com/spf13/cobra", "v1.10.2"}, {"github.com/spf13/viper", "v1.20.1"}, {"github.com/fsnotify/fsnotify", "v1.9.0"}, {"github.com/inconshreveable/mousetrap", "v1.1.0"},
			{"github.com/magiconair/properties", "v1.19.0"}, {"github.com/mitchellh/mapstructure", "v1.5.0"}, {"github.com/pelletier/go-toml", "v1.9.5"}, {"github.com/spf13/afero", "v1.12.0"},
			{"github.com/spf13/cast", "v1.11.0"}, {"github.com/spf13/pflag", "v1.1.0"}, {"github.com/subosito/gotenv", "v1.6.0"}, {"golang.org/x/sys", "v0.30.0"}, {"golang.org/x/text", "v0.22.0"}, {"gopkg.in/ini.v1", "v1.68.0"}},
		get: "github.com/spf13/cobra@v1.10.2 github.com/spf13/viper@v1.20.1 github.com/fsnotify/fsnotify@v1.9.0 github.com/inconshreveable/mousetrap@v1.1.0 github.com/spf13/afero@v1.12.0 github.com/spf13/cast@v1.11.0 github.com/spf13/pflag@v1.1.0 github.com/subosito/gotenv@v1.6.0 golang.org/x/sys@v0.30.0 golang.org/x/text@v0.22.0"},
	{name: "go-1.20-bulk", goVersion: "1.20", requires: []string{"golang.org/x/text v0.3.7", "github.com/stretchr/testify v1.8.0"},
		files: map[string]string{"main.go": goFile("main", "golang.org/x/text/language"), "main_test.go": goFile("main", "github.com/stretchr/testify/assert")},
		edits: []tidyEdit{{"golang.org/x/text", "v0.22.0"}, {"github.com/stretchr/testify", "v1.10.0"}}},
	{name: "go-1.19-grpc", goVersion: "1.19", requires: []string{"google.golang.org/grpc v1.50.0"},
		files: map[string]string{"main.go": goFile("main", "google.golang.org/grpc")},
		edits: []tidyEdit{{"google.golang.org/grpc", "v1.64.0"}}},
	{name: "go-1.17-crypto", goVersion: "1.17", requires: []string{"golang.org/x/crypto v0.1.0"},
		files: map[string]string{"main.go": goFile("main", "golang.org/x/crypto/ssh")},
		edits: []tidyEdit{{"golang.org/x/crypto", "v0.31.0"}}},
	{name: "go-1.17-cobra", goVersion: "1.17", requires: []string{"github.com/spf13/cobra v1.4.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/cobra")},
		edits: []tidyEdit{{"github.com/spf13/cobra", "v1.6.1"}}},
	{name: "go-1.18-testify", goVersion: "1.18", requires: []string{"github.com/stretchr/testify v1.8.0"},
		files: map[string]string{"main.go": goFile("main"), "main_test.go": goFile("main", "github.com/stretchr/testify/require")},
		edits: []tidyEdit{{"github.com/stretchr/testify", "v1.10.0"}}},
	{name: "removed-needed", goVersion: "1.21", requires: []string{"github.com/spf13/cobra v1.8.0", "github.com/spf13/pflag v1.0.6"},
		files: map[string]string{"main.go": goFile("main", "github.com/spf13/cobra"), "flag.go": goFile("main", "github.com/spf13/pflag")},
		later: map[string]string{"flag.go": ""},
		edits: []tidyEdit{{"github.com/spf13/pflag", "none"}}},
	{name: "pgx-go-1.27", goVersion: "1.27", requires: []string{"github.com/jackc/pgx/v5 v5.5.0", "github.com/stretchr/testify v1.8.4"},
		files: map[string]string{"main.go": goFile("main", "github.com/jackc/pgx/v5/pgxpool"), "main_test.go": goFile("main", "github.com/stretchr/testify/suite")},
		edits: []tidyEdit{{"github.com/jackc/pgx/v5", "v5.7.1"}, {"github.com/stretchr/testify", "v1.10.0"}}},
	{name: "tool", goVersion: "1.24", requires: []string{"golang.org/x/tools v0.29.0", "github.com/google/uuid v1.5.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/google/uuid")},
		mod: func(s string) string {
			return s + "\nrequire golang.org/x/tools v0.29.0\n\ntool golang.org/x/tools/cmd/stringer\n"
		},
		edits: []tidyEdit{{"github.com/google/uuid", "v1.6.0"}}},
	{name: "no-module", goVersion: "1.21", requires: []string{"github.com/google/uuid v1.5.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/google/uuid")},
		later: map[string]string{"zap.go": goFile("main", "go.uber.org/zap")},
		edits: []tidyEdit{{"github.com/google/uuid", "v1.6.0"}}, why: "no module in go.mod provides go.uber.org/zap"},
	{name: "logrus-unpruned", goVersion: "1.22", requires: []string{"github.com/sirupsen/logrus v1.8.1", "github.com/pkg/errors v0.9.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/sirupsen/logrus", "github.com/pkg/errors")},
		edits: []tidyEdit{{"github.com/sirupsen/logrus", "v1.9.3"}, {"github.com/pkg/errors", "v0.9.1"}}},
	{name: "otel", goVersion: "1.21", requires: []string{"go.opentelemetry.io/otel v1.24.0", "go.opentelemetry.io/otel/sdk v1.24.0"},
		files: map[string]string{"main.go": goFile("main", "go.opentelemetry.io/otel", "go.opentelemetry.io/otel/sdk/trace")},
		edits: []tidyEdit{{"go.opentelemetry.io/otel/sdk", "v1.33.0"}}},
	{name: "aws", goVersion: "1.21", requires: []string{"github.com/aws/aws-sdk-go-v2/config v1.27.0", "github.com/aws/aws-sdk-go-v2/service/s3 v1.50.0"},
		files: map[string]string{"main.go": goFile("main", "github.com/aws/aws-sdk-go-v2/config", "github.com/aws/aws-sdk-go-v2/service/s3")},
		edits: []tidyEdit{{"github.com/aws/aws-sdk-go-v2/service/s3", "v1.72.0"}}},
}

// withoutLines drops the lines of a go.mod that name paths.
func withoutLines(paths ...string) func(string) string {
	return func(s string) string {
		var out []string
		for _, line := range strings.SplitAfter(s, "\n") {
			drop := false
			for _, p := range paths {
				drop = drop || strings.Contains(line, p+" ")
			}
			if !drop {
				out = append(out, line)
			}
		}
		return strings.Join(out, "")
	}
}

// TestPublicModules compares guget's go.mod and go.sum with those of go get
// for each edit and go mod tidy (go 1.27.5 in a container) on public modules
// from proxy.golang.org, with the hashes guget writes checked by
// sum.golang.org. Set GUGET_ORACLE_PUBLIC=1 to run it.
func TestPublicModules(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_PUBLIC") == "" {
		t.Skip("set GUGET_ORACLE_PUBLIC=1 to compare edits of public modules")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	root := t.TempDir()
	each := func(script string) {
		out, err := goShell(t, root, goProxy, `ls | xargs -P 6 -I{} sh -c 'cd /work/{} && sh ./`+script+` > `+script+`.out 2>&1; echo $? > `+script+`.code'`)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	for _, c := range publicCases {
		dir := filepath.Join(root, c.name)
		writeFiles(t, filepath.Join(dir, "work"), c.files)
		writeFiles(t, dir, map[string]string{"work/go.mod": gomodFile("example.com/main", c.goVersion, c.requires...), "first": "cd work && go mod tidy\n"})
	}
	each("first")
	for _, c := range publicCases {
		dir := filepath.Join(root, c.name)
		if strings.TrimSpace(readFile(t, filepath.Join(dir, "first.code"))) != "0" {
			t.Fatalf("%s: %s", c.name, readFile(t, filepath.Join(dir, "first.out")))
		}
		work := filepath.Join(dir, "work")
		if c.mod != nil {
			writeFiles(t, work, map[string]string{"go.mod": c.mod(readFile(t, filepath.Join(work, "go.mod")))})
		}
		for name, content := range c.later {
			if content == "" {
				os.Remove(filepath.Join(work, name))
			} else {
				writeFiles(t, work, map[string]string{name: content})
			}
		}
		script := "cp -r work tool && cd tool"
		if c.get != "" {
			script += " && go get " + c.get
		}
		for _, e := range c.edits {
			if e.version == "none" {
				script += " && go mod edit -droprequire=" + e.name
			} else if c.get == "" {
				script += " && go get " + e.name + "@" + e.version
			}
		}
		writeFiles(t, dir, map[string]string{"second": script + " && go mod tidy\n"})
	}
	each("second")
	home := t.TempDir()
	a := New(Options{Env: envOf(map[string]string{"GOPROXY": goProxy, "HOME": home, "GOPATH": filepath.Join(home, "gopath"), "GOMODCACHE": filepath.Join(home, "modcache")})})
	for _, c := range publicCases {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(root, c.name)
			mod, sum, settled, why := gugetFiles(t, a, filepath.Join(dir, "work"), c.edits)
			if why != c.why {
				t.Fatalf("left: %q, want %q", why, c.why)
			}
			if why != "" {
				return
			}
			if strings.TrimSpace(readFile(t, filepath.Join(dir, "second.code"))) != "0" {
				t.Fatalf("the go command failed:\n%s", readFile(t, filepath.Join(dir, "second.out")))
			}
			before, tool := readFile(t, filepath.Join(dir, "work", "go.mod")), readFile(t, filepath.Join(dir, "tool", "go.mod"))
			if mod != tool {
				t.Errorf("go.mod before:\n%s\nguget:\n%s\ngo:\n%s", before, mod, tool)
			}
			if d := lineDiff(sum, readFile(t, filepath.Join(dir, "tool", "go.sum"))); d != "" || sum != readFile(t, filepath.Join(dir, "tool", "go.sum")) {
				t.Errorf("go.sum differs:\n%s", d)
			}
			t.Logf("same; tidy rewrote go.mod: %v; %s", settled, lineDiff(before, tool))
		})
	}
}
