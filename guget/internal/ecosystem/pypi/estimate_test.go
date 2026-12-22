package pypi

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// estimateIndex serves what the estimate tests resolve.
func estimateIndex() map[string][]release {
	return map[string][]release{
		"requests": {
			{version: "2.31.0", requires: []string{"urllib3<3,>=1.21.1", "certifi>=2017.4.17"}},
			{version: "2.32.3", requires: []string{"urllib3<3,>=1.21.1", "certifi>=2017.4.17", `PySocks!=1.5.7,>=1.5.6; extra == "socks"`, `win-inet-pton; sys_platform == "win32" and extra == "socks"`, `chardet<6,>=3.0.2; extra == "use-chardet-on-py3"`}},
		},
		"urllib3":           {{version: "1.26.0"}, {version: "2.2.0"}, {version: "2.3.0"}, {version: "3.0.0"}},
		"certifi":           {{version: "2024.1.1"}},
		"PySocks":           {{version: "1.7.1"}},
		"win-inet-pton":     {{version: "1.1.0"}},
		"chardet":           {{version: "5.2.0"}},
		"theme":             {{version: "1.0", requires: []string{"docutils>=0.18"}}},
		"sphinx":            {{version: "7.0", requires: []string{"docutils<0.21,>=0.18", `typing-extensions; python_version < "3.8"`}}},
		"docutils":          {{version: "0.20"}, {version: "0.21"}, {version: "0.22"}},
		"typing-extensions": {{version: "4.0"}},
	}
}

// Without a lockfile, guget resolves the requirements file itself: the
// newest version every requirement allows, an extra only when asked for,
// a marker that depends on the platform kept, and a constraints file
// narrowing what it names. A later requirement that rules out a choice
// makes it choose again.
func TestGraphEstimatesARequirementsFile(t *testing.T) {
	a, p, _ := assessed(t, context.Background(), newWheelIndex(t, estimateIndex()), http.NotFoundHandler(), map[string]string{
		"requirements.txt": "-c constraints.txt\nrequests[socks]>=2.31\ntheme\nsphinx\n",
		"constraints.txt":  "urllib3<2.3\n",
	}, "requirements.txt")
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	nodes, edges := flatGraph(g)
	wantNodes := []string{"*requests 2.32.3", "*sphinx 7.0", "*theme 1.0", "PySocks 1.7.1", "certifi 2024.1.1", "docutils 0.20", "typing-extensions 4.0", "urllib3 2.2.0", "win-inet-pton 1.1.0"}
	wantEdges := []string{"requests -> PySocks", "requests -> certifi", "requests -> urllib3", "requests -> win-inet-pton", "sphinx -> docutils", "sphinx -> typing-extensions", "theme -> docutils"}
	if !reflect.DeepEqual(nodes, wantNodes) || !reflect.DeepEqual(edges, wantEdges) {
		t.Errorf("graph =\n%q\n%q\nwant\n%q\n%q", nodes, edges, wantNodes, wantEdges)
	}
	if !g.Approximate || g.From != "requirements.txt and package metadata" {
		t.Errorf("approximate %v from %q", g.Approximate, g.From)
	}
	for _, n := range g.Nodes {
		if n.Source == "" {
			t.Errorf("%s has no source", n.Name)
		}
	}
}

// A project's lowest Python rules out a requirement only older Pythons
// need.
func TestGraphEstimateFollowsRequiresPython(t *testing.T) {
	a, p, _ := assessed(t, context.Background(), newWheelIndex(t, estimateIndex()), http.NotFoundHandler(), map[string]string{
		"pyproject.toml": "[project]\nname = \"p\"\nrequires-python = \">=3.10\"\ndependencies = [\"sphinx\"]\n",
	})
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if nodes, _ := flatGraph(g); strings.Contains(strings.Join(nodes, ","), "typing-extensions") {
		t.Errorf("nodes %q", nodes)
	}
}

// When no declared package can be looked up, the estimate says why.
func TestGraphEstimateFailsWhenNothingCanBeLookedUp(t *testing.T) {
	_, err := loadGraph(t, map[string]string{"requirements.txt": "requests\n"}, "requirements.txt")
	if err == nil || !strings.Contains(err.Error(), "couldn't estimate the dependency tree") {
		t.Errorf("err = %v", err)
	}
}

// A package whose requirers ask for versions no one version satisfies has
// none, rather than the newest; a package dropped late takes what only it
// required with it.
func TestGraphEstimateConflictsAndLateDrops(t *testing.T) {
	index := map[string][]release{
		"a":      {{version: "1.0", requires: []string{"shared<2"}}},
		"b":      {{version: "1.0", requires: []string{"shared>=2,<3"}}},
		"shared": {{version: "1.0"}, {version: "2.0"}, {version: "3.0"}},
		"top":    {{version: "1.0"}, {version: "2.0", requires: []string{"mid"}}},
		"mid":    {{version: "1.0", requires: []string{"leaf"}}},
		"leaf":   {{version: "1.0"}},
		"pin":    {{version: "1.0", requires: []string{"deep"}}},
		"deep":   {{version: "1.0", requires: []string{"top<2"}}},
	}
	a, p, _ := assessed(t, context.Background(), newWheelIndex(t, index), http.NotFoundHandler(), map[string]string{
		"requirements.txt": "a\nb\ntop\npin\n",
	}, "requirements.txt")
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	nodes, _ := flatGraph(g)
	got := strings.Join(nodes, ",")
	for _, want := range []string{"*top 1.0", "deep 1.0"} {
		if !strings.Contains(got, want) {
			t.Errorf("nodes %q lack %q", nodes, want)
		}
	}
	for _, gone := range []string{"mid", "leaf", "shared 3.0", "shared 2.0", "shared 1.0"} {
		if strings.Contains(got, gone) {
			t.Errorf("nodes %q have %q", nodes, gone)
		}
	}
}

// When every version a package may have disagrees with the project, the
// package asking for it moves back as far as that takes, not one step: to
// a version that asks for one that agrees, or that does not ask at all.
func TestGraphEstimateMovesTheRequirerBack(t *testing.T) {
	index := map[string][]release{
		"crypto": {{version: "1.0"}, {version: "2.0"}},
		"tools":  {{version: "1.0", requires: []string{"crypto"}}, {version: "2.0", requires: []string{"crypto>=2"}}, {version: "2.1", requires: []string{"crypto>=2"}}, {version: "2.2", requires: []string{"crypto>=2"}}},
		"ble": {{version: "1.0", requires: []string{"tools>=1"}}, {version: "2.0", requires: []string{"tools>=2"}},
			{version: "2.1", requires: []string{"tools>=2.1"}}, {version: "2.2", requires: []string{"tools>=2.2"}}},
		"jose": {{version: "1.0", requires: []string{"crypto>=2"}}, {version: "1.1", requires: []string{"crypto>=2"}}},
		"auth": {{version: "1.0"}, {version: "1.1", requires: []string{"jose>=1"}}, {version: "1.2", requires: []string{"jose>=1.1"}}},
	}
	a, p, _ := assessed(t, context.Background(), newWheelIndex(t, index), http.NotFoundHandler(), map[string]string{
		"requirements.txt": "crypto==1.0\nble\nauth\n",
	}, "requirements.txt")
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	nodes, _ := flatGraph(g)
	if want := []string{"*auth 1.0", "*ble 1.0", "*crypto 1.0", "tools 1.0"}; !reflect.DeepEqual(nodes, want) || g.Incomplete != "" {
		t.Errorf("nodes %q (incomplete %q), want %q", nodes, g.Incomplete, want)
	}
}
