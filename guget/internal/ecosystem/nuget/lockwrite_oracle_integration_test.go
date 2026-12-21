//go:build integration

package nuget

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// oracleImage is the SDK whose restore the lock file scenarios record.
var oracleImage = func() string {
	if image := os.Getenv("GUGET_ORACLE_IMAGE"); image != "" {
		return image
	}
	return "mcr.microsoft.com/dotnet/sdk:11.0"
}()

// TestRecordLockScenariosWithDotnet runs dotnet restore (the .NET SDK in a
// container, through podman) on each lock file scenario against a fake
// feed, before and after its edit, and records the lock files under
// testdata. Set GUGET_ORACLE_RECORD=1 to record; TestWriteLockScenarios
// compares guget with what was recorded.
func TestRecordLockScenariosWithDotnet(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record restore's lock files")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	recordPruneData(t)
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range lockScenarios {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) { recordLockScenario(t, sc) })
	}
}

func recordLockScenario(t *testing.T, sc lockScenario) {
	feed := serveFeed(t, sc.packages)
	dir := t.TempDir()
	work, packages := filepath.Join(dir, "w"), filepath.Join(dir, "packages")
	if err := os.MkdirAll(packages, 0o755); err != nil {
		t.Fatal(err)
	}
	if sc.prior != nil {
		writeWorkspace(t, work, lockScenario{files: sc.prior}, feed, false)
		oracleRestore(t, work, packages, sc)
	}
	writeWorkspace(t, work, sc, feed, false)
	oracleRestore(t, work, packages, sc)
	out := filepath.Join("testdata", "lockwrite", sc.name)
	os.RemoveAll(out)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, lockfile := range sc.lockFiles() {
		copyFile(t, filepath.Join(work, lockfile), recorded(sc, lockfile, 0))
		if sc.assets {
			recordAssets(t, filepath.Join(work, filepath.Dir(lockfile), "obj", "project.assets.json"), recordedAssets(sc, lockfile))
		}
	}
	feed.publish(sc.published)
	writeWorkspace(t, work, sc, feed, true)
	if sc.fails {
		output, err := oracleRun(work, packages, sc)
		if err == nil {
			t.Fatalf("restore after the edit succeeded:\n%s", output)
		}
		var lines []string
		for _, line := range strings.Split(string(output), "\n") {
			if strings.Contains(line, "error NU") {
				lines = append(lines, strings.TrimSpace(line))
			}
		}
		if err := os.WriteFile(filepath.Join(out, "error.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	oracleRestore(t, work, packages, sc)
	for _, lockfile := range sc.lockFiles() {
		copyFile(t, filepath.Join(work, lockfile), recorded(sc, lockfile, 1))
	}
}

func oracleRestore(t *testing.T, work, packages string, sc lockScenario) {
	t.Helper()
	output, err := oracleRun(work, packages, sc)
	if err != nil {
		t.Fatalf("restore: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}

func oracleRun(work, packages string, sc lockScenario) ([]byte, error) {
	var script []string
	for _, p := range sc.restoreProjects() {
		command := "dotnet restore " + p
		if sc.forceEvaluate {
			command += " --force-evaluate"
		}
		script = append(script, command)
	}
	cmd := exec.Command("podman", "run", "--rm", "--network=host",
		"-v", work+":/w:Z", "-v", packages+":/packages:Z", "-w", "/w",
		"-e", "NUGET_PACKAGES=/packages", "-e", "DOTNET_CLI_TELEMETRY_OPTOUT=1", "-e", "DOTNET_NOLOGO=1",
		"-e", "DOTNET_SKIP_FIRST_TIME_EXPERIENCE=1",
		oracleImage, "sh", "-c", strings.Join(script, " && "))
	return cmd.CombinedOutput()
}

// recordAssets keeps the version and project sections of a
// project.assets.json.
func recordAssets(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	kept, err := json.MarshalIndent(map[string]json.RawMessage{"version": doc["version"], "project": doc["project"]}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, append(kept, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// recordPruneData copies the oracle SDK's package pruning data, its
// PrunePackageData folder and the PackageOverrides.txt of its targeting
// packs, to testdata/lockwrite/dotnet, the dotnet the scenarios replay
// with (fakeDotnet).
func recordPruneData(t *testing.T) {
	out, err := filepath.Abs(filepath.Join("testdata", "lockwrite", "dotnet"))
	if err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(out)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `set -e; cd /usr/share/dotnet
for sdk in sdk/*/; do
  [ -f "$sdk/dotnet.dll" ] || continue
  mkdir -p "/out/$sdk"
  [ -d "$sdk/PrunePackageData" ] && cp -r "$sdk/PrunePackageData" "/out/$sdk"
  props="$sdk/Sdks/Microsoft.NET.Sdk/targets/Microsoft.NET.Sdk.props"
  mkdir -p "/out/$(dirname "$props")"; cp "$props" "/out/$props"
done
for f in packs/*.Ref/*/data/PackageOverrides.txt; do
  [ -f "$f" ] || continue
  mkdir -p "/out/$(dirname "$f")"; cp "$f" "/out/$f"
done`
	cmd := exec.Command("podman", "run", "--rm", "-v", out+":/out:Z", oracleImage, "sh", "-c", script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("copying the pruning data: %v\n%s", err, output)
	}
}
