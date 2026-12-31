package pnpmlock

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// checkPeersOf runs the peer pass on a lockfile pnpm wrote.
func checkPeersOf(t *testing.T, path string) error {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, data = SplitEnv(data)
	lf, err := Parse(data)
	if err != nil {
		return err
	}
	if strings.HasSuffix(path, ".9.yaml") {
		// The peer pass works on the layout of pnpm 10.
		sortImporters(lf, rootOrder)
	}
	major, _ := strconv.Atoi(strings.TrimPrefix(filepath.Ext(strings.TrimSuffix(path, ".yaml")), "."))
	_, _, err = selfCheckPeers(lf, Input{Major: major})
	return err
}

// Every lockfile pnpm wrote for the scenarios comes out of the peer pass
// as it went in, except those it refuses on purpose.
func TestPeerPassReproducesRecorded(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "scenarios", "*", "lock*.yaml"))
	if len(files) == 0 {
		t.Fatal("no recorded lockfiles")
	}
	for _, f := range files {
		f = filepath.ToSlash(f)
		if (strings.Contains(f, "peer-optional-root-or-below") || strings.Contains(f, "optional-peer-root-version-withheld")) && strings.Contains(f, "lock1.") {
			// guget takes the workspace root's version there, and refuses.
			continue
		}
		if strings.Contains(f, "pick-bound-11.18.0") || strings.Contains(f, "pick-bound-11.28.5") {
			// Two packages of the project got another h for the same peer.
			continue
		}
		if strings.Contains(f, "peercycle-ws-two") && strings.Contains(f, "lock1.") {
			// Before 11.28.12 and 12.21.0 pnpm writes two packages under one name.
			continue
		}
		if strings.Contains(f, "rootpeer-drops/lock1.9") || strings.Contains(f, "rootpeer-drops-10.4.0") {
			// Before 10.20.0 pnpm takes the highest version, not the root's.
			continue
		}
		err := checkPeersOf(t, f)
		if err != nil && !strings.Contains(err.Error(), "to the workspace root") {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// GUGET_PNPM_LOCKS names a folder of real lockfiles (name.<major>.yaml)
// to run the peer pass on.
func TestPeerPassOnRealLockfiles(t *testing.T) {
	dir := os.Getenv("GUGET_PNPM_LOCKS")
	if dir == "" {
		t.Skip("set GUGET_PNPM_LOCKS")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
	for _, f := range files {
		if strings.Contains(f, "peercycle-ws-two") && strings.Contains(f, "lock1.") {
			// Before 11.28.12 and 12.21.0 pnpm writes two packages under one name.
			continue
		}
		err := checkPeersOf(t, f)
		switch {
		case err == nil:
			t.Logf("%s: ok", filepath.Base(f))
		case errors.Is(err, ErrUnsupported):
			t.Logf("%s: %v", filepath.Base(f), err)
		default:
			t.Errorf("%s: %v", filepath.Base(f), err)
		}
	}
}

func init() {
	if os.Getenv("GUGET_PEER_DEBUG") == "" {
		return
	}
	debugPeers = func(section string, want, got *Node) {
		w, g := NewMap(), NewMap()
		w.Set(section, want)
		g.Set(section, got)
		wd, _ := Write(w)
		gd, _ := Write(g)
		println(firstDiff(string(wd), string(gd)))
	}
}
