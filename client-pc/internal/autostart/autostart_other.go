//go:build !windows

package autostart

import "errors"

// Command is unavailable outside Windows.
func Command(configPath string) (string, error) {
	return "", errors.New("autostart is only supported on Windows")
}

// Enable is unavailable outside Windows.
func Enable(configPath string) error {
	return errors.New("autostart is only supported on Windows")
}

// GUICommand is unavailable outside Windows.
func GUICommand(configPath string) (string, error) {
	return "", errors.New("autostart is only supported on Windows")
}

// EnableGUI is unavailable outside Windows.
func EnableGUI(configPath string) error {
	return errors.New("autostart is only supported on Windows")
}

// Disable is unavailable outside Windows.
func Disable() error {
	return errors.New("autostart is only supported on Windows")
}

// Status is unavailable outside Windows.
func Status() (string, bool, error) {
	return "", false, errors.New("autostart is only supported on Windows")
}
