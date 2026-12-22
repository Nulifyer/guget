package main

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/edit"
)

// bulkShare is what an update without PACKAGE and its nested updates
// share, so that each nested update does not read again what the one
// before it read: the workspace scan while no input changed, the walk
// while guget alone changed files it lists, the adapters with what they
// decoded of the registries' answers, and each package's NuGet metadata.
// Every answer is the one the run's memo would give again, read the same
// way, so the nested updates plan as they would alone.
type bulkShare struct {
	mu sync.Mutex

	root     string
	options  workspaceScanOptions
	snapshot *workspaceSnapshot
	// wrote are the files guget wrote since snapshot was scanned;
	// reshaped is set when a write created or deleted one.
	wrote    []string
	reshaped bool

	adapters []ecosystem.Adapter
	// identities are outputPathIdentity's answers: the run makes no
	// links.
	identities map[string]string

	// metadata is fetchCLIMetadata's answer for each package, source
	// scopes and audit, for the source configuration configs.
	metadata map[string]map[int]feed.PackageMetadata
	configs  map[string][sha256.Size]byte
}

// scan is the workspace at root as a nested update reads it: the last scan
// when no input changed since, a scan on its walk when guget alone wrote
// files it lists, or else a new scan.
func (b *bulkShare) scan(root string, options workspaceScanOptions) (*workspaceSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	prior := b.snapshot
	// A scan that accepts fewer workspaces serves one that accepts more.
	fits := prior != nil && b.root == root && b.options.IncludeIgnored == options.IncludeIgnored &&
		(options.AllowEcosystemOnly || !b.options.AllowEcosystemOnly)
	if fits && prior.FileRevisions != nil && validateWorkspaceSnapshot(prior) == nil {
		return prior, nil
	}
	var walk *workspaceTree
	if fits && len(b.wrote) > 0 && !b.reshaped && regularFiles(b.wrote) {
		walk = prior.walk
		for _, path := range b.wrote {
			if walk == nil || !walk.lists(path) {
				walk = nil
				break
			}
		}
	}
	snapshot, err := scanWorkspaceReusingWalk(root, options, walk)
	if err != nil {
		return nil, err
	}
	b.root, b.options, b.snapshot = root, options, snapshot
	b.wrote, b.reshaped = nil, false
	return snapshot, nil
}

// wrotePlan records the files plan may have written.
func (b *bulkShare) wrotePlan(plan edit.Plan) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.wrote = append(b.wrote, plan.Paths()...)
	for _, change := range plan.Changes() {
		b.reshaped = b.reshaped || change.Create || change.Delete
	}
}

// ecosystemAdapters are the run's adapters, made on first use.
func (b *bulkShare) ecosystemAdapters() []ecosystem.Adapter {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.adapters == nil {
		b.adapters = cliEcosystemAdapters()
	}
	return b.adapters
}

// pathIdentity is outputPathIdentity, read once a path.
func (b *bulkShare) pathIdentity(path string) string {
	b.mu.Lock()
	identity, ok := b.identities[path]
	b.mu.Unlock()
	if ok {
		return identity
	}
	identity = outputPathIdentity(path)
	b.mu.Lock()
	if b.identities == nil {
		b.identities = map[string]string{}
	}
	b.identities[path] = identity
	b.mu.Unlock()
	return identity
}

func metadataKey(request metadataRequest, scopes []int) string {
	return fmt.Sprintf("%s\x00%v\x00%v", strings.ToLower(request.ID), scopes, request.Unaudited)
}

// cachedMetadata is the metadata fetched before for key, under the source
// configuration snapshot read.
func (b *bulkShare) cachedMetadata(snapshot *workspaceSnapshot, key string) (map[int]feed.PackageMetadata, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.metadata == nil || !maps.Equal(b.configs, snapshot.InputRevisions) {
		return nil, false
	}
	byScope, ok := b.metadata[key]
	return byScope, ok
}

// keepMetadata keeps byScope for key when every source answered for it.
// The maps are shared from then on and never changed.
func (b *bulkShare) keepMetadata(snapshot *workspaceSnapshot, key string, byScope map[int]feed.PackageMetadata) {
	for _, metadata := range byScope {
		if metadata.Err != nil || len(metadata.Failures) > 0 || len(metadata.AuditFailures) > 0 {
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.metadata == nil || !maps.Equal(b.configs, snapshot.InputRevisions) {
		b.metadata = map[string]map[int]feed.PackageMetadata{}
		b.configs = maps.Clone(snapshot.InputRevisions)
	}
	b.metadata[key] = byScope
}

// pathDisplay is newPathDisplay, with the run's links read once.
func (r *cliRuntime) pathDisplay(snapshot *workspaceSnapshot) pathDisplay {
	if r.bulk == nil {
		return newPathDisplay(snapshot)
	}
	return newPathDisplayWith(snapshot, r.bulk.pathIdentity)
}

// ecosystemAdapters are the adapters a command loads the other
// ecosystems' projects with: the run's, in an update without PACKAGE.
func (r *cliRuntime) ecosystemAdapters() []ecosystem.Adapter {
	if r.bulk == nil {
		return cliEcosystemAdapters()
	}
	return r.bulk.ecosystemAdapters()
}

// loadEcoProjects is loadCLIEcoProjects with r's adapters.
func (r *cliRuntime) loadEcoProjects(snapshot *workspaceSnapshot, scope cliEcosystemScope, policy UpdateTarget) ([]*ecoProject, []string) {
	if !scope.wantsOthers() {
		return nil, nil
	}
	return loadCLIEcoProjectsWith(r.ecosystemAdapters(), snapshot, scope, policy)
}
