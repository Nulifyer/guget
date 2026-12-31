//go:build integration

package npm

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

// denoBatch runs deno install in each folder under dir, in one container,
// with the registry base plus the folder's name, or the public one. It leaves ok or failed in
// each folder's status file, and what deno printed in its log.
func denoBatch(t *testing.T, dir, base, flags string) {
	t.Helper()
	registry := ""
	if base != "" {
		registry = " NPM_CONFIG_REGISTRY=" + base + "{}/"
	}
	script := `cd /w; ls | xargs -P 8 -I{} sh -c 'cd /w/{} && export DENO_DIR=/tmp/deno-{}` + registry + ` && if deno install ` + flags + ` >log 2>&1; then echo ok >status; else echo failed >status; fi; rm -rf node_modules /tmp/deno-{}'`
	out, err := exec.Command("podman", "run", "--rm", "--pull=never", "--network=host", "-e", "DENO_NO_UPDATE_CHECK=1", "-v", dir+":/w:Z", oracleDeno, "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestDenoRandomGraphs writes deno.lock for GUGET_ORACLE_RANDOM random
// projects from GUGET_ORACLE_SEED on, and compares it with what deno
// writes. deno install --frozen has to take guget's too.
// GUGET_ORACLE_WORKSPACES makes workspaces of them. With
// GUGET_ORACLE_RECORD the kept ones are recorded.
func TestDenoRandomGraphs(t *testing.T) {
	count, _ := strconv.Atoi(os.Getenv("GUGET_ORACLE_RANDOM"))
	if count == 0 {
		t.Skip("set GUGET_ORACLE_RANDOM to compare random projects with deno")
	}
	first, _ := strconv.ParseUint(os.Getenv("GUGET_ORACLE_SEED"), 10, 64)
	mux := http.NewServeMux()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String() + "/"
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	root, frozen := t.TempDir(), t.TempDir()
	scs := make([]lockScenario, count)
	regs := make([]*fakeNpm, count)
	for i := range scs {
		if scs[i] = denoRandomScenario(first + uint64(i)); os.Getenv("GUGET_ORACLE_WORKSPACES") != "" {
			scs[i] = denoRandomWorkspace(first + uint64(i))
		}
		regs[i] = newFakeNpm(base+scs[i].name+"/", scs[i].registry...)
		mux.Handle("/"+scs[i].name+"/", http.StripPrefix("/"+scs[i].name, regs[i]))
		writeScenarioFiles(t, filepath.Join(root, scs[i].name), scs[i].files)
	}
	status := func(dir, name string) string {
		data, _ := os.ReadFile(filepath.Join(dir, name, "status"))
		return strings.TrimSpace(string(data))
	}
	denoBatch(t, root, base, "")
	lock0 := map[string][]byte{}
	for i, sc := range scs {
		regs[i].setStage(1)
		if status(root, sc.name) == "ok" {
			lock0[sc.name], _ = os.ReadFile(filepath.Join(root, sc.name, "deno.lock"))
		}
		writeScenarioFiles(t, filepath.Join(root, sc.name), sc.after)
	}
	denoBatch(t, root, base, "")

	same, different, failed := 0, 0, 0
	left := map[string]int{}
	for i, sc := range scs {
		if lock0[sc.name] == nil || status(root, sc.name) != "ok" {
			failed++
			continue
		}
		want, _ := os.ReadFile(filepath.Join(root, sc.name, "deno.lock"))
		if os.Getenv("GUGET_ORACLE_RECORD") != "" && first+uint64(i) < denoRandomKept {
			golden := filepath.Join("testdata", "locks", "deno-random", sc.name)
			os.MkdirAll(golden, 0o755)
			for name, data := range map[string][]byte{"lock0": lock0[sc.name], "lock1": want} {
				data = bytes.ReplaceAll(data, []byte(base+sc.name+"/"), []byte(fakeRegistryURL))
				if err := os.WriteFile(filepath.Join(golden, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		dir := filepath.Join(frozen, sc.name)
		writeScenarioFiles(t, dir, sc.files)
		lock := filepath.Join(dir, "deno.lock")
		writeScenarioFiles(t, dir, map[string]string{"deno.lock": string(lock0[sc.name])})
		var changes []edit.Change
		for name, text := range sc.after {
			changes = append(changes, edit.Change{Path: filepath.Join(dir, filepath.FromSlash(name)), Before: []byte(sc.files[name]), After: []byte(text)})
		}
		a := New(Options{HTTP: handlerDoer{mux}, Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": base + sc.name + "/"})})
		got, _, ok, why, err := a.WriteLock(context.Background(), lock, changes, nil)
		if err != nil || !ok {
			if err != nil {
				why = "error: " + err.Error()
			}
			left[why]++
			t.Logf("%s left: %s", sc.name, why)
			os.RemoveAll(dir)
			continue
		}
		after := string(lock0[sc.name])
		if got.Path != "" {
			after = string(got.After)
		}
		writeScenarioFiles(t, dir, sc.after)
		writeScenarioFiles(t, dir, map[string]string{"deno.lock": after})
		if after != string(want) {
			different++
			t.Errorf("%s differs from deno:\n%s", sc.name, lockDiff(string(want), after))
			continue
		}
		same++
	}
	denoBatch(t, frozen, base, "--frozen")
	refused := 0
	dirs, _ := os.ReadDir(frozen)
	for _, d := range dirs {
		if status(frozen, d.Name()) != "ok" {
			refused++
			log, _ := os.ReadFile(filepath.Join(frozen, d.Name(), "log"))
			t.Errorf("%s: deno install --frozen:\n%s", d.Name(), log)
		}
	}
	leftCount := 0
	for _, n := range left {
		leftCount += n
	}
	fmt.Printf("random: %d same, %d left, %d different, %d deno itself failed, %d of %d refused by --frozen\n", same, leftCount, different, failed, refused, len(dirs))
}
