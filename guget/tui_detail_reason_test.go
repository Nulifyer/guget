package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/model"
	text "github.com/nulifyer/guget/internal/ui/text"
	"github.com/nulifyer/guget/internal/updates"
)

// A newer version the adapter keeps from u and a, such as another build
// flavour, is explained under "Newer version not offered", with the key
// that still picks it; an adapter's reason replaces the generic one for
// a's version the platforms cannot use.
func TestDetailNotOfferedGivesTheAdapterReason(t *testing.T) {
	project := &model.Project{
		Project: ecosystem.Project{Ecosystem: ecosystem.Maven, Manifest: "/w/app/pom.xml"},
		Adapter: maven.New(maven.Options{}),
	}
	row := model.Row{
		Refs: []model.Ref{{Project: project}}, Dep: ecosystem.Dependency{EffectiveSpec: "33.3.0-android"},
		Withheld: "33.4.0-jre", WithheldReason: "33.4.0-jre is not the android build this project uses.",
	}
	got := text.Strip(renderDetailNotOffered(row, 200))
	if !strings.Contains(got, "Newer version not offered\n33.4.0-jre is not the android build this project uses. Press v to pick it anyway.") {
		t.Errorf("withheld:\n%s", got)
	}

	row = model.Row{
		Refs: []model.Ref{{Project: project}}, Dep: ecosystem.Dependency{EffectiveSpec: "1.0"},
		Stable: "2.0", StableReason: "2.0 requires node >=20, and this project declares node >=18.",
		Offer: updates.Offer{Skipped: "2.0"},
	}
	got = text.Strip(renderDetailNotOffered(row, 200))
	if !strings.Contains(got, "2.0 requires node >=20, and this project declares node >=18. Press a to update to it anyway.") {
		t.Errorf("stable reason:\n%s", got)
	}
	if got := renderDetailNotOffered(model.Row{Refs: []model.Ref{{Project: project}}}, 80); got != "" {
		t.Errorf("nothing to explain: %q", got)
	}
}

// Without an adapter reason, a version the project's platform cannot use
// names the platform as the JSON's platform field does: "python >=3.8",
// not the bare ">=3.8".
func TestDetailNotOfferedNamesThePlatform(t *testing.T) {
	for _, tc := range []struct {
		eco       ecosystem.ID
		adapter   ecosystem.Adapter
		platforms []string
		want      string
	}{
		{ecosystem.PyPI, pypi.New(pypi.Options{}), []string{">=3.8"}, "2.5.5 does not run on what this project declares (python >=3.8). Press a to update to it anyway."},
		{ecosystem.Go, gomod.New(gomod.Options{}), []string{"go 1.20"}, "2.5.5 does not run on what this project declares (go 1.20)."},
	} {
		project := &model.Project{Project: ecosystem.Project{Ecosystem: tc.eco, Manifest: "/w/app/manifest", Platforms: tc.platforms}, Adapter: tc.adapter}
		row := model.Row{
			Refs: []model.Ref{{Project: project}}, Dep: ecosystem.Dependency{EffectiveSpec: "1.24.0"},
			Stable: "2.5.5", Offer: updates.Offer{Skipped: "2.5.5"},
		}
		if got := text.Strip(renderDetailNotOffered(row, 200)); !strings.Contains(got, tc.want) {
			t.Errorf("%s:\n%s", tc.eco, got)
		}
	}
}
