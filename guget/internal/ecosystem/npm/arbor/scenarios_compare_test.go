package arbor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadScenario(t *testing.T, sc scenario, lockName, pkg string, workspaces map[string]string) *Tree {
	t.Helper()
	tree, err := tryLoadScenario(t, sc, lockName, pkg, workspaces)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// tryLoadScenario is loadScenario that returns Load's error.
func tryLoadScenario(t *testing.T, sc scenario, lockName, pkg string, workspaces map[string]string) (*Tree, error) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", sc.name, lockName))
	if err != nil {
		t.Skipf("no recorded lockfile: %v", err)
	}
	lock, err := ParseObject(data)
	if err != nil {
		t.Fatal(err)
	}
	root, err := ParseObject([]byte(pkg))
	if err != nil {
		t.Fatal(err)
	}
	var ws []Workspace
	for _, dir := range sc.workspaceDirs() {
		text := sc.workspaces[dir]
		if w, ok := workspaces[dir]; ok {
			text = w
		}
		o, err := ParseObject([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		ws = append(ws, Workspace{Dir: dir, Pkg: o})
	}
	return Load(lock, root, ws)
}

func TestScenariosRoundTrip(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			tree := loadScenario(t, sc, "lock0.json", sc.pkg, nil)
			reg := newFakeRegistry("http://registry.test/", sc.registry...)
			res, err := Build(context.Background(), reg, tree, Request{}, DetectFormat([]byte(sc.pkg)))
			if err != nil {
				t.Fatal(err)
			}
			want, _ := os.ReadFile(filepath.Join("testdata", sc.name, "lock0.json"))
			rerunName := "rerun-" + strings.TrimPrefix(strings.TrimPrefix(sc.name, "rerun-"), "strict-")
			if rerun, err := os.ReadFile(filepath.Join("testdata", rerunName, "lock1.json")); err == nil {
				// npm itself changes this lockfile when it runs again.
				want = rerun
			}
			if string(res.Lockfile) != string(want) {
				t.Errorf("round trip differs:\n%s", lineDiff(string(want), string(res.Lockfile)))
			}
			if before, _ := os.ReadFile(filepath.Join("testdata", sc.name, "lock0.json")); res.Changed != (string(want) != string(before)) {
				t.Errorf("Changed = %v; npm changes the lockfile: %v", res.Changed, string(want) != string(before))
			}
		})
	}
}

func TestScenariosMatchNpm(t *testing.T) {
	for _, sc := range scenarios {
		if sc.reinstall != nil {
			continue // TestReinstallMatchesNpm
		}
		t.Run(sc.name, func(t *testing.T) {
			after := sc.after
			if after == "" {
				after = sc.pkg
			}
			tree, err := tryLoadScenario(t, sc, "lock0.json", after, sc.afterWorkspace)
			var res Result
			if err == nil {
				reg := newFakeRegistry("http://registry.test/", sc.registry...)
				reg.stage = 1
				req := Request{Update: map[string]string{}, StrictPeers: sc.strict}
				for _, name := range sc.update {
					req.Update[name] = ""
				}
				for dir, specs := range sc.install {
					if req.Install == nil {
						req.Install = map[string]map[string]string{}
					}
					req.Install[dir] = map[string]string{}
					for _, spec := range specs {
						name, _, _ := strings.Cut(spec, "@")
						req.Install[dir][name] = spec[strings.LastIndex(spec, "@")+1:]
					}
				}
				res, err = Build(context.Background(), reg, tree, req, DetectFormat([]byte(after)))
			}
			if sc.refuses != "" {
				if err == nil || !strings.Contains(err.Error(), sc.refuses) {
					t.Fatalf("err = %v; want a refusal: %s", err, sc.refuses)
				}
				return
			}
			wantErr, _ := os.ReadFile(filepath.Join("testdata", sc.name, "error.txt"))
			if len(wantErr) > 0 {
				if err == nil {
					t.Fatalf("npm failed, the builder did not:\n%s", wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want, _ := os.ReadFile(filepath.Join("testdata", sc.name, "lock1.json"))
			if string(res.Lockfile) != string(want) {
				t.Errorf("differs from npm:\n%s", lineDiff(string(want), string(res.Lockfile)))
			}
			before, _ := os.ReadFile(filepath.Join("testdata", sc.name, "lock0.json"))
			if npmChanged := string(want) != string(before); res.Changed != npmChanged {
				t.Errorf("Changed = %v; npm changed the lockfile: %v", res.Changed, npmChanged)
			}
		})
	}
}

// lineDiff is a short line diff of want and got.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	i, j := 0, 0
	shown := 0
	for (i < len(w) || j < len(g)) && shown < 40 {
		switch {
		case i < len(w) && j < len(g) && w[i] == g[j]:
			i++
			j++
		default:
			// Find the next common line.
			found := false
			for di := 0; di < 30 && !found; di++ {
				for dj := 0; dj < 30; dj++ {
					if i+di < len(w) && j+dj < len(g) && w[i+di] == g[j+dj] {
						for k := 0; k < di; k++ {
							b.WriteString("- " + w[i+k] + "\n")
							shown++
						}
						for k := 0; k < dj; k++ {
							b.WriteString("+ " + g[j+k] + "\n")
							shown++
						}
						i, j = i+di, j+dj
						found = true
						break
					}
				}
			}
			if !found {
				for ; i < len(w); i++ {
					b.WriteString("- " + w[i] + "\n")
				}
				for ; j < len(g); j++ {
					b.WriteString("+ " + g[j] + "\n")
				}
			}
		}
	}
	return b.String()
}

// A root package.json without a name is named after its folder, as npm
// names the root node.
func TestRootWithoutNameTakesFolderName(t *testing.T) {
	sc := scenarios[0]
	var pkg map[string]any
	if err := json.Unmarshal([]byte(sc.pkg), &pkg); err != nil {
		t.Fatal(err)
	}
	delete(pkg, "name")
	data, _ := json.Marshal(pkg)
	tree := loadScenario(t, sc, "lock0.json", string(data), nil)
	tree.Folder = "@team/web"
	reg := newFakeRegistry("http://registry.test/", sc.registry...)
	res, err := Build(context.Background(), reg, tree, Request{}, DetectFormat(data))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(res.Lockfile), "{\n  \"name\": \"@team/web\",\n") {
		t.Errorf("lockfile starts:\n%.80s", res.Lockfile)
	}
}
