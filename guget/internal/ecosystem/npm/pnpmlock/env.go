package pnpmlock

import "bytes"

// When the project pins pnpm, pnpm 12 writes a document of its own ahead
// of the lockfile, between "---" lines: pnpm itself, as
// packageManagerDependencies, and configDependencies. An edit of
// dependencies leaves it as it is.

// SplitEnv splits pnpm-lock.yaml into that document, with its markers, and
// the lockfile; env is nil when there is none.
func SplitEnv(data []byte) (env, main []byte) {
	if !bytes.HasPrefix(data, []byte("---\n")) {
		return nil, data
	}
	i := bytes.Index(data[4:], []byte("\n---\n"))
	if i < 0 {
		return nil, data
	}
	cut := 4 + i + len("\n---\n")
	return data[:cut], data[cut:]
}

// checkEnv refuses a pnpm document that pnpm would write again: one that
// records another pnpm than the one pinned, or config dependencies.
func checkEnv(env []byte, in Input) error {
	if in.Major != 12 {
		// pnpm 10 writes none; pnpm 11 is not compared with yet.
		return unsupported("it has a pnpm document, which only pnpm 12 is compared with")
	}
	doc, err := Parse(env[len("---\n") : len(env)-len("---\n")])
	if err != nil {
		return unsupported("its pnpm document: %v", err)
	}
	for _, k := range doc.KeyList() {
		switch k {
		case "lockfileVersion", "importers", "packages", "snapshots":
		default:
			return unsupported("its pnpm document has %s", k)
		}
	}
	if v := doc.Get("lockfileVersion"); v == nil || v.S != "9.0" {
		return unsupported("its pnpm document is not version 9.0")
	}
	ims := doc.Get("importers")
	if ims == nil || ims.Len() != 1 || ims.Get(".") == nil {
		return unsupported("its pnpm document has other importers than .")
	}
	im := ims.Get(".")
	for i, k := range im.KeyList() {
		v := im.Vals[i]
		switch {
		case k == "configDependencies" && v.Kind == Map && v.Len() == 0:
		case k == "packageManagerDependencies" && v.Kind == Map && v.Get("pnpm") != nil:
			for j, name := range v.KeyList() {
				pm := v.Vals[j]
				if name != "pnpm" && name != "@pnpm/exe" {
					return unsupported("its pnpm document records %s", name)
				}
				if got := pm.Str("version"); got != in.Version || pm.Str("specifier") != in.Version {
					return unsupported("its pnpm document records pnpm %s, not the pinned %s", got, in.Version)
				}
			}
		default:
			return unsupported("its pnpm document has %s", k)
		}
	}
	if im.Get("packageManagerDependencies") == nil {
		return unsupported("its pnpm document records no pnpm")
	}
	return nil
}
