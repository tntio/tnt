//go:build !linux

package cli

import (
	"context"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockwriter"
)

func startBlockMountDaemon(ctx context.Context, conn *platformConn, block api.Block, mountpoint string, readOnly bool, env *Env) error {
	return blockwriter.CheckHost()
}
