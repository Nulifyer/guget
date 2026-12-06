package feed

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// A source's service index is read by the metadata service, for its
// endpoints, and by the audit, for its VulnerabilityInfo resource. Both
// start on the first load, so each source's index is downloaded once and
// shared. A failure is not kept, and ForgetServiceIndexes drops every
// index for an explicit reload.

// serviceIndexAge is how long a downloaded service index is reused: long
// enough for the reads one load starts together. The metadata services
// keep their endpoints for longer themselves, and the audit keeps the
// vulnerability data it reads.
const serviceIndexAge = time.Minute

type sharedServiceIndex struct {
	mu      sync.Mutex
	index   *serviceIndex
	fetched time.Time
	loading chan struct{}
}

var serviceIndexes sync.Map // sourceKey → *sharedServiceIndex

// sourceKey names a source with its credentials and proxy, hashed so the
// key never holds a secret.
func sourceKey(source nugetconfig.Source) string {
	return fmt.Sprintf("%s\x00%s\x00%x\x00%s", source.Name, source.URL,
		sha256.Sum256([]byte(source.Username+"\x00"+source.Password+"\x00"+source.Proxy.Password)), source.Proxy.URL+"\x00"+source.Proxy.Bypass)
}

// ForgetServiceIndexes drops the shared service indexes, so the next read
// of each source downloads its index again.
func ForgetServiceIndexes() {
	serviceIndexes.Clear()
}

// readServiceIndex returns the source's service index, read with client
// once for every caller while it is fresh. When a read fails or is
// canceled, a caller that waited on it reads the index itself.
func readServiceIndex(ctx context.Context, client *NugetService, key string) (serviceIndex, error) {
	value, _ := serviceIndexes.LoadOrStore(key, &sharedServiceIndex{})
	shared := value.(*sharedServiceIndex)
	for {
		shared.mu.Lock()
		if shared.index != nil && time.Since(shared.fetched) < serviceIndexAge {
			index := *shared.index
			shared.mu.Unlock()
			return index, nil
		}
		if shared.loading == nil {
			done := make(chan struct{})
			shared.loading = done
			shared.mu.Unlock()
			var index serviceIndex
			err := client.getJSONContext(ctx, client.sourceURL, &index)
			shared.mu.Lock()
			shared.loading = nil
			if err == nil {
				shared.index, shared.fetched = &index, time.Now()
			}
			shared.mu.Unlock()
			close(done)
			return index, err
		}
		done := shared.loading
		shared.mu.Unlock()
		select {
		case <-ctx.Done():
			return serviceIndex{}, ctx.Err()
		case <-done:
		}
	}
}
