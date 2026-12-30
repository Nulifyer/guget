package pnpmlock

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// input is the writer's input for files: every package.json a project,
// the catalogs and overrides of pnpm-workspace.yaml.
func input(t *testing.T, lock []byte, files map[string]string, pins map[string]string, major int, version string) Input {
	t.Helper()
	in := Input{Lockfile: lock, Pins: pins, Major: major, Version: version, Catalogs: map[string]map[string]string{}}
	var dirs []string
	for p := range files {
		if path.Base(p) == "package.json" {
			dirs = append(dirs, path.Dir(p))
		}
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		name := "package.json"
		if d != "." {
			name = d + "/package.json"
		}
		in.Projects = append(in.Projects, Project{Dir: d, Manifest: []byte(files[name])})
	}
	if major < 11 {
		var root struct {
			Pnpm struct {
				Overrides map[string]string `json:"overrides"`
			} `json:"pnpm"`
		}
		if err := json.Unmarshal([]byte(files["package.json"]), &root); err == nil {
			for _, k := range slices.Sorted(maps.Keys(root.Pnpm.Overrides)) {
				in.Overrides = append(in.Overrides, Override{Key: k, Spec: root.Pnpm.Overrides[k]})
			}
		}
	}
	in.IgnoreCompat = major < 11 && strings.Contains(files[".npmrc"], "ignore-compatibility-db=true")
	in.StrictPeers = major < 11 && strings.Contains(files[".npmrc"], "strict-peer-dependencies=true") ||
		strings.Contains(files["pnpm-workspace.yaml"], "strictPeerDependencies: true")
	if ws, ok := files["pnpm-workspace.yaml"]; ok {
		doc, err := Parse([]byte(ws))
		if err != nil {
			t.Fatalf("pnpm-workspace.yaml: %v", err)
		}
		if n := doc.Get("ignoreCompatibilityDb"); n != nil && major != 9 {
			in.IgnoreCompat = n.S == "true"
		}
		if c := doc.Get("catalog"); c != nil {
			in.Catalogs["default"] = scalars(c)
		}
		if cs := doc.Get("catalogs"); cs != nil {
			for i, name := range cs.Keys {
				in.Catalogs[name] = scalars(cs.Vals[i])
			}
		}
		// pnpm 9 reads overrides from package.json alone.
		if ov := doc.Get("overrides"); ov != nil && major != 9 {
			for i, k := range ov.Keys {
				in.Overrides = append(in.Overrides, Override{Key: k, Spec: ov.Vals[i].S})
			}
		}
	}
	return in
}

func scalars(n *Node) map[string]string {
	out := map[string]string{}
	for i, k := range n.Keys {
		out[k] = n.Vals[i].S
	}
	return out
}

func majorsOf(sc scenario) []int {
	if sc.majors != nil {
		return sc.majors
	}
	return oracleMajors
}

func TestScenariosUnchanged(t *testing.T) {
	for _, sc := range scenarios {
		for _, major := range majorsOf(sc) {
			t.Run(sc.name+"/"+strconv.Itoa(major), func(t *testing.T) {
				m := strconv.Itoa(major)
				lock, err := os.ReadFile(filepath.Join("testdata", "scenarios", sc.name, "lock0."+m+".yaml"))
				if err != nil {
					t.Skipf("not recorded: %v", err)
				}
				reg := newFakeRegistry("http://registry.test/", sc.registry...)
				res, err := Build(context.Background(), reg, input(t, lock, sc.filesAt(sc.files, major), nil, major, sc.pnpmVersion(major)))
				if errors.Is(err, ErrUnsupported) {
					t.Skipf("refused: %v", err)
				}
				if err != nil {
					t.Fatal(err)
				}
				if res.Changed {
					t.Errorf("unchanged project changed:\n%s", firstDiff(string(lock), string(res.Lockfile)))
				}
			})
		}
	}
}

