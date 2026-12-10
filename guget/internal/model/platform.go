package model

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// PlatformLabel is what project declares it runs on, the limit u's version
// is judged against, named the same way in every ecosystem: "node >=18",
// "python >=3.8", "rust 1.70", "go 1.20", "java 17", or NuGet's target
// frameworks ("net8.0, net48"). Empty when the project declares none, or
// its ecosystem has no such check (LibMan).
func PlatformLabel(project ecosystem.Project) string {
	var prefix string
	switch project.Ecosystem {
	case ecosystem.Cargo:
		prefix = "rust " // rust-version as written
	case ecosystem.PyPI:
		prefix = "python " // requires-python as written
	case ecosystem.Maven:
		prefix = "java " // the Java release the build compiles for
	}
	labels := make([]string, 0, len(project.Platforms))
	for _, p := range project.Platforms {
		if p = strings.TrimSpace(p); p != "" {
			labels = append(labels, prefix+p)
		}
	}
	return strings.Join(labels, ", ")
}
