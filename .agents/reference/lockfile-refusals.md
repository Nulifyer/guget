# Lockfiles guget leaves to restore

Guget writes lockfiles itself, and leaves one to restore, saying why, when it
cannot write exactly what the tool would. These are the known cases, counted
on real repositories on 2026-12-20. Later commits closed some of them, so run
the case before relying on a count.

| Ecosystem | Left to restore | Candidate |
| --- | --- | --- |
| NuGet (9 repositories, 190 lockfiles) | Package pruning on net10 and later (80), conditional references (48), implicit NETFramework.ReferenceAssemblies (8), runtime identifiers, floating versions | Read PackageOverrides.txt from the SDK packs |
| npm (14 lockfiles) | Nested or versioned overrides (4); peer conflicts (npm's ERESOLVE) that remain without the old entries of the edited packages, such as another workspace member keeping the old versions; trees that do not settle, where peers keep replacing each other (npm 11.21.3 runs forever on them too) | |
| bun (22 lockfiles) | Peers (8), tailwind oxide's bundled dependencies (4), trustedDependencies (3), overrides (2); bun.lockb, a binary format | |
| pnpm, yarn, deno (29 repositories) | pnpm peers (8) and workspace settings (4), yarn resolutions (8), deno jsr, redirects and peers (4) | yarn 1 resolutions |
| Python (15 repositories) | uv forks and exclude-newer-span, several versions of a package in Poetry (5), PDM partial groups (3), Poetry 1 lockfiles; pip-compile from pyproject.toml with extras, markers, URLs or dynamic dependencies | |
| Gradle | Plugins outside the known list, Gradle before 8, buildSrc, toolchains other than JDK 21, the signing plugin | |

yarn 2 and later checksums are of yarn's own re-zipped cache archives, and
gradle.lockfile needs Gradle's conflict resolution per configuration. Those
two are the hardest to match.
