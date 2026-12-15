//go:build !linux

package blockwriter

import "os"

func reserveFile(_ *os.File, _, _ int64) error { return nil }
