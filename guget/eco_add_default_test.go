package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
)

// The version offered for an add is the newest the project can use: not
// one its platform rules out or was not checked, nor a withdrawn one.
func TestAddOffersTheNewestUsableVersion(t *testing.T) {
	info := ecosystem.PackageInfo{Versions: []ecosystem.PublishedVersion{
		{Version: "v1.5.0", Unlisted: true},
		{Version: "v1.4.0", Compat: ecosystem.Incompatible},
		{Version: "v1.3.0", Compat: ecosystem.Unchecked},
		{Version: "v1.2.0", Compat: ecosystem.Compatible},
		{Version: "v1.1.0", Compat: ecosystem.Compatible},
	}}
	s := &ecoVersionPicker{info: info, versioning: gomod.Versioning{}, addMode: true}
	if got := info.Versions[s.defaultCursor()].Version; got != "v1.2.0" {
		t.Errorf("default %s, want v1.2.0", got)
	}
}
