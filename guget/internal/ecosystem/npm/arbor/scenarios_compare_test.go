package arbor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadScenario(t *testing.T, sc scenario, lockName, pkg string, workspaces map[string]string) *Tree {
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
	tree, err := Load(lock, root, ws)
	if err != nil {
		t.Fatal(err)
	}
	return tree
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
			if string(res.Lockfile) != string(want) {
				t.Errorf("round trip differs:\n%s", lineDiff(string(want), string(res.Lockfile)))
			}
			if res.Changed {
				t.Errorf("Changed = true for an unchanged project")
			}
		})
	}
}

func TestScenariosMatchNpm(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			after := sc.after
			if after == "" {
				after = sc.pkg
			}
			tree := loadScenario(t, sc, "lock0.json", after, sc.afterWorkspace)
			reg := newFakeRegistry("http://registry.test/", sc.registry...)
			reg.stage = 1
			req := Request{Update: map[string]string{}}
			for _, name := range sc.update {
				req.Update[name] = ""
			}
			res, err := Build(context.Background(), reg, tree, req, DetectFormat([]byte(after)))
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
