# NuGet versions that dropped the project's .NET
1. DROPPED. For each .NETCoreApp target T (netcoreapp, net5.0+, platform variants), version v is Dropped when
   a. restore would accept v (Compatible or Fallback today),
   b. v has no .NETCoreApp group T can use, but has one for a newer .NET than T, and
   c. walking down from v, the nearest older LISTED STABLE version not itself in state (b) has a .NETCoreApp group T can use.
   `any` groups and missing groups are not evidence. Every other case keeps today's level. .NETFramework and netstandard targets
   are unaffected. Computed from registration data already fetched; no new requests; no package list.
2. SCOPE. Worst level over all targets and all projects sharing the version. Order Compatible < Fallback < Dropped < Unchecked <
   Incompatible.
3. POLICIES. compatible and compatible-stable (u, bulk, add, linked-project alignment) pass over Dropped. stable, a and the picker may
   take it. Nothing is downgraded.
4. LIFT. If every reference in scope is already on a Dropped version, Dropped no longer holds (8.0.0 -> 8.0.1).
5. COMPANIONS. Under those policies a version is also passed over when, in any restore it reaches, it needs, directly or through its
   dependencies, a direct reference at a version above the newest one u offers for that reference, and only Dropped or this rule
   keeps that newer version out. Worked out for all references together, until nothing changes; offers only move down, never below
   the version in use, so it ends. Uses Input.Capped.
   Dependencies of dependencies: list, assessment and display use only metadata already fetched. Before u, bulk, update or add
   chooses what to write, --dry-run included, missing metadata is fetched only for dependencies of the versions about to be written, when that restore has a direct reference
   held by 1 or 5; the result may lower the version written, and guget says so. A lowered
   version is checked the same way, until nothing changes. Only from sources the project may ask about that
   name. If it cannot be read, the direct check still applies and restore can still report NU1605.
   Reason: rules 1-4 alone write NU1605 (M.E.Http/Polly across projects; AWSSDK.S3 -> AWSSDK.Core -> System.IO.Hashing) where HEAD
   restores, and deadlock the vulnerable MessagePack pair.
6. SECURITY. Vulnerability advice may name a Dropped version as a fix (restore works); u and bulk never choose one for that reason.
7. WORDING. Detail only, no status: installed "8.0.0 has no net8.0 build"; held "no net8.0 build"; names only targets for which the
   version is in state (b). Never "unusable", "incompatible" or "does not support". Picker shows no check mark. JSON/CLI value
   `dropped`, documented. A blocker message must not tell the user to "update X first" when u withholds that X version.
8. DOCS: list may show a newer updateTarget than update writes (rule 5). netstandard libraries are not checked against the projects using them, nor are transitive packages. Changelog line says
   projects already on such a version are not moved.
Known accepted: ~114 of 986 popular packages held on net8.0, 248 of 979 on net6.0, many of which would have worked; one stub missed
below net6.0 (Microsoft.Win32.Registry.AccessControl 11.0.1); atf-only versions with no newer .NET group stay offered (NU1701).

Built in 9a322088. guget v1.12.0 gives the same targets as before that commit, so this is not a 2.0 regression.
