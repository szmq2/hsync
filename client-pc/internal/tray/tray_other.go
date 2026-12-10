//go:build !windows

package tray

import (
	"context"
	"errors"

	"hsync/client-pc/internal/syncer"
)

// Run is unavailable outside Windows.
func Run(ctx context.Context, cancel context.CancelFunc, eng *syncer.Engine, configPath string) error {
	return errors.New("tray is only supported on Windows")
}
