//go:build !windows

package desktop

import (
	"context"
	"errors"
)

// Run is unavailable outside Windows.
func Run(opts Options) error {
	return errors.New("desktop UI is only supported on Windows")
}

// SetContext is a no-op outside Windows.
func (s *Service) SetContext(ctx context.Context) {}

// PickDirectory is unavailable outside Windows.
func (s *Service) PickDirectory(current string) (string, error) {
	return "", errors.New("folder picker is only supported on Windows")
}
