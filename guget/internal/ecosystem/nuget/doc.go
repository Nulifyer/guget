// Package nuget holds the NuGet code above project reading and the feed:
// package edit planning (which files an add, update or remove changes and
// when it is refused), the refusal of a version that a shared version owner's
// projects cannot all restore, restore planning, and the restored package
// graph from dotnet package list. It is where the NuGet adapter will live.
package nuget
