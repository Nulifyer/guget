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
	detail  ecosystem.Detail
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
			emit(i, j, f.detail)
		}
	}
}

// limitingAdapter is a followingAdapter that limits every package below
// 2.0.0 once the test releases its detail.
type limitingAdapter struct{ *followingAdapter }

func (l limitingAdapter) Limits(p ecosystem.Project, _ int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	select {
	case <-l.release:
		if to.Version == "2.0.0" {
			return []ecosystem.Blocker{{Dep: -1, Project: p.Manifest, Name: "other", Requested: "1.0.0", Limit: "left-pad <2.0.0"}}
		}
	default:
	}
	return nil
}

// loadFollowing loads a project that declares left-pad ^1.0.0 with npm's
// adapter wrapped as wrap makes it, and returns pump, which runs the app
// until done.
func loadFollowing(t *testing.T, following *followingAdapter, wrap func(*followingAdapter) ecosystem.Adapter) (*App, func(what string, done func() bool)) {
	t.Helper()
	m, messages, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	manifest := filepath.Join(root, "web", "package.json")
	mustWriteFile(t, manifest, `{"name":"web","dependencies":{"left-pad":"^1.0.0"}}`)
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(manifest, old, old); err != nil {
		t.Fatal(err)
	}
	for i, adapter := range m.eco.adapters {
		if adapter.ID() == ecosystem.NPM {
			following.Adapter = adapter
			m.eco.adapters[i] = wrap(following)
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
	m.HandleEvent(reloadRequestedMsg{reason: "disk changes detected"})
	pump("the load", func() bool {
		p := m.npmProject()
		return !m.ctx.Reloading && !m.eco.loading && p != nil && len(p.assessments) == 1 && p.stale == nil &&
			m.ctx.LoadingDone >= m.ctx.LoadingTotal
	})
	return m, pump
}

// A detail an adapter learns after the load reaches the row without a
// reload, and the load does not wait for it: the footer's count ends
// with the answers, and the detail arrives later.
func TestDetailLearnedAfterTheLoadReachesTheRow(t *testing.T) {
	following := &followingAdapter{release: make(chan struct{}), detail: ecosystem.Detail{Successor: "left-pad-next 3.0.0"}}
	m, pump := loadFollowing(t, following, func(f *followingAdapter) ecosystem.Adapter { return f })
	successor := func() string {
		if p := m.npmProject(); p != nil && len(p.assessments) == 1 {
			return p.assessments[0].Successor
		}
		return ""
	}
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

// What limits an update may be learned after the load too: the row stops
// offering the version it rules out.
func TestLimitLearnedAfterTheLoadReachesTheRow(t *testing.T) {
	following := &followingAdapter{release: make(chan struct{}), detail: ecosystem.Detail{Limits: true}}
	m, pump := loadFollowing(t, following, func(f *followingAdapter) ecosystem.Adapter { return limitingAdapter{f} })
	m.selectProjectByKey(ecoProjectKey(m.npmProject()))
	m.rebuildPackageRows()
	m.selectPackageByName("left-pad")
	if row := selectedRow(m); row.eco == nil || row.eco.Update != "2.0.0" {
		t.Fatalf("before: %+v", row.eco)
	}
	close(following.release)
	// The row can lose 2.0.0 before the limit's message comes, when the rows are
	// settled in between.
	pump("the limit", func() bool { row := selectedRow(m); return row.eco != nil && len(row.eco.Limits) == 1 })
	if row := selectedRow(m); row.eco.Update == "2.0.0" || row.eco.Offer.Capped != "2.0.0" {
		t.Errorf("after: update %q, capped %q", row.eco.Update, row.eco.Offer.Capped)
	}
}
