package maven

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Gradle merges what every repository lists for a dynamic version. KSP's
// first versions are in Google's repository and the later ones in Maven
// Central, so both are read, and each version's files come from the
// repository that lists it. An artifact a private repository has is asked
// for nowhere else.
func TestPublicRepositoriesAreMerged(t *testing.T) {
	const ksp = "/com/google/devtools/ksp/com.google.devtools.ksp.gradle.plugin"
	repos := &fakeRepos{t: t, hits: map[string]int{}, statuses: map[string][]int{
		"central/com/example/down": {http.StatusForbidden, http.StatusForbidden},
	}, versions: map[string][]string{
		"google" + ksp:             {"1.5.30-1.0.0"},
		"central" + ksp:            {"1.5.30-1.0.0", "2.0.0-1.0.21", "2.3.15"},
		"corp/com/example/secret":  {"1.0"},
		"google/com/example/down":  {"1.0"},
		"central/com/example/down": {"1.0", "2.0"},
	}}
	a, srv := newTestAdapter(t, repos)
	root := writeTree(t, map[string]string{
		"settings.gradle": "pluginManagement { repositories { google(); mavenCentral() } }\n",
		"build.gradle": "plugins { id 'com.google.devtools.ksp' version '2.0.0-1.0.21' }\n" +
			"repositories { maven { url '" + srv.URL + "/corp' }\n google()\n mavenCentral() }\n" +
			"dependencies {\n implementation 'com.example:secret:1.0'\n implementation 'com.example:down:1.0'\n}\n",
	})
	projects := loadTree(t, a, root)
	out := ecosystem.AssessAll(context.Background(), a, projects)
	at := func(name string) ecosystem.Assessment {
		for i, p := range projects {
			for j, d := range p.Dependencies {
				if d.Name == name {
					return out[i][j]
				}
			}
		}
		t.Fatalf("no dependency %s", name)
		return ecosystem.Assessment{}
	}
	var listed []string
	for _, v := range at("com.google.devtools.ksp").Versions {
		listed = append(listed, v.Version)
	}
	if want := []string{"2.3.15", "2.0.0-1.0.21", "1.5.30-1.0.0"}; !slices.Equal(listed, want) {
		t.Errorf("ksp lists %v, want %v", listed, want)
	}
	if got := at("com.google.devtools.ksp").Source; got != a.central {
		t.Errorf("ksp's source is %q, want %q", got, a.central)
	}
	if r := at("com.example:down"); r.Err != "" || len(r.Unanswered) != 1 || r.Unanswered[0].Source != a.central {
		t.Errorf("a later repository that fails: Err %q, Unanswered %v", r.Err, r.Unanswered)
	}
	repos.mu.Lock()
	defer repos.mu.Unlock()
	for _, repo := range []string{"google", "central"} {
		if n := repos.hits[repo+"/com/example/secret"]; n > 0 {
			t.Errorf("%s was asked for a private artifact", repo)
		}
	}
}
