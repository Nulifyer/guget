package main

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// followingAdapter is npm's adapter with a detail it learns after the
// load (ecosystem.Followup), which the test releases.
type followingAdapter struct {
	ecosystem.Adapter
	marked  atomic.Bool
	release chan struct{}
}

func (f *followingAdapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, a ecosystem.Assessment)) {
	f.marked.Store(ecosystem.FollowsUp(ctx))
	for i, p := range projects {
		for j := range p.Dependencies {
			emit(i, j, ecosystem.Assessment{Versions: npmVersions("2.0.0", "1.0.0")})
		}
	}
}

func (f *followingAdapter) Followups(ctx context.Context, projects []ecosystem.Project, _ [][]ecosystem.Assessment, emit func(project, dep int, d ecosystem.Detail)) {
	select {
	case <-f.release:
	case <-ctx.Done():
		return
	}
	for i, p := range projects {
		for j := range p.Dependencies {
			emit(i, j, ecosystem.Detail{Successor: "left-pad-next 3.0.0"})
		}
	}
}

// A detail an adapter learns after the load reaches the row without a
// reload, and the load does not wait for it: the footer's count ends
// with the answers, and the detail arrives later.
func TestDetailLearnedAfterTheLoadReachesTheRow(t *testing.T) {
	m, messages, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	manifest := filepath.Join(root, "web", "package.json")
	mustWriteFile(t, manifest, `{"name":"web","dependencies":{"left-pad":"^1.0.0"}}`)
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(manifest, old, old); err != nil {
		t.Fatal(err)
	}
	following := &followingAdapter{release: make(chan struct{})}
	for i, adapter := range m.eco.adapters {
		if adapter.ID() == ecosystem.NPM {
			following.Adapter = adapter
			m.eco.adapters[i] = following
		}
	}
	if following.Adapter == nil {
		t.Fatal("no npm adapter")
	}
	pump := func(what string, done func() bool) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for !done() {
			select {
			case e := <-messages:
				m.HandleEvent(e)
			case <-time.After(10 * time.Millisecond):
			case <-deadline:
				t.Fatalf("%s did not happen", what)
			}
		}
	}
	successor := func() string {
		if p := m.npmProject(); p != nil && len(p.assessments) == 1 {
			return p.assessments[0].Successor
		}
		return ""
	}

	m.HandleEvent(reloadRequestedMsg{reason: "disk changes detected"})
	pump("the load", func() bool {
		p := m.npmProject()
		return !m.ctx.Reloading && !m.eco.loading && p != nil && len(p.assessments) == 1 && p.stale == nil &&
			m.ctx.LoadingDone >= m.ctx.LoadingTotal
	})
	if !following.marked.Load() {
		t.Error("Assess ran without the Followups mark")
	}
	if got := successor(); got != "" {
		t.Fatalf("successor %q before the adapter learned it", got)
	}

	close(following.release)
	pump("the detail", func() bool { return successor() == "left-pad-next 3.0.0" })
	m.selectProjectByKey(ecoProjectKey(m.npmProject()))
	m.rebuildPackageRows()
	m.selectPackageByName("left-pad")
	if row := selectedRow(m); row.eco == nil || row.eco.Assessment == nil || row.eco.Assessment.Successor != "left-pad-next 3.0.0" {
		t.Fatalf("the row does not show the detail: %+v", row.eco)
	}
}
