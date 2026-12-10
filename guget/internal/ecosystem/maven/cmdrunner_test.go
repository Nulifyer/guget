package maven

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// cmdRunner runs a command and returns its standard output; the oracle
// tests run the real tools through one.
type cmdRunner func(ctx context.Context, cmd ecosystem.Command) ([]byte, error)
