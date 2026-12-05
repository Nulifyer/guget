package main

// A project's NuGet audit configuration decides which advisories restore
// reports; the vulnerability data it is checked against comes from the feed
// package (internal/ecosystem/nuget/feed, nuget_audit.go).

import (
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// auditReports says whether restore reports the advisory for any of the
// projects. Without projects nothing is known to hide it.
func auditReports(projects []*msbuild.ParsedProject, advisory feed.PackageVulnerability) bool {
	if len(projects) == 0 {
		return true
	}
	for _, project := range projects {
		if project == nil || project.Audit.Reports(int(advisory.Severity), advisory.AdvisoryURL) {
			return true
		}
	}
	return false
}

// reportedAdvisories keeps the advisories restore reports for any of the
// projects.
func reportedAdvisories(advisories []InstalledAdvisory, projects []*msbuild.ParsedProject) []InstalledAdvisory {
	var kept []InstalledAdvisory
	for _, advisory := range advisories {
		if auditReports(projects, advisory.PackageVulnerability) {
			kept = append(kept, advisory)
		}
	}
	return kept
}

// reportedVulnerabilities keeps the vulnerabilities restore reports for any
// of the projects.
func reportedVulnerabilities(vulnerabilities []feed.PackageVulnerability, projects []*msbuild.ParsedProject) []feed.PackageVulnerability {
	var kept []feed.PackageVulnerability
	for _, vulnerability := range vulnerabilities {
		if auditReports(projects, vulnerability) {
			kept = append(kept, vulnerability)
		}
	}
	return kept
}
