package libman

import (
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/updates"
)

// latestFor is what a writes from r: the newest listed stable version.
func latestFor(r ecosystem.Assessment) string {
	return updates.Choose(updates.Input{V: npm.ExactVersioning{}, Versions: r.Versions, Recommended: r.Recommended}, updates.Stable).Latest
}
