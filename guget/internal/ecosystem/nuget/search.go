package nuget

import (
	"strings"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// SearchServices are the services a search for query asks. A query is the
// user's text, so every source hears it, as with dotnet package search,
// with one exception for privacy: when package source mapping lets some
// non-public source supply query read as a package ID, and does not let
// nuget.org supply it, the query names a private package ("Contoso.Secret"
// under a Contoso.* mapping), and nuget.org does not hear it. A private
// source always hears the query: telling it a public name reveals nothing.
//
// allows reports whether the mapping in effect lets a service supply a
// package ID.
func SearchServices[S nugetconfig.Service](services []S, query string, allows func(S, string) bool) []S {
	private := false
	for _, s := range services {
		if !PublicSearchSource(s.SourceName(), s.SourceURL()) && allows(s, query) {
			private = true
			break
		}
	}
	if !private {
		return services
	}
	var out []S
	for _, s := range services {
		if PublicSearchSource(s.SourceName(), s.SourceURL()) && !allows(s, query) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// PublicSearchSource reports whether a source is nuget.org: its V3 index,
// or the key NuGet's own default configuration gives it.
func PublicSearchSource(name, url string) bool {
	return publicSource(url) || strings.EqualFold(name, "nuget.org")
}
