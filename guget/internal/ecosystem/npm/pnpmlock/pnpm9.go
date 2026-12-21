package pnpmlock

import (
	"context"
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// pnpm 9 writes the lockfile pnpm 10 writes for every change the writer
// covers, except that it orders a project's sections dependencies,
// optionalDependencies, devDependencies, and names among them too (its
// root keys); it records no libc, and reads overrides from package.json
// alone, which the caller passes as such.

var rootOrder9 = map[string]int{
	"lockfileVersion": 0, "settings": 1, "catalogs": 2, "overrides": 3, "packageExtensionsChecksum": 4,
	"pnpmfileChecksum": 5, "patchedDependencies": 6, "dependencies": 7, "optionalDependencies": 8,
	"devDependencies": 9, "dependenciesMeta": 10, "importers": 11, "packages": 12,
}

// pnpm9Compared are the pnpm 9 releases the writer was compared with.
var pnpm9Compared = [2]string{"9.0.0", "9.15.9"}

// catalogsSince9 is the first pnpm 9 that reads catalogs.
const catalogsSince9 = "9.5.0"

func pnpm9Covered(version string) string {
	v, ok := parseVersion(version)
	if !ok || int(v.Major) != 9 {
		return "pnpm 9 is covered only when the project pins its exact version"
	}
	if npmsemver.Compare(v, npmsemver.MustParse(pnpm9Compared[0])) < 0 || npmsemver.Compare(v, npmsemver.MustParse(pnpm9Compared[1])) > 0 {
		return fmt.Sprintf("pnpm %s is not covered (pnpm 9 only from %s to %s)", version, pnpm9Compared[0], pnpm9Compared[1])
	}
	return ""
}

// catalogs9 reports why pnpm 9 release version does not read the
// workspace's catalogs, or "".
func catalogs9(version string, catalogs map[string]map[string]string) string {
	for _, c := range catalogs {
		if len(c) == 0 {
			continue
		}
		if v, _ := parseVersion(version); npmsemver.Compare(v, npmsemver.MustParse(catalogsSince9)) < 0 {
			return fmt.Sprintf("pnpm %s reads no catalogs (pnpm 9 only from %s)", version, catalogsSince9)
		}
	}
	return ""
}

// sortImporters orders each importer's keys as order has them.
func sortImporters(lf *Node, order map[string]int) {
	if im := lf.Get("importers"); im != nil {
		for _, v := range im.Vals {
			sortDeep(v, priorityLess(order))
		}
	}
}

// build9 is build for pnpm 9: on the lockfile laid out as pnpm 10 writes
// it, laid out again as pnpm 9 writes it.
func build9(ctx context.Context, reg Registry, in Input) (*Result, error) {
	lf, err := Parse(in.Lockfile)
	if err != nil {
		return nil, unsupported("%v", err)
	}
	ims := lf.Get("importers")
	if ims == nil {
		return nil, unsupported("it has no importers")
	}
	for _, im := range ims.Vals {
		for _, sec := range im.Vals {
			for _, alias := range sec.KeyList() {
				if _, ok := rootOrder9[alias]; ok {
					return nil, unsupported("a project depends on %s, which pnpm 9 orders as a lockfile key", alias)
				}
			}
		}
	}
	check := lf.Clone()
	Sort(check)
	sortImporters(check, rootOrder9)
	again, err := Write(check)
	if err != nil || string(again) != string(in.Lockfile) {
		return nil, unsupported("it is not laid out as pnpm 9 writes it")
	}
	sortImporters(lf, rootOrder)
	full := in.Lockfile
	if in.Lockfile, err = Write(lf); err != nil {
		return nil, err
	}
	res, err := build(ctx, reg, in)
	if err != nil {
		return nil, err
	}
	out, err := Parse(res.Lockfile)
	if err != nil {
		return nil, err
	}
	sortImporters(out, rootOrder9)
	data, err := Write(out)
	if err != nil {
		return nil, err
	}
	return &Result{Lockfile: data, Changed: string(data) != string(full), Held: slices.Clone(res.Held)}, nil
}
