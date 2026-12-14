// Package desktop provides the Wails-based Windows desktop UI for hsync.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"hsync/client-pc/internal/api"
	"hsync/client-pc/internal/autostart"
	"hsync/client-pc/internal/config"
	"hsync/client-pc/internal/syncer"
)

// Options configures the desktop application.
type Options struct {
	Version     string
	ConfigPath  string
	StartHidden bool
}

// DefaultIgnore returns the ignore rules suggested to new setups.
func DefaultIgnore() []string {
	return []string{".git/**", "**/.DS_Store", "**/Thumbs.db", "**/*.tmp", "**/~$*"}
}

// Bootstrap describes the initial UI state.
type Bootstrap struct {
	Version       string   `json:"version"`
	ConfigPath    string   `json:"configPath"`
	Configured    bool     `json:"configured"`
	Running       bool     `json:"running"`
	Starting      bool     `json:"starting"`
	Paused        bool     `json:"paused"`
	LastError     string   `json:"lastError"`
	DeviceName    string   `json:"deviceName"`
	ServerURL     string   `json:"serverUrl"`
	DefaultIgnore []string `json:"defaultIgnore"`
}

// RemoteSyncSet is one sync set granted to the device.
type RemoteSyncSet struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Mode          string `json:"mode"`
	RootPath      string `json:"rootPath"`
	SuggestedRoot string `json:"suggestedRoot"`
}

// ConnectionInfo is the result of validating a server URL and token.
type ConnectionInfo struct {
	DeviceName    string          `json:"deviceName"`
	ServerVersion string          `json:"serverVersion"`
	SyncSets      []RemoteSyncSet `json:"syncSets"`
}

// SetupSyncSet maps one remote sync set to a local directory.
type SetupSyncSet struct {
	ID        string   `json:"id"`
	LocalRoot string   `json:"localRoot"`
	Ignore    []string `json:"ignore"`
}

// SetupRequest is submitted by the first-run wizard.
type SetupRequest struct {
	ServerURL string         `json:"serverUrl"`
	Token     string         `json:"token"`
	Workers   int            `json:"workers"`
	SyncSets  []SetupSyncSet `json:"syncSets"`
}

// SettingsSyncSet is one editable sync set.
type SettingsSyncSet struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Mode      string   `json:"mode"`
	LocalRoot string   `json:"localRoot"`
	Ignore    []string `json:"ignore"`
}

// Settings is the editable configuration shown on the settings page.
type Settings struct {
	ConfigPath         string            `json:"configPath"`
	DeviceName         string            `json:"deviceName"`
	ServerURL          string            `json:"serverUrl"`
	Autostart          bool              `json:"autostart"`
	AutostartSupported bool              `json:"autostartSupported"`
	Workers            int               `json:"workers"`
	SyncSets           []SettingsSyncSet `json:"syncSets"`
}

// SettingsRequest updates ignores, upload concurrency and the autostart toggle.
type SettingsRequest struct {
	Ignores   map[string][]string `json:"ignores"`
	Autostart bool                `json:"autostart"`
	Workers   int                 `json:"workers"`
}

// ManagedSyncSet is one authorized sync set shown on the management page.
type ManagedSyncSet struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Mode          string    `json:"mode"`
	ServerRoot    string    `json:"serverRoot"`
	Configured    bool      `json:"configured"`
	Authorized    bool      `json:"authorized"`
	LocalRoot     string    `json:"localRoot"`
	SuggestedRoot string    `json:"suggestedRoot"`
	Ignore        []string  `json:"ignore"`
	State         string    `json:"state"`
	LastSync      time.Time `json:"lastSync"`
	LastError     string    `json:"lastError"`
}

// SyncSetOverview lists server-authorized and locally configured sync sets.
type SyncSetOverview struct {
	DeviceName string           `json:"deviceName"`
	ServerURL  string           `json:"serverUrl"`
	Sets       []ManagedSyncSet `json:"sets"`
}

