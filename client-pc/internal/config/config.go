// Package config loads the PC client TOML configuration described in
// protocol/v1.md §5.3.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is the on-disk client configuration.
type Config struct {
	Device   DeviceConfig    `toml:"device"`
	Client   ClientConfig    `toml:"client"`
	SyncSets []SyncSetConfig `toml:"sync_sets"`

	Path string `toml:"-"`
}

// DeviceConfig identifies the client device and server.
type DeviceConfig struct {
	Name      string `toml:"name"`
	ServerURL string `toml:"server_url"`
	Token     string `toml:"token"`
	TokenFile string `toml:"token_file"`
}

// ClientConfig holds runtime tuning.
type ClientConfig struct {
	Workers           int    `toml:"workers"`
	RescanIntervalSec int    `toml:"rescan_interval_sec"`
	StateDir          string `toml:"state_dir"`
	AutoConfirmDelete bool   `toml:"auto_confirm_delete"`
}

// SyncSetConfig subscribes one server sync set to a local directory.
type SyncSetConfig struct {
	ID        string   `toml:"id"`
	LocalRoot string   `toml:"local_root"`
	Ignore    []string `toml:"ignore"`
}

// DefaultPath returns the default config location on the current OS.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "hsync", "config.toml"), nil
}

// Load reads and validates a TOML config.
func Load(path string) (*Config, error) {
	if path == "" {
		def, err := DefaultPath()
		if err != nil {
			return nil, err
		}
		path = def
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	cfg.Path = path

	base := filepath.Dir(path)
	cfg.Device.Name = strings.TrimSpace(cfg.Device.Name)
	cfg.Device.ServerURL = strings.TrimRight(strings.TrimSpace(cfg.Device.ServerURL), "/")
	if cfg.Device.Name == "" {
		return nil, errors.New("device.name is required")
	}
	if cfg.Device.ServerURL == "" {
		return nil, errors.New("device.server_url is required")
	}
	if cfg.Device.Token == "" && cfg.Device.TokenFile == "" {
		return nil, errors.New("device.token or device.token_file is required")
	}
	if cfg.Device.TokenFile != "" && !filepath.IsAbs(cfg.Device.TokenFile) {
		cfg.Device.TokenFile = filepath.Join(base, cfg.Device.TokenFile)
	}
	if cfg.Client.StateDir == "" {
		cfg.Client.StateDir = filepath.Join(base, "state")
	} else if !filepath.IsAbs(cfg.Client.StateDir) {
		cfg.Client.StateDir = filepath.Join(base, cfg.Client.StateDir)
	}
	if cfg.Client.Workers <= 0 {
		cfg.Client.Workers = 4
	}
	if cfg.Client.Workers > 16 {
		cfg.Client.Workers = 16
	}
	if cfg.Client.RescanIntervalSec <= 0 {
		cfg.Client.RescanIntervalSec = 300
	}
	seen := map[string]bool{}
	for i := range cfg.SyncSets {
		ss := &cfg.SyncSets[i]
		ss.ID = strings.TrimSpace(ss.ID)
		if ss.ID == "" {
			return nil, fmt.Errorf("sync_sets[%d].id is required", i)
		}
		if seen[ss.ID] {
			return nil, fmt.Errorf("duplicate sync set id %q", ss.ID)
		}
		seen[ss.ID] = true
		if ss.LocalRoot == "" {
			return nil, fmt.Errorf("sync_sets[%d].local_root is required", i)
		}
		if !filepath.IsAbs(ss.LocalRoot) {
			ss.LocalRoot = filepath.Join(base, ss.LocalRoot)
		}
		ss.LocalRoot = filepath.Clean(ss.LocalRoot)
	}
	for i := 0; i < len(cfg.SyncSets); i++ {
		for j := i + 1; j < len(cfg.SyncSets); j++ {
			a := cfg.SyncSets[i]
			b := cfg.SyncSets[j]
			if RootsOverlap(a.LocalRoot, b.LocalRoot) {
				return nil, fmt.Errorf(
					"本地目录重叠：同步集 %q（%s）与 %q（%s）不能相同或互为父子目录；请修改 %s 中对应的 local_root 后重试",
					a.ID, a.LocalRoot, b.ID, b.LocalRoot, path,
				)
			}
		}
	}
	return &cfg, nil
}

// RootsOverlap reports whether two local roots point to the same directory or
// one is the parent of the other. Paths are cleaned and compared
// case-insensitively, matching Windows semantics.
func RootsOverlap(a, b string) bool {
	a = strings.ToLower(filepath.Clean(a))
	b = strings.ToLower(filepath.Clean(b))
	if a == b {
		return true
	}
	return pathWithin(a, b) || pathWithin(b, a)
}

func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	sep := string(filepath.Separator)
	return rel != ".." && !strings.HasPrefix(rel, ".."+sep)
}

// Token returns the bearer token, preferring the token file.
func (c *Config) Token() (string, error) {
	if c.Device.TokenFile != "" {
		raw, err := os.ReadFile(c.Device.TokenFile)
		if err != nil {
			return "", fmt.Errorf("read token file: %w", err)
		}
		token := strings.TrimSpace(string(raw))
		if token == "" {
			return "", errors.New("token file is empty")
		}
		return token, nil
	}
	return strings.TrimSpace(c.Device.Token), nil
}
