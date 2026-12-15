//go:build !unix

package blockwriter

import (
	"context"
	"os"
)

func cacheLock(context.Context, string, bool) (*os.File, error) {
	return nil, os.ErrInvalid
}

func unlockCache(*os.File) error { return nil }
