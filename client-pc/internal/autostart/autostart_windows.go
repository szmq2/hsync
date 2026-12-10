//go:build windows

// Package autostart manages the per-user Windows Run registry entry.
package autostart

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

const (
	runKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
	valueName = "hsync"
)

// Command returns the command line stored in the Run key.
func Command(configPath string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return "", err
	}
	cfg, err := filepath.Abs(configPath)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`"%s" sync --config "%s" --tray`, exe, cfg), nil
}

// GUICommand returns a command line that starts the desktop UI hidden in the
// notification area.
func GUICommand(configPath string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return "", err
	}
	cfg, err := filepath.Abs(configPath)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`"%s" --config "%s" --minimized`, exe, cfg), nil
}

// Enable registers hsync to start at login.
func Enable(configPath string) error {
	cmd, err := Command(configPath)
	if err != nil {
		return err
	}
	return setCommand(cmd)
}

// EnableGUI registers the desktop UI to start at login.
func EnableGUI(configPath string) error {
	cmd, err := GUICommand(configPath)
	if err != nil {
		return err
	}
	return setCommand(cmd)
}

func setCommand(cmd string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(valueName, cmd)
}

// Disable removes the login entry.
func Disable() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(valueName); err != nil && err != registry.ErrNotExist {
		return err
	}
	return nil
}

// Status returns the registered command, if any.
func Status() (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return "", false, err
	}
	defer k.Close()
	v, _, err := k.GetStringValue(valueName)
	if err == registry.ErrNotExist {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}