// Status is polled by the frontend roughly once per second.
type Status struct {
	Running        bool                   `json:"running"`
	Starting       bool                   `json:"starting"`
	Paused         bool                   `json:"paused"`
	LastError      string                 `json:"lastError"`
	ConfigPath     string                 `json:"configPath"`
	DeviceName     string                 `json:"deviceName"`
	ServerURL      string                 `json:"serverUrl"`
	SyncSets       []syncer.SyncSetStatus `json:"syncSets"`
	Transfers      []syncer.Transfer      `json:"transfers"`
	PendingUploads int                    `json:"pendingUploads"`
	Activities     []syncer.Activity      `json:"activities"`
	Conflicts      []syncer.Conflict      `json:"conflicts"`
}

// Service is the Wails-bound backend. All exported methods are callable from
// the frontend.
type Service struct {
	version string
	cfgPath string
	ctx     context.Context

	mu       sync.Mutex
	gen      int
	cfg      *config.Config
	eng      *syncer.Engine
	cancel   context.CancelFunc
	done     chan struct{}
	starting bool
	lastErr  string
}

// NewService builds a service bound to a config path.
func NewService(version, cfgPath string) *Service {
	if strings.TrimSpace(cfgPath) == "" {
		if def, err := config.DefaultPath(); err == nil {
			cfgPath = def
		} else {
			cfgPath = "config.toml"
		}
	}
	svc := &Service{version: version, cfgPath: cfgPath, ctx: context.Background()}
	if cfg, err := config.Load(cfgPath); err == nil {
		svc.cfg = cfg
	}
	return svc
}

// Bootstrap returns the initial UI state.
func (s *Service) Bootstrap() Bootstrap {
	s.mu.Lock()
	defer s.mu.Unlock()
	bs := Bootstrap{
		Version:       s.version,
		ConfigPath:    s.cfgPath,
		DefaultIgnore: DefaultIgnore(),
		Starting:      s.starting,
		LastError:     s.lastErr,
	}
	if s.cfg != nil {
		bs.Configured = true
		bs.DeviceName = s.cfg.Device.Name
		bs.ServerURL = s.cfg.Device.ServerURL
	} else if _, statErr := os.Stat(s.cfgPath); statErr == nil {
		if cfg, err := config.Load(s.cfgPath); err == nil {
			s.cfg = cfg
			bs.Configured = true
			bs.DeviceName = cfg.Device.Name
			bs.ServerURL = cfg.Device.ServerURL
		} else {
			bs.LastError = err.Error()
		}
	}
	if s.eng != nil {
		snap := s.eng.Status()
		bs.Running = true
		bs.Paused = snap.Paused
	}
	return bs
}

