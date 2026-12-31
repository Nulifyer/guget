//go:build integration

package configmerge

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestRecord writes the want.xml of each case in testdata with the code of
// nuget.exe, under Mono (through podman, without a network). Set
// GUGET_ORACLE_RECORD=1 and GUGET_NUGET_EXE to a nuget.exe to record; the
// files there are from nuget.exe 8.0.1.
func TestRecord(t *testing.T) {
	nugetExe := os.Getenv("GUGET_NUGET_EXE")
	if os.Getenv("GUGET_ORACLE_RECORD") == "" || nugetExe == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 and GUGET_NUGET_EXE to record NuGet's results")
	}
	cases, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	script := "mcs -r:System.Xml.Linq -out:/tmp/record.exe /cases/record.cs && mono /tmp/record.exe"
	out, err := exec.Command("podman", "run", "--rm", "--pull=never", "--network=none", "-v", cases+":/cases:z", "-v", nugetExe+":/nuget.exe:ro,z", "docker.io/library/mono:6.12", "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
