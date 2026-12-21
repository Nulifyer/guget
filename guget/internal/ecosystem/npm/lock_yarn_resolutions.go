package npm

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// yarnV1Resolution is one entry of a yarn 1 root's resolutions: the
// dependencies on name its glob matches resolve to name@rng instead.
type yarnV1Resolution struct {
	key, name, rng string
	// parent is the package whose dependencies on name it matches: for
	// "parent/name" only below the root's own parent, for
	// "**/parent/name" (any) below every parent. "" for "name" and
	// "**/name", which match every dependency on name below the root.
	parent string
	any    bool
}

func (r yarnV1Resolution) pattern() string { return r.name + "@" + r.rng }

// parseYarnV1Resolutions reads the root's resolutions in yarn's order:
// "name", "**/name", "parent/name" and "**/parent/name" keys, semver
// ranges for values.
// Other forms are refused.
func parseYarnV1Resolutions(root []byte) ([]yarnV1Resolution, error) {
	obj, err := arbor.ParseObject(root)
	if err != nil {
		return nil, err
	}
	v := obj.Get("resolutions")
	if v == nil {
		return nil, nil
	}
	res, ok := v.(*arbor.Object)
	if !ok {
		return nil, refuse("resolutions is not an object")
	}
	var out []yarnV1Resolution
	for _, key := range res.Keys() {
		rng, ok := res.Get(key).(string)
		if !ok {
			return nil, refuse("resolutions %s is not a string", key)
		}
		// A key of digits only comes first in a JavaScript object.
		if strings.Trim(key, "0123456789") == "" {
			return nil, refuse("resolutions %s is a form guget does not read", key)
		}
		segs := yarnPackagePath(key)
		if strings.HasSuffix(key, "/") || strings.Contains(key, "//") || strings.HasSuffix(key, "*") || strings.Join(segs, "/") != key {
			return nil, refuse("resolutions %s is a form guget does not read", key)
		}
		r := yarnV1Resolution{key: key, name: segs[len(segs)-1], rng: rng}
		switch {
		case len(segs) == 1:
		case len(segs) == 2 && segs[0] == "**":
		case len(segs) == 2 && berryKeyName.MatchString(segs[0]):
			r.parent = segs[0]
		case len(segs) == 3 && segs[0] == "**" && berryKeyName.MatchString(segs[1]):
			r.parent, r.any = segs[1], true
		default:
			return nil, refuse("resolutions %s is a form guget does not read", key)
		}
		if !berryKeyName.MatchString(r.name) {
			return nil, refuse("resolutions %s is a form guget does not read", key)
		}
		if _, err := npmsemver.ParseRange(rng); err != nil || exoticSpec.MatchString(rng) {
			return nil, refuse("resolutions %s is not a registry range", key)
		}
		out = append(out, r)
	}
	return out, nil
}

// yarnPackagePath splits a resolutions key into its packages, a scope
// and its name together, as yarn 1 does.
func yarnPackagePath(key string) []string {
	var out []string
	for rest := key; rest != ""; {
		seg, after, _ := strings.Cut(rest, "/")
		if strings.HasPrefix(seg, "@") && after != "" {
			name, after2, _ := strings.Cut(after, "/")
			seg, after = seg+"/"+name, after2
		}
		out = append(out, seg)
		rest = after
	}
	return out
}

// yarnV1Match is the resolution yarn 1 gives a dependency on name below
// the root: the first in order whose glob matches. parent is the package
// (or workspace) whose dependency it is; top says the parent is one of
// the root's own (or a resolution's) patterns, read as the root's.
func yarnV1Match(rs []yarnV1Resolution, name, parent string, top bool) (yarnV1Resolution, bool) {
	for _, r := range rs {
		if r.name == name && (r.parent == "" || r.parent == parent && (r.any || top)) {
			return r, true
		}
	}
	return yarnV1Resolution{}, false
}
