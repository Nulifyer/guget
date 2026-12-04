// Package nuget holds the NuGet code above project reading and the feed:
// package edit planning (which files an add, update or remove changes and
// when it is refused), the refusal of a version that a shared version owner's
// projects cannot all restore, restore planning, and the restored package
// graph from dotnet package list. Adapter puts NuGet behind the ecosystem
// contract; the TUI and CLI do not use it yet.
package nuget
