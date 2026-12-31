package pypi

import (
	"context"
	"errors"
	"slices"
	"strings"
)

var errTwoWheels = errors.New("its wheels for Python 2 and 3 say different things")

// poetryMetadata is a version's metadata from where Poetry reads it: PyPI's
// JSON API, which spells some requirements other than the files do, and for
// another index, or a version the API knows no requirements of, a wheel.
func (a *Adapter) poetryMetadata(ctx context.Context, index string, page *projectPage, name string, v Version) (*packageMeta, error) {
	var api *packageMeta
	if publicIndex(index) {
		var err error
		if api, err = a.jsonAPI(ctx, index, name, v.String()); err != nil || api.requires != nil {
			return api, err
		}
	}
	both, any2, any3, first, sdist := poetryWheels(page, v)
	pick := both
	for _, f := range []*distFile{any3, any2, first, sdist} {
		if pick == nil {
			pick = f
		}
	}
	if pick != nil && !pick.coreMetadata {
		pick = nil
	}
	m, err := a.fileMetadata(ctx, index, pick, v)
	if err != nil {
		return nil, err
	}
	if both == nil && any2 != nil && any3 != nil {
		// Poetry joins the two, which guget does only when they agree.
		if !any2.coreMetadata {
			return nil, unpublishedMetadata{errTwoWheels}
		}
		other, err := a.fileMetadata(ctx, index, any2, v)
		if err != nil {
			return nil, err
		}
		if other.python != m.python || !slices.Equal(other.requires, m.requires) {
			return nil, unpublishedMetadata{errTwoWheels}
		}
	}
	if api != nil {
		if api.requires = m.requires; api.python == "" {
			api.python = m.python
		}
		return api, nil
	}
	return m, nil
}

// poetryWheels are the files of v Poetry reads metadata from, in the order it
// prefers them: a wheel for both Python 2 and 3, for one of them, the first
// for a platform, and the first sdist.
func poetryWheels(page *projectPage, v Version) (both, any2, any3, first, sdist *distFile) {
	_, all := page.yanked[v.String()]
	for i := range page.files {
		f := &page.files[i]
		if f.version != v.String() || f.url == "" || f.yanked && !all {
			continue
		}
		stem, wheel := strings.CutSuffix(f.filename, ".whl")
		parts := strings.Split(stem, "-")
		switch n := len(parts); {
		case !wheel:
			if sdist == nil {
				sdist = f
			}
		case n < 5:
		case parts[n-2] != "none" || parts[n-1] != "any":
			if first == nil {
				first = f
			}
		case parts[n-3] == "py2.py3":
			both = f
		case parts[n-3] == "py2":
			any2 = f
		default:
			any3 = f
		}
	}
	return both, any2, any3, first, sdist
}