// CheckConnection validates a server URL and device token.
func (s *Service) CheckConnection(serverURL, token string) (*ConnectionInfo, error) {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Bearer "))
	if serverURL == "" {
		return nil, errors.New("请填写服务器地址")
	}
	u, err := url.Parse(serverURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("服务器地址需要形如 https://host:port")
	}
	if token == "" {
		return nil, errors.New("请填写或导入 device token")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := api.New(serverURL, token)
	if err != nil {
		return nil, err
	}
	me, err := client.Me(ctx)
	if err != nil {
		return nil, fmt.Errorf("无法连接服务器：%w", err)
	}
	sets, err := client.SyncSets(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取同步集失败：%w", err)
	}
	home, _ := os.UserHomeDir()
	info := &ConnectionInfo{
		DeviceName:    me.Device.Name,
		ServerVersion: me.ServerVersion,
		SyncSets:      []RemoteSyncSet{},
	}
	for _, ss := range sets {
		info.SyncSets = append(info.SyncSets, RemoteSyncSet{
			ID: ss.ID, Name: ss.Name, Mode: ss.Mode, RootPath: ss.RootPath,
			SuggestedRoot: filepath.Join(home, "hsync", ss.ID),
		})
	}
	return info, nil
}

// SaveSetup writes the TOML config and starts the engine.
func (s *Service) SaveSetup(req SetupRequest) error {
	info, err := s.CheckConnection(req.ServerURL, req.Token)
	if err != nil {
		return err
	}
	if len(req.SyncSets) == 0 {
		return errors.New("请至少选择一个同步目录")
	}
	remote := map[string]RemoteSyncSet{}
	for _, ss := range info.SyncSets {
		remote[ss.ID] = ss
	}
	dir := filepath.Dir(s.cfgPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建配置目录失败：%w", err)
	}
	tokenPath := filepath.Join(dir, "token")
	if err := writeTokenFile(tokenPath, req.Token); err != nil {
		return err
	}

	workers := req.Workers
	if workers <= 0 {
		workers = 4
	}
	if workers > 16 {
		workers = 16
	}
	cfg := &config.Config{
		Device: config.DeviceConfig{
			Name:      info.DeviceName,
			ServerURL: strings.TrimRight(strings.TrimSpace(req.ServerURL), "/"),
			TokenFile: tokenPath,
		},
		Client: config.ClientConfig{
			Workers:           workers,
			RescanIntervalSec: 300,
			StateDir:          "state",
		},
	}
	seen := map[string]bool{}
	for _, ss := range req.SyncSets {
		if _, ok := remote[ss.ID]; !ok {
			return fmt.Errorf("同步集 %q 不在服务端授权列表中", ss.ID)
		}
		if seen[ss.ID] {
			continue
		}
		seen[ss.ID] = true
		root := strings.TrimSpace(ss.LocalRoot)
		if root == "" {
			return fmt.Errorf("请为同步集 %q 选择本地目录", ss.ID)
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			return fmt.Errorf("本地目录无效：%w", err)
		}
		for _, prev := range cfg.SyncSets {
			if config.RootsOverlap(abs, prev.LocalRoot) {
				name := remote[prev.ID].Name
				if name == "" {
					name = prev.ID
				}
				return fmt.Errorf("本地目录 %q 与同步集 %q（%s）重叠：目录不能相同或互为父子，请选择其他目录", abs, name, prev.LocalRoot)
			}
		}
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return fmt.Errorf("创建本地目录失败：%w", err)
		}
		ignore := ss.Ignore
		if ignore == nil {
			ignore = DefaultIgnore()
		}
		cfg.SyncSets = append(cfg.SyncSets, config.SyncSetConfig{
			ID: ss.ID, LocalRoot: abs, Ignore: cleanIgnores(ignore),
		})
	}
	if err := writeConfigFile(s.cfgPath, cfg); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = cfg
	s.lastErr = ""
	s.mu.Unlock()
	go s.startEngine()
	return nil
}

func writeTokenFile(path, token string) error {
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Bearer "))
	if token == "" {
		return errors.New("token 不能为空")
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入 token 失败：%w", err)
	}
	return os.Rename(tmp, path)
}

func writeConfigFile(path string, cfg *config.Config) error {
	raw, err := toml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("生成配置失败：%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("写入配置失败：%w", err)
	}
	return os.Rename(tmp, path)
}

