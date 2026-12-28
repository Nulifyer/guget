package npm

import (
	"context"
	"strings"
	"testing"
)

const patchedLock = "lockfileVersion: '9.0'\nimporters:\n  .:\n    dependencies:\n      left-pad:\n        specifier: ^1.3.0\n        version: 1.3.0\n      zod:\n        specifier: ^3.22.0\n        version: 3.22.4\n"

func TestUpdateRefusesToLeaveAPnpmPatchUnused(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, manifest, lock, pkg, version, refusal string
	}{
		{name: "exact key", yaml: "patchedDependencies:\n  left-pad@1.3.0: patches/left-pad@1.3.0.patch\n",
			pkg: "left-pad", version: "1.3.1", refusal: "pnpm-workspace.yaml patches left-pad@1.3.0 with patches/left-pad@1.3.0.patch"},
		{name: "range the new version leaves", yaml: "patchedDependencies:\n  \"zod@~3.22.0\": patches/zod.patch\n",
			pkg: "zod", version: "3.23.0", refusal: "zod@~3.22.0"},
		{name: "range the new version keeps", yaml: "patchedDependencies:\n  \"zod@^3.22.0\": patches/zod.patch\n", pkg: "zod", version: "3.23.0"},
		{name: "bare name", yaml: "patchedDependencies:\n  left-pad: patches/left-pad.patch\n", pkg: "left-pad", version: "1.3.1"},
		{name: "allowed", yaml: "patchedDependencies:\n  left-pad@1.3.0: patches/x.patch\nallowUnusedPatches: true\n", pkg: "left-pad", version: "1.3.1"},
		{name: "another package still installs it", yaml: "patchedDependencies:\n  left-pad@1.3.0: patches/x.patch\n",
			lock: patchedLock + "snapshots:\n  pad-user@1.0.0:\n    dependencies:\n      left-pad: 1.3.0\n", pkg: "left-pad", version: "1.3.1"},
		{name: "pnpm 10 reads package.json", manifest: `,"packageManager":"pnpm@10.4.0","pnpm":{"patchedDependencies":{"left-pad@1.3.0":"patches/x.patch"}}`,
			pkg: "left-pad", version: "1.3.1", refusal: "package.json patches left-pad@1.3.0"},
		{name: "pnpm 11 ignores package.json", manifest: `,"pnpm":{"patchedDependencies":{"left-pad@1.3.0":"patches/x.patch"}}`, pkg: "left-pad", version: "1.3.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := tc.lock
			if lock == "" {
				lock = patchedLock
			}
			files := map[string]string{
				"package.json":   `{"name":"p","dependencies":{"left-pad":"^1.3.0","zod":"^3.22.0"}` + tc.manifest + `}`,
				"pnpm-lock.yaml": lock,
			}
			if tc.yaml != "" {
				files["pnpm-workspace.yaml"] = tc.yaml
			}
			a, p := toolProject(t, "pnpm", files)
			_, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, depIndex(t, p, tc.pkg), tc.version))
			switch {
			case tc.refusal == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal) || !strings.Contains(err.Error(), "allowUnusedPatches")):
				t.Errorf("error = %v, want one naming %q", err, tc.refusal)
			}
		})
	}
}
