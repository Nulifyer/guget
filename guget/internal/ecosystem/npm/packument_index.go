package npm

import (
	"slices"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// packumentIndex is what Blockers reads of a package document, worked out
// once: it is asked about every declaration of a project for every version
// an update weighs, on each move of the TUI's cursor.
type packumentIndex struct {
	once   sync.Once
	newest []indexedVersion

	mu    sync.Mutex
	asked map[string]bool
	peers map[string][]peerAsk
	takes map[string]string
}

// indexedVersion is one published version, parsed.
type indexedVersion struct {
	raw     string
	version npmsemver.Version
}

// peerAsk is what one version asks of a peer.
type peerAsk struct {
	indexedVersion
	// asks is false for a version without the peer, or with a range that
	// does not parse: any version of the peer will do.
	asks   bool
	stated string
	want   npmsemver.Range
}

// newestFirst are the document's versions that parse, newest first.
func (d *packument) newestFirst() []indexedVersion {
	d.index.once.Do(func() {
		d.index.newest = make([]indexedVersion, 0, len(d.Versions))
		for raw := range d.Versions {
			if v, err := npmsemver.Parse(raw); err == nil {
				d.index.newest = append(d.index.newest, indexedVersion{raw, v})
			}
		}
		slices.SortFunc(d.index.newest, func(a, b indexedVersion) int { return npmsemver.Compare(b.version, a.version) })
	})
	return d.index.newest
}

// peerAsks is what each version, newest first, asks of the peer name; nil
// when none asks anything.
func (d *packument) peerAsks(name string) []peerAsk {
	d.index.mu.Lock()
	defer d.index.mu.Unlock()
	if d.index.asked == nil {
		d.index.asked = d.askedPeers()
		d.index.peers = make(map[string][]peerAsk)
	}
	if !d.index.asked[name] {
		return nil
	}
	if asks, ok := d.index.peers[name]; ok {
		return asks
	}
	out := make([]peerAsk, 0, len(d.newestFirst()))
	for _, v := range d.newestFirst() {
		ask := peerAsk{indexedVersion: v}
		m := d.Versions[v.raw]
		if stated, ok := m.PeerDependencies.strings()[name]; ok {
			if want, err := npmsemver.ParseRangeLoose(stated); err == nil {
				ask.asks, ask.stated, ask.want = true, stated, want
			}
		}
		out = append(out, ask)
	}
	d.index.peers[name] = out
	return out
}

// askedPeers are the peers any version names. Few packages are peers of
// one another, so most questions end here. Versions mostly repeat the
// field of the one before, which is then read once.
func (d *packument) askedPeers() map[string]bool {
	names, read := map[string]bool{}, map[string]bool{}
	for _, m := range d.Versions {
		if len(m.PeerDependencies) == 0 || read[string(m.PeerDependencies)] {
			continue
		}
		read[string(m.PeerDependencies)] = true
		for name := range m.PeerDependencies.strings() {
			names[name] = true
		}
	}
	return names
}

// taken is newestIn(d, spec, through), worked out once for each spec and
// gate, which names what through lets by.
func (d *packument) taken(spec, gate string, through func(string) bool) string {
	d.index.mu.Lock()
	defer d.index.mu.Unlock()
	key := spec + "\x00" + gate
	version, ok := d.index.takes[key]
	if !ok {
		version = newestIn(d, spec, through)
		if d.index.takes == nil {
			d.index.takes = make(map[string]string)
		}
		d.index.takes[key] = version
	}
	return version
}
