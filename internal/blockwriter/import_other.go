//go:build !linux

package blockwriter

import (
	"context"

	"gitea.com/tnthub/tnt/internal/api"
)

// Import is not available outside Linux.
func Import(_ context.Context, _ *api.Client, _ api.Block, _ string, _ bool) (ImportResult, error) {
	return ImportResult{}, CheckHost()
}
