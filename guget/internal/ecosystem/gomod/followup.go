package gomod

import (
	"context"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var _ ecosystem.Followup = (*Adapter)(nil)

// foundRecheck is how often Followups looks for a successor probe's first
// find while it has none to wait on.
const foundRecheck = 250 * time.Millisecond

// Followups delivers each module's successor (a newer major version under
// another module path) that Assess did not wait for. The probes Assess
// started are still running, or have answered; this waits for them, so
// the detail panel names the successor without a reload. A module the
// proxy did not answer for, or that the go command fetches directly, has
// no successor to name.
func (a *Adapter) Followups(ctx context.Context, projects []ecosystem.Project, assessments [][]ecosystem.Assessment, emit func(project, dep int, d ecosystem.Detail)) {
	type ref struct{ i, j int }
	refs := map[string][]ref{}
	var order []string
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if dep.Source == "" || i >= len(assessments) || j >= len(assessments[i]) || assessments[i][j].Err != "" {
				continue
			}
			if refs[dep.Name] == nil {
				order = append(order, dep.Name)
			}
			refs[dep.Name] = append(refs[dep.Name], ref{i, j})
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, path := range order {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := a.env.route(path)
			if len(r.proxies) == 0 {
				return
			}
			// Assess looked the module up: this is its cached answer.
			proxy, info, err := a.client.lookupModule(ctx, r, path)
			if err != nil {
				return
			}
			shown := ""
			show := func(successor string) {
				if successor == "" || successor == shown {
					return
				}
				shown = successor
				mu.Lock()
				defer mu.Unlock()
				for _, at := range refs[path] {
					if ctx.Err() == nil && assessments[at.i][at.j].Successor != successor {
						emit(at.i, at.j, ecosystem.Detail{Successor: successor})
					}
				}
			}
			// A newer major the probe found shows at once, before it asks
			// whether there is one newer still: the paths that do not
			// exist are the ones a proxy is slow to answer.
			answer := a.client.startSuccessor(ctx, proxy, path, info.versions)
			key := moduleKey(proxy, path)
			for {
				soFar, changed := a.client.foundSoFar(key)
				show(soFar)
				var recheck <-chan time.Time
				if changed == nil {
					// Nothing found yet, or the probe has not started: look
					// again shortly.
					recheck = time.After(foundRecheck)
				}
				select {
				case successor := <-answer:
					show(successor)
					return
				case <-changed:
				case <-recheck:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	wg.Wait()
}
