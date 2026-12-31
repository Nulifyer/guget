package pypi

import (
	"context"
	"errors"
	"sync"
)

// lockReader reads what the index says of the packages a resolution looks
// at, each once.
type lockReader struct {
	a     *Adapter
	ctx   context.Context
	index func(name string) string
	// read is the metadata of a version as the tool reads it.
	read func(ctx context.Context, index string, page *projectPage, name string, v Version) (*packageMeta, error)

	mu    sync.Mutex
	pages map[string]*projectPage
	metas map[string]*packageMeta
	lists map[string][]requirement
}

func newLockReader(ctx context.Context, a *Adapter, index func(string) string) *lockReader {
	read := func(ctx context.Context, index string, page *projectPage, _ string, v Version) (*packageMeta, error) {
		return a.coreMetadata(ctx, index, page, v)
	}
	return &lockReader{a: a, ctx: ctx, index: index, read: read, pages: map[string]*projectPage{}, metas: map[string]*packageMeta{}, lists: map[string][]requirement{}}
}

// page is name's page. why is set when the index has none.
func (r *lockReader) page(name string) (page *projectPage, why string, err error) {
	r.mu.Lock()
	page = r.pages[name]
	r.mu.Unlock()
	if page != nil {
		return page, "", nil
	}
	page, err = r.a.page(r.ctx, pageKey{r.index(name), name})
	if err != nil {
		if isNotFound(err) {
			return nil, "the index has no " + name, nil
		}
		return nil, "", err
	}
	r.mu.Lock()
	r.pages[name] = page
	r.mu.Unlock()
	return page, "", nil
}

// meta is the metadata of name at v. why is set when the index does not
// serve it.
func (r *lockReader) meta(name string, v Version) (m *packageMeta, why string, err error) {
	key := name + "==" + v.String()
	r.mu.Lock()
	m = r.metas[key]
	r.mu.Unlock()
	if m != nil {
		return m, "", nil
	}
	page, why, err := r.page(name)
	if err != nil || why != "" {
		return nil, why, err
	}
	m, err = r.read(r.ctx, r.index(name), page, name, v)
	if errors.As(err, new(unpublishedMetadata)) {
		return nil, "the index does not serve the metadata of " + name + " " + v.String(), nil
	}
	if err != nil {
		return nil, "", err
	}
	r.mu.Lock()
	r.metas[key] = m
	r.mu.Unlock()
	return m, "", nil
}

// requires are the requirements of name at v, parsed, in the index's order.
func (r *lockReader) requires(name string, v Version) (list []requirement, why string, err error) {
	key := name + "==" + v.String()
	r.mu.Lock()
	list, known := r.lists[key]
	r.mu.Unlock()
	if known {
		return list, "", nil
	}
	m, why, err := r.meta(name, v)
	if err != nil || why != "" {
		return nil, why, err
	}
	for _, line := range m.requires {
		q, err := parseRequirement(line)
		if err != nil || q.url != "" {
			return nil, name + " " + v.String() + " has a requirement guget does not read", nil
		}
		list = append(list, q)
	}
	r.mu.Lock()
	r.lists[key] = list
	r.mu.Unlock()
	return list, "", nil
}

// requiresPython is the Requires-Python of the files of name at v.
func (r *lockReader) requiresPython(name string, v Version) string {
	r.mu.Lock()
	page := r.pages[name]
	r.mu.Unlock()
	if page != nil {
		for _, f := range page.files {
			if f.version == v.String() {
				return f.requiresPython
			}
		}
	}
	return ""
}

// warm reads the pages of names, and the metadata of those at a version, at
// the same time. What fails is read again where it is needed.
func (r *lockReader) warm(names map[string]*Version) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentFetches)
	for name, v := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if _, why, err := r.page(name); err == nil && why == "" && v != nil {
				_, _, _ = r.meta(name, *v)
			}
		}()
	}
	wg.Wait()
}

// warmRequired reads the pages of what list requires.
func (r *lockReader) warmRequired(list []lockDep) {
	names := map[string]*Version{}
	for _, d := range list {
		base, _ := splitExtraName(d.name)
		r.mu.Lock()
		if r.pages[base] == nil && base != needPython.name {
			names[base] = nil
		}
		r.mu.Unlock()
	}
	if len(names) > 1 {
		r.warm(names)
	}
}

// relockWhy is why a lockfile is left: what stopped the full resolution, or
// what the edit alone met when no versions fit together.
func relockWhy(why, stopped string) string {
	if stopped == noVersionsFit || stopped == noPinsFit {
		return because(why, stopped)
	}
	return stopped
}

const (
	noVersionsFit = "no versions fit together"
	noPinsFit     = "no versions fit with the old pins"
)
