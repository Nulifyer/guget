package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// fakeManager is a real adapter, for loading manifests, with registry
// answers and edits from the test instead of from a registry.
type fakeManager struct {
	ecosystem.Adapter
	search     map[string][]ecosystem.SearchResult // by query
	searchErr  error
	packages   map[string]ecosystem.PackageInfo
	packageErr error
	deps       map[string][]ecosystem.DeclaredDependency // by name@version
	graph      *ecosystem.Graph
	graphErr   error
	registries []ecosystem.Registry
	kinds      []string
	// places, when set, are AddPlaces' answer as is.
	places []ecosystem.AddPlace
	// searched counts Search calls.
	searched int
}

var _ ecosystem.PackageManager = (*fakeManager)(nil)

func (f *fakeManager) Search(_ context.Context, _ ecosystem.Project, query string, _ int) ([]ecosystem.SearchResult, error) {
	f.searched++
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	return f.search[query], nil
}

func (f *fakeManager) Package(_ context.Context, _ ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	if f.packageErr != nil {
		return ecosystem.PackageInfo{}, f.packageErr
	}
	info, ok := f.packages[name]
	if !ok {
		return ecosystem.PackageInfo{}, errors.New(name + ": not found")
	}
	return info, nil
}

func (f *fakeManager) Dependencies(_ context.Context, _ ecosystem.Project, name, version string) ([]ecosystem.DeclaredDependency, error) {
	deps, ok := f.deps[name+"@"+version]
	if !ok {
		return nil, errors.New(name + "@" + version + ": not found")
	}
	return deps, nil
}

func (f *fakeManager) Graph(context.Context, ecosystem.Project) (ecosystem.Graph, error) {
	if f.graph == nil {
		return ecosystem.Graph{}, f.graphErr
	}
	return *f.graph, nil
}

// Restore is the wrapped adapter's, so lockfile hints and --restore see
// the same commands.
func (f *fakeManager) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	if restorer, ok := f.Adapter.(ecosystem.Restorer); ok {
		return restorer.Restore(req)
	}
	return nil
}

func (f *fakeManager) Registries(ecosystem.Project) []ecosystem.Registry { return f.registries }

func (f *fakeManager) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	if f.places != nil {
		return f.places
	}
	if f.kinds == nil {
		return ecosystem.PlacesIn(project.Manifest, "dependencies", "devDependencies")
	}
	return ecosystem.PlacesIn(project.Manifest, f.kinds...)
}

// readPending is the file at path on disk, and as pending leaves it.
func readPending(pending []edit.Change, path string) (before, data []byte, err error) {
	if before, err = edit.ReadBefore(pending, path); err == nil {
		data, err = edit.ReadAfter(pending, path)
	}
	return before, data, err
}

// AddDependency writes "name": "^version" first in the manifest's kind
// object, as npm would.
func (f *fakeManager) AddDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	for _, dep := range project.Dependencies {
		if dep.Name == name && dep.Kind == kind {
			return nil, errors.New(name + " is already in " + kind)
		}
	}
	before, data, err := readPending(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	section := `"` + kind + `": {`
	text := string(data)
	if !strings.Contains(text, section) {
		return nil, errors.New("no " + kind + " section")
	}
	text = strings.Replace(text, section, section+"\n    \""+name+"\": \"^"+version+"\",", 1)
	change, err := edit.NewChange(project.Manifest, before, []byte(text))
	return []edit.Change{change}, err
}

// RemoveDependency deletes the declaration's line.
func (f *fakeManager) RemoveDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, dep int) ([]edit.Change, error) {
	d := project.Dependencies[dep]
	if !d.Edit.Supported {
		return nil, errors.New(d.Edit.Reason)
	}
	before, data, err := readPending(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	var kept []string
	removed := false
	for _, line := range strings.Split(string(data), "\n") {
		if !removed && strings.Contains(line, `"`+d.Name+`"`) {
			removed = true
			continue
		}
		kept = append(kept, line)
	}
	text := strings.Join(kept, "\n")
	// Keep the JSON valid when the last entry went.
	text = strings.ReplaceAll(text, ",\n  }", "\n  }")
	change, err := edit.NewChange(project.Manifest, before, []byte(text))
	return []edit.Change{change}, err
}

// useFakeManagers makes the CLI load its other-ecosystem projects through
// wrap(adapter) for the rest of the test.
func useFakeManagers(t *testing.T, wrap func(ecosystem.Adapter) ecosystem.Adapter) {
	t.Helper()
	old := cliEcosystemAdapters
	cliEcosystemAdapters = func() []ecosystem.Adapter {
		var out []ecosystem.Adapter
		for _, a := range newEcosystemAdapters() {
			out = append(out, wrap(a))
		}
		return out
	}
	t.Cleanup(func() { cliEcosystemAdapters = old })
}

// Fixes, LockMove, and Override are the wrapped adapter's.
func (f *fakeManager) Fixes() []ecosystem.FixKind {
	if pm, ok := f.Adapter.(ecosystem.PackageManager); ok {
		return pm.Fixes()
	}
	return nil
}

func (f *fakeManager) LockMove(project ecosystem.Project, name, version string) ([]ecosystem.Command, error) {
	if pm, ok := f.Adapter.(ecosystem.PackageManager); ok {
		return pm.LockMove(project, name, version)
	}
	return nil, ecosystem.UnsupportedFix("fake")
}

func (f *fakeManager) Override(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	if pm, ok := f.Adapter.(ecosystem.PackageManager); ok {
		return pm.Override(ctx, pending, project, name, version)
	}
	return nil, ecosystem.UnsupportedFix("fake")
}
