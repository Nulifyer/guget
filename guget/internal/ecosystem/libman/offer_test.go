package libman

import (
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/updates"
)

// latestFor is the latest stable version of r: the newest listed one.
func latestFor(r ecosystem.Assessment) string {
	return updates.Choose(updates.Input{V: npm.ExactVersioning{}, Versions: r.Versions, Recommended: r.Recommended}, updates.Stable).Latest
}