func TestScenariosMatchPnpm(t *testing.T) {
	for _, sc := range scenarios {
		for _, major := range majorsOf(sc) {
			t.Run(sc.name+"/"+strconv.Itoa(major), func(t *testing.T) {
				dir := filepath.Join("testdata", "scenarios", sc.name)
				m := strconv.Itoa(major)
				lock, err := os.ReadFile(filepath.Join(dir, "lock0."+m+".yaml"))
				if err != nil {
					t.Skipf("not recorded: %v", err)
				}
				reg := newFakeRegistry("http://registry.test/", sc.registry...)
				reg.stage = 1
				files := stage1Files(t, sc, major)
				in := input(t, lock, files, sc.pins, major, sc.pnpmVersion(major))
				in.Picked = sc.picked
				res, err := Build(context.Background(), reg, in)
				wantErr, _ := os.ReadFile(filepath.Join(dir, "error."+m+".txt"))
				if len(wantErr) > 0 {
					if err == nil {
						t.Errorf("pnpm failed, the writer wrote a lockfile; pnpm said:\n%s", wantErr)
					}
					return
				}
				want, _ := os.ReadFile(filepath.Join(dir, "lock1."+m+".yaml"))
				if slices.Contains(sc.refused, major) {
					if !errors.Is(err, ErrUnsupported) {
						t.Errorf("want a refusal, got err %v", err)
					} else {
						t.Logf("refused: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if string(res.Lockfile) != string(want) {
					t.Errorf("differs from pnpm %d:\n%s", major, firstDiff(string(want), string(res.Lockfile)))
				}
				if strings.Contains(string(want), "\r") {
					t.Error("recorded lockfile has carriage returns")
				}
			})
		}
	}
}

// stage1Files are the project's files after the scenario's change.
func stage1Files(t *testing.T, sc scenario, major int) map[string]string {
	t.Helper()
	files := map[string]string{}
	path := filepath.Join("testdata", "scenarios", sc.name, "files1."+strconv.Itoa(major)+".json")
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &files); err != nil {
			t.Fatal(err)
		}
		return files
	}
	maps.Copy(files, sc.filesAt(sc.files, major))
	for k, v := range sc.filesAt(sc.after, major) {
		if v == "" {
			delete(files, k)
		} else {
			files[k] = v
		}
	}
	return files
}

// A refusal names the project beside the lockfile by its package.json, not
// by its importer key ".".
func TestRefusalNamesTheRootProject(t *testing.T) {
	sc := scenarios[slices.IndexFunc(scenarios, func(sc scenario) bool { return sc.name == "stale-missing-peer-two-ranges" })]
	// No h is in both peer ranges.
	sc.after = map[string]string{"package.json": app(`"d":"^1.0.0","plug":"^1.0.0","pq":"^2.0.0"`)}
	const major = 11
	lock, err := os.ReadFile(filepath.Join("testdata", "scenarios", sc.name, "lock0."+strconv.Itoa(major)+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	reg := newFakeRegistry("http://registry.test/", sc.registry...)
	reg.stage = 1
	_, err = Build(context.Background(), reg, input(t, lock, sc.after, sc.pins, major, sc.pnpmVersion(major)))
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "for package.json's missing peer") {
		t.Errorf("got %v", err)
	}
}

// Rebuilt names the packages whose locked version made way.
func TestRebuiltNamesTheOldEntries(t *testing.T) {
	for name, want := range map[string]string{"stale-missing-peer-moves": "h", "stale-missing-peer-still-fits": ""} {
		sc := scenarios[slices.IndexFunc(scenarios, func(sc scenario) bool { return sc.name == name })]
		const major = 11
		lock, err := os.ReadFile(filepath.Join("testdata", "scenarios", name, "lock0."+strconv.Itoa(major)+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		reg := newFakeRegistry("http://registry.test/", sc.registry...)
		reg.stage = 1
		res, err := Build(context.Background(), reg, input(t, lock, stage1Files(t, sc, major), sc.pins, major, sc.pnpmVersion(major)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := strings.Join(res.Rebuilt, ", "); got != want {
			t.Errorf("%s: rebuilt %q, want %q", name, got, want)
		}
	}
}
