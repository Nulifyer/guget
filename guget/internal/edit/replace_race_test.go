package edit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Two savers of one manifest, such as the TUI and guget update in another
// terminal, each read it, plan an edit and apply it, over and over. A
// saver whose plan the other's save made stale is refused with ErrStale and
// tries again; no read, owner lock or replacement fails because the other
// is replacing the file at that moment, as a Windows reader that does not
// share deletion does during a rename.
func TestSaversOfOneFileNeverFailOnTheOthersReplacement(t *testing.T) {
	isolateLocks(t)
	path := filepath.Join(t.TempDir(), "package.json")
	if err := os.WriteFile(path, []byte(`{"version": "0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	const saves = 150
	var wg sync.WaitGroup
	failures := make(chan error, 2*saves)
	for saver := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < saves; {
				change, err := ReadChange(path, fmt.Appendf(nil, `{"version": "%d.%d"}`, saver, n))
				if err != nil {
					failures <- err
					return
				}
				plan, err := NewPlan(change)
				if err != nil {
					failures <- err
					return
				}
				_, err = plan.ApplyContextBuffered(context.Background())
				switch {
				case errors.Is(err, ErrStale):
					continue // the other saved first: read again
				case err != nil:
					failures <- err
					return
				}
				n++
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
}
