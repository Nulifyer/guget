//go:build !profile

package timing

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// use keeps the compiler from dropping what a benchmark returns.
var use any

func noopCalls(ctx context.Context, u *url.URL) {
	c, sp := Start(ctx, Phase, "phase", "detail")
	sp.Int("n", 1)
	sp.Str("s", "v")
	sp.End()
	b := Begin(Disk, "write", "path")
	b.Child(Disk, "sync", "").End()
	b.End()
	Mark(UI, "frame", "")
	t := Now()
	Since(UI, "action", "title", t)
	MemoHit(c, http.MethodGet, "https://example.com/x", t)
	MemoHitURL(c, http.MethodGet, u, t)
	use = Doer(http.DefaultClient)
	use = Transport(http.DefaultTransport)
}

func TestReleaseAPIAllocatesNothing(t *testing.T) {
	ctx := context.Background()
	u := &url.URL{Host: "example.com"}
	if n := testing.AllocsPerRun(1000, func() { noopCalls(ctx, u) }); n != 0 {
		t.Fatalf("allocs per run = %v, want 0", n)
	}
	if Enabled {
		t.Fatal("Enabled in the release build")
	}
}

func TestReleaseWrappersReturnTheirInput(t *testing.T) {
	c := &http.Client{}
	if d := Doer(c); d != HTTPDoer(c) {
		t.Fatal("Doer wrapped its input")
	}
	if rt := Transport(nil); rt != nil {
		t.Fatal("Transport(nil) is not nil")
	}
	if rt := Transport(http.DefaultTransport); rt != http.DefaultTransport {
		t.Fatal("Transport wrapped its input")
	}
}

func BenchmarkReleaseAPI(b *testing.B) {
	ctx := context.Background()
	u := &url.URL{Host: "example.com"}
	b.ReportAllocs()
	for b.Loop() {
		noopCalls(ctx, u)
	}
}

// recorderSymbols are functions only the profiling build has.
var recorderSymbols = regexp.MustCompile(`internal/timing\.(\(\*recorder\)|\(\*timedBody\)|setupNet|blockDials|replay|record|save|load|storeKey|roundTrip)\b`)

// TestReleaseBinaryHasNoRecorder builds guget as a release does and checks
// the recorder is not in it, and that the profiling build has it, so the
// check would see it.
func TestReleaseBinaryHasNoRecorder(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guget twice")
	}
	dir := t.TempDir()
	build := func(name string, tags ...string) string {
		out := filepath.Join(dir, name)
		args := append([]string{"build", "-o", out}, tags...)
		cmd := exec.Command("go", append(args, "github.com/nulifyer/guget")...)
		if msg, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, msg)
		}
		nm, err := exec.Command("go", "tool", "nm", out).Output()
		if err != nil {
			t.Fatalf("go tool nm: %v", err)
		}
		return string(nm)
	}
	if found := recorderSymbols.FindAllString(build("release"), 5); len(found) > 0 {
		t.Fatalf("release binary holds recorder symbols: %v", found)
	}
	if !recorderSymbols.MatchString(build("profile", "-tags", "profile")) {
		t.Fatal("profiling binary has none of the recorder symbols; the check sees nothing")
	}
}

// TestReleaseBuildsUseNoTags reads how releases are built (GoReleaser, the
// workflows' release checks, build-install): no build tags, so the
// profiling build never ships.
func TestReleaseBuildsUseNoTags(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	read := func(file string) []string {
		data, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if strings.Contains(string(data), "GOFLAGS") {
			t.Errorf("%s sets GOFLAGS", file)
		}
		return strings.Split(string(data), "\n")
	}
	for i, line := range read(".goreleaser.yaml") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "tags:") || strings.Contains(line, "-tags") || strings.Contains(line, "profile") {
			t.Errorf(".goreleaser.yaml:%d: %s", i+1, trimmed)
		}
	}
	for _, file := range []string{".github/workflows/release.yml", ".github/workflows/verify.yml", ".scripts/build-install.sh", ".scripts/build-install.ps1"} {
		builds := 0
		for i, line := range read(file) {
			if !strings.Contains(line, "go build") && !strings.Contains(line, " build -") {
				continue
			}
			builds++
			if strings.Contains(line, "-tags") || strings.Contains(line, "profile") {
				t.Errorf("%s:%d builds with tags: %s", file, i+1, strings.TrimSpace(line))
			}
		}
		if builds == 0 {
			t.Errorf("%s: no go build found; the check reads nothing", file)
		}
	}
}
