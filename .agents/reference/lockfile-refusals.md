# Lockfiles guget leaves to restore

Guget writes lockfiles itself, and leaves one to restore, saying why, when it
cannot write exactly what the tool would. These are the known cases, counted
on real repositories on 2026-12-20. Later commits closed some of them, so run
the case before relying on a count. The cases without a count come from the
stale-entry checks against the real tools on 2026-12-30.

| Ecosystem | Left to restore | Candidate |
| --- | --- | --- |
| NuGet (9 repositories, 190 lockfiles) | Package pruning on net10 and later (80), conditional references (48), implicit NETFramework.ReferenceAssemblies (8), runtime identifiers, floating versions; a package outside another's upper limit (restore warns NU1608); a lockfile with a direct reference the SDK may have added; the same request locked at another version; a lockfile that differs from guget's resolution only in transitive entries | Read PackageOverrides.txt from the SDK packs |
| npm (14 lockfiles) | Nested or versioned overrides (4); peer conflicts (npm's ERESOLVE) that remain without the old entries of the edited packages, such as another workspace member keeping the old versions; trees that do not settle, where peers keep replacing each other (npm 11.21.3 runs forever on them too) | |
| bun (22 lockfiles) | Peers (8), tailwind oxide's bundled dependencies (4), trustedDependencies (3), overrides (2); bun.lockb, a binary format; a new package's peer that no copy in the tree fits (needs bun's peer selection); patched packages when the dedupe would move something; a workspace in bun.lock without package.json (`bun install` fails too). bun 1.3 only: a new package's range that fits several versions (bun's own result varies between runs), and an unchanged range in a workspace whose path has at most two characters | bun's peer selection |
| pnpm, yarn, deno (29 repositories) | pnpm peers (8) and workspace settings (4), yarn resolutions (8), deno jsr, redirects and peers (4); pnpm: a cycle of peers whose names depend on resolution order, and an optional peer whose versions or ranges changed (a plain update of debug with chalk, or of react-redux, on 10 to 12), `strictPeerDependencies` with a peer outside its range (a picked version is still written under pnpm 9 to 11, where `pnpm add` only warns), a package the compatibility table extends only from a later pnpm 11 release when `packageManager` names no exact one, a workspace project with the name of a package the table extends (before 11.28.1), a user's `packageExtensions`; deno: any package with peers, and workspace members | yarn 1 resolutions; pnpm optional peers; deno peers and workspaces |
| Python (15 repositories) | uv forks and exclude-newer-span, several versions of a package in Poetry (5), PDM partial groups (3), Poetry 1 lockfiles; pip-compile from pyproject.toml with extras, markers, URLs or dynamic dependencies. Poetry, PDM and pip-compile: an edit that adds or drops a package other than the one edited (the most common reason on real PyPI), a lock behind its manifest, pre-releases asked for or locked, markers of several conditions; Poetry and PDM: a package that has to move and is asked for with extras; Poetry: `~=`, `>`, `<=` and `==1.*` changes, `!=` before 2.5, one package twice for different Pythons, markers in Poetry 1, Poetry 1.1 and 1.2, picks on 1.3 and 1.4; uv: a resolution that would split further | Edits that add or drop packages |
| Gradle | Plugins outside the known list, Gradle before 8, buildSrc, toolchains other than JDK 21, the signing plugin; a locked module no declaration brings in; strict or rich versions in a module's metadata; a hand-edited version that is not published | |
| Cargo | A graph where no versions fit; a search past 50,000 steps | |
| Go | A `go.mod` that tidy would change (missing indirect, unused requirement); a `go` line that must rise | Write what `go mod tidy` writes |

yarn 2 and later checksums are of yarn's own re-zipped cache archives, and
gradle.lockfile needs Gradle's conflict resolution per configuration. Those
two are the hardest to match.
