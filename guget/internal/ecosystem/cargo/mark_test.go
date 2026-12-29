package cargo

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv/osvtest"
)

func TestMarkVersions(t *testing.T) {
	line := func(version, rust string) string {
		return `{"name":"log","vers":"` + version + `","deps":[],"cksum":"00","yanked":false,"rust_version":"` + rust + `"}` + "\n"
	}
	_, srv := newFakeIndex(t, map[string]string{"log": line("0.4.0", "1.50") + line("0.4.1", "1.60") + line("0.5.0", "1.80")})
	mark := func(t *testing.T, fake *osvtest.Fake, config string, declared bool) ecosystem.PackageInfo {
		t.Helper()
		root := writeTree(t, map[string]string{
			"Cargo.toml":         "[package]\nname = \"p\"\nrust-version = \"1.70\"\n\n[dependencies]\nlog = \"0.4\"\n",
			"Cargo.lock":         "version = 3\n\n[[package]]\nname = \"log\"\nversion = \"0.4.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n",
			".cargo/config.toml": config,
		})
		a := newTestAdapter(t, Options{Index: srv.URL + "/", API: srv.URL + "/", OSV: fake.Client})
		projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
		info, err := a.Package(context.Background(), projects[0], "log")
		if err != nil {
			t.Fatal(err)
		}
		dep := projects[0].Dependencies[0]
		if !declared {
			dep = ecosystem.Dependency{Name: info.Name, Source: info.Source}
		}
		return a.MarkVersions(context.Background(), projects[0], dep, info)
	}
	// An unmaintained crate is not a vulnerable one.
	records := []string{osvtest.Record("RUSTSEC-1", "crates.io", "log", "0", "0.4.1"), osvtest.Informational("RUSTSEC-2", "crates.io", "log")}
	mirror := "[source.crates-io]\nreplace-with = \"mirror\"\n\n[source.mirror]\nregistry = \"sparse+" + srv.URL + "/\"\n"
	for _, declared := range []bool{true, false} {
		fake := osvtest.New(t, records...)
		info := mark(t, fake, "", declared)
		if got, want := osvtest.Marks(info.Versions), "0.5.0✗ 0.4.1✓ 0.4.0▲✓"; got != want || info.AdvisoryErr != "" {
			t.Errorf("declared %v: marked %q (%s), want %q", declared, got, info.AdvisoryErr, want)
		}
		if got := osvtest.Reason(info.Versions, "0.5.0"); !strings.HasPrefix(got, "0.5.0 needs Rust 1.80, but ") {
			t.Errorf("reason %q", got)
		}
		if got := fake.Asked(); !slices.Equal(got, []string{"crates.io:log"}) {
			t.Errorf("OSV was asked %q", got)
		}

		fake = osvtest.New(t, records...)
		info = mark(t, fake, mirror, declared)
		if got := fake.Asked(); len(got) != 0 || !ecosystem.Deliberate(info.AdvisoryErr) || strings.Contains(osvtest.Marks(info.Versions), "▲") {
			t.Errorf("private crate: OSV was asked %q; %q, %s", got, info.AdvisoryErr, osvtest.Marks(info.Versions))
		}
	}
	info := mark(t, osvtest.Down(t), "", true)
	if got := osvtest.Marks(info.Versions); info.AdvisoryErr == "" || ecosystem.Deliberate(info.AdvisoryErr) || got != "0.5.0✗ 0.4.1✓ 0.4.0✓" {
		t.Errorf("OSV down: %q, %s", info.AdvisoryErr, got)
	}
}