func cleanIgnores(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(strings.ReplaceAll(v, "\\", "/"))
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// Start begins the engine when a config already exists.
func (s *Service) Start() {
	s.mu.Lock()
	configured := s.cfg != nil
	s.mu.Unlock()
	if configured {
		go s.startEngine()
	}
}

// RetryStart starts the engine again after a failure.
func (s *Service) RetryStart() error {
	s.mu.Lock()
	busy := s.eng != nil || s.starting
	s.mu.Unlock()
	if busy {
		return nil
	}
	go s.startEngine()
	return nil
}

func (s *Service) startEngine() {
	s.mu.Lock()
	if s.eng != nil || s.starting {
		s.mu.Unlock()
		return
	}
	s.starting = true
	s.lastErr = ""
	s.gen++
	gen := s.gen
	path := s.cfgPath
	s.mu.Unlock()

	cfg, err := config.Load(path)
	if err != nil {
		s.failStart(gen, fmt.Errorf("读取配置失败：%w", err))
		return
	}
	if len(cfg.SyncSets) == 0 {
		s.mu.Lock()
		if s.gen == gen {
			s.cfg = cfg
			s.eng = nil
			s.starting = false
			s.lastErr = ""
		}
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	eng, err := syncer.New(ctx, cfg, log.Default())
	if err != nil {
		cancel()
		s.failStart(gen, err)
		return
	}

	done := make(chan struct{})
	s.mu.Lock()
	if s.gen != gen {
		s.mu.Unlock()
		cancel()
		return
	}
	s.cfg = cfg
	s.eng = eng
	s.cancel = cancel
	s.done = done
	s.starting = false
	s.lastErr = ""
	s.mu.Unlock()

	eng.Note(fmt.Sprintf("已连接 %s（设备 %s）", cfg.Device.ServerURL, eng.Device().Name))
	go func() {
		defer close(done)
		eng.Run(ctx)
	}()
}

func (s *Service) failStart(gen int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return
	}
	s.starting = false
	s.lastErr = err.Error()
}

// Stop cancels the running engine and waits briefly for its syncers to exit.
func (s *Service) Stop() {
	s.mu.Lock()
	s.gen++
	cancel := s.cancel
	done := s.done
	s.cancel = nil
	s.done = nil
	s.eng = nil
	s.starting = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

// GetStatus returns the current sync status for the UI.
func (s *Service) GetStatus() Status {
	s.mu.Lock()
	eng := s.eng
	cfg := s.cfg
	starting := s.starting
	lastErr := s.lastErr
	path := s.cfgPath
	s.mu.Unlock()

	out := Status{
		Starting:   starting,
		LastError:  lastErr,
		ConfigPath: path,
		SyncSets:   []syncer.SyncSetStatus{},
		Transfers:  []syncer.Transfer{},
		Activities: []syncer.Activity{},
		Conflicts:  []syncer.Conflict{},
	}
	if cfg != nil {
		out.DeviceName = cfg.Device.Name
		out.ServerURL = cfg.Device.ServerURL
	}
	if eng != nil {
		snap := eng.Status()
		out.Running = true
		out.Paused = snap.Paused
		out.SyncSets = append(out.SyncSets, snap.Sets...)
		out.Transfers = append(out.Transfers, snap.Transfers...)
		out.PendingUploads = snap.PendingUploads
		out.Activities = append(out.Activities, snap.Activities...)
		out.Conflicts = append(out.Conflicts, snap.Conflicts...)
		return out
	}
	if cfg != nil {
		for _, sc := range cfg.SyncSets {
			out.SyncSets = append(out.SyncSets, syncer.SyncSetStatus{
				ID: sc.ID, Name: sc.ID, Root: sc.LocalRoot, State: "idle",
			})
		}
	}
	return out
}

// Pause suspends sync.
func (s *Service) Pause() error {
	eng := s.currentEngine()
	if eng == nil {
		return errors.New("同步引擎未运行")
	}
	eng.Pause()
	return nil
}

// Resume resumes sync.
func (s *Service) Resume() error {
	eng := s.currentEngine()
	if eng == nil {
		return errors.New("同步引擎未运行")
	}
	eng.Resume()
	return nil
}

// Rescan triggers an immediate scan and sync pass.
func (s *Service) Rescan() error {
	eng := s.currentEngine()
	if eng == nil {
		return errors.New("同步引擎未运行")
	}
	eng.Note("手动重新扫描已触发")
	eng.TriggerAll()
	return nil
}

func (s *Service) currentEngine() *syncer.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eng
}

func (s *Service) currentConfig() *config.Config {
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg != nil {
		return cfg
	}
	if cfg, err := config.Load(s.cfgPath); err == nil {
		s.mu.Lock()
		s.cfg = cfg
		s.mu.Unlock()
		return cfg
	}
	return nil
}

// GetSettings returns the editable settings.
func (s *Service) GetSettings() (*Settings, error) {
	cfg, err := config.Load(s.cfgPath)
	if err != nil {
		return nil, err
	}
	out := &Settings{
		ConfigPath:         s.cfgPath,
		DeviceName:         cfg.Device.Name,
		ServerURL:          cfg.Device.ServerURL,
		AutostartSupported: runtime.GOOS == "windows",
		Workers:            cfg.Client.Workers,
	}
	names := map[string]string{}
	if eng := s.currentEngine(); eng != nil {
		for _, set := range eng.Status().Sets {
			names[set.ID] = set.Name
		}
	}
	for _, sc := range cfg.SyncSets {
		name := names[sc.ID]
		if name == "" {
			name = sc.ID
		}
		out.SyncSets = append(out.SyncSets, SettingsSyncSet{
			ID: sc.ID, Name: name, LocalRoot: sc.LocalRoot, Ignore: sc.Ignore,
		})
	}
	if _, ok, err := autostart.Status(); err == nil && ok {
		out.Autostart = true
	}
	return out, nil
}

// SaveSettings persists ignore rules and the autostart toggle, then restarts
// the engine so new rules take effect.
func (s *Service) SaveSettings(req SettingsRequest) error {
	cfg, err := config.Load(s.cfgPath)
	if err != nil {
		return err
	}
	if req.Workers < 1 || req.Workers > 16 {
		return errors.New("并发上传数必须在 1 到 16 之间")
	}
	cfg.Client.Workers = req.Workers
	for i := range cfg.SyncSets {
		ss := &cfg.SyncSets[i]
		if ignore, ok := req.Ignores[ss.ID]; ok {
			ss.Ignore = cleanIgnores(ignore)
		}
	}
	if err := writeConfigFile(s.cfgPath, cfg); err != nil {
		return err
	}
	var autoErr error
	if runtime.GOOS == "windows" {
		_, enabled, err := autostart.Status()
		if err != nil {
			enabled = false
		}
		if req.Autostart && !enabled {
			if err := autostart.EnableGUI(s.cfgPath); err != nil {
				autoErr = fmt.Errorf("设置开机自启失败：%w", err)
			}
		} else if !req.Autostart && enabled {
			if err := autostart.Disable(); err != nil {
				autoErr = fmt.Errorf("关闭开机自启失败：%w", err)
			}
		}
	}
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	s.Stop()
	go s.startEngine()
	return autoErr
}

func (s *Service) remoteSyncSets(cfg *config.Config) ([]api.SyncSet, error) {
	token, err := cfg.Token()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := api.New(cfg.Device.ServerURL, token)
	if err != nil {
		return nil, err
	}
	return client.SyncSets(ctx)
}

// ListSyncSets returns server-authorized sync sets together with their local
// configuration state.
func (s *Service) ListSyncSets() (*SyncSetOverview, error) {
	cfg, err := config.Load(s.cfgPath)
	if err != nil {
		return nil, err
	}
	remote, err := s.remoteSyncSets(cfg)
	if err != nil {
		return nil, fmt.Errorf("读取服务端同步集失败：%w", err)
	}
	status := map[string]syncer.SyncSetStatus{}
	if eng := s.currentEngine(); eng != nil {
		for _, set := range eng.Status().Sets {
			status[set.ID] = set
		}
	}
	configured := map[string]config.SyncSetConfig{}
	for _, cs := range cfg.SyncSets {
		configured[cs.ID] = cs
	}
	home, _ := os.UserHomeDir()
	out := &SyncSetOverview{
		DeviceName: cfg.Device.Name,
		ServerURL:  cfg.Device.ServerURL,
		Sets:       []ManagedSyncSet{},
	}
	authorized := map[string]bool{}
	for _, rs := range remote {
		authorized[rs.ID] = true
		item := ManagedSyncSet{
			ID: rs.ID, Name: rs.Name, Mode: rs.Mode, ServerRoot: rs.RootPath,
			Authorized:    true,
			SuggestedRoot: filepath.Join(home, "hsync", rs.ID),
			State:         "unconfigured",
		}
		if cs, ok := configured[rs.ID]; ok {
			item.Configured = true
			item.LocalRoot = cs.LocalRoot
			item.Ignore = cs.Ignore
			item.State = "idle"
			if st, ok := status[rs.ID]; ok {
				item.State = st.State
				item.LastSync = st.LastSync
				item.LastError = st.LastError
			}
		}
		out.Sets = append(out.Sets, item)
	}
	for _, cs := range cfg.SyncSets {
		if authorized[cs.ID] {
			continue
		}
		item := ManagedSyncSet{
			ID: cs.ID, Name: cs.ID, Configured: true,
			LocalRoot: cs.LocalRoot, Ignore: cs.Ignore, State: "idle",
		}
		if st, ok := status[cs.ID]; ok {
			item.State = st.State
			item.LastSync = st.LastSync
			item.LastError = st.LastError
		}
		out.Sets = append(out.Sets, item)
	}
	return out, nil
}

// AddSyncSet subscribes one authorized server sync set to a local directory.
func (s *Service) AddSyncSet(id, localRoot string) error {
	id = strings.TrimSpace(id)
	localRoot = strings.TrimSpace(localRoot)
	cfg, err := config.Load(s.cfgPath)
	if err != nil {
		return err
	}
	for _, cs := range cfg.SyncSets {
		if cs.ID == id {
			return fmt.Errorf("同步集 %q 已在本地配置中", id)
		}
	}
	remote, err := s.remoteSyncSets(cfg)
	if err != nil {
		return fmt.Errorf("读取服务端同步集失败：%w", err)
	}
	authorized := false
	nameByID := map[string]string{}
	for _, rs := range remote {
		nameByID[rs.ID] = rs.Name
		if rs.ID == id {
			authorized = true
		}
	}
	if !authorized {
		return fmt.Errorf("同步集 %q 未授权给当前设备", id)
	}
	if localRoot == "" {
		return errors.New("请选择本地目录")
	}
	abs, err := filepath.Abs(localRoot)
	if err != nil {
		return fmt.Errorf("本地目录无效：%w", err)
	}
	for _, cs := range cfg.SyncSets {
		if config.RootsOverlap(abs, cs.LocalRoot) {
			name := nameByID[cs.ID]
			if name == "" {
				name = cs.ID
			}
			return fmt.Errorf("本地目录 %q 与同步集 %q（%s）重叠：目录不能相同或互为父子，请选择其他目录", abs, name, cs.LocalRoot)
		}
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("本地目录不可用：%w", err)
	}
	if !info.IsDir() {
		return errors.New("请选择一个文件夹")
	}
	cfg.SyncSets = append(cfg.SyncSets, config.SyncSetConfig{
		ID: id, LocalRoot: abs, Ignore: DefaultIgnore(),
	})
	if err := writeConfigFile(s.cfgPath, cfg); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	s.Stop()
	go s.startEngine()
	return nil
}

// RemoveSyncSet unsubscribes a sync set locally. Server data and local files
// are left untouched.
func (s *Service) RemoveSyncSet(id string) error {
	cfg, err := config.Load(s.cfgPath)
	if err != nil {
		return err
	}
	idx := -1
	for i, cs := range cfg.SyncSets {
		if cs.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("同步集 %q 未在本地配置中", id)
	}
	cfg.SyncSets = append(cfg.SyncSets[:idx], cfg.SyncSets[idx+1:]...)
	if err := writeConfigFile(s.cfgPath, cfg); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	s.Stop()
	if len(cfg.SyncSets) > 0 {
		go s.startEngine()
	}
	return nil
}

// OpenSyncFolder opens a sync set root in Explorer.
func (s *Service) OpenSyncFolder(id string) error {
	cfg := s.currentConfig()
	if cfg == nil {
		return errors.New("尚未配置同步目录")
	}
	for _, sc := range cfg.SyncSets {
		if id == "" || sc.ID == id {
			return openPath(sc.LocalRoot)
		}
	}
	return fmt.Errorf("未知同步集 %q", id)
}

// OpenConfigFolder opens the config directory in Explorer.
func (s *Service) OpenConfigFolder() error {
	return openPath(filepath.Dir(s.cfgPath))
}

// RevealConflict selects a conflict copy in Explorer.
func (s *Service) RevealConflict(syncSetID, relPath string) error {
	cfg := s.currentConfig()
	if cfg == nil {
		return errors.New("尚未配置同步目录")
	}
	for _, sc := range cfg.SyncSets {
		if sc.ID != syncSetID {
			continue
		}
		abs := filepath.Join(sc.LocalRoot, filepath.FromSlash(relPath))
		if runtime.GOOS != "windows" {
			return errors.New("仅支持 Windows")
		}
		return exec.Command("explorer", "/select,"+abs).Start()
	}
	return fmt.Errorf("未知同步集 %q", syncSetID)
}

func openPath(path string) error {
	if runtime.GOOS != "windows" {
		return errors.New("仅支持 Windows")
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	return exec.Command("explorer", path).Start()
}
