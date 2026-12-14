// Package syncer implements the PC client sync engine.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"hsync/client-pc/internal/api"
	"hsync/client-pc/internal/config"
	"hsync/client-pc/internal/state"
)

const (
	modeBidirectional = "bidirectional"
	modeReadOnly      = "read_only"
	modeUploadOnly    = "upload_only"
)

// Engine owns the API client, persistent state and one Syncer per configured
// sync set.
type Engine struct {
	cfg     *config.Config
	api     *api.Client
	state   *state.Store
	device  api.Device
	limits  api.Limits
	logger  *log.Logger
	syncers map[string]*Syncer
	order   []string
	chunk   int64
	workers int
	hub     *Hub
	paused  atomic.Bool
}

// New validates the remote account and builds syncers.
func New(ctx context.Context, cfg *config.Config, logger *log.Logger) (*Engine, error) {
	if logger == nil {
		logger = log.Default()
	}
	key, err := cfg.PrivateKey()
	if err != nil {
		return nil, err
	}
	client, err := api.New(cfg.Device.ServerURL, cfg.Device.DeviceID, key)
	if err != nil {
		return nil, err
	}
	me, err := client.Me(ctx)
	if err != nil {
		return nil, fmt.Errorf("GET /me: %w", err)
	}
	if me.Device.Name != cfg.Device.Name {
		logger.Printf("warning: server device name is %q, config says %q", me.Device.Name, cfg.Device.Name)
	}
	remoteSets, err := client.SyncSets(ctx)
	if err != nil {
		return nil, fmt.Errorf("GET /sync-sets: %w", err)
	}
	byID := map[string]api.SyncSet{}
	for _, ss := range remoteSets {
		byID[ss.ID] = ss
	}
	st, err := state.Open(cfg.Client.StateDir)
	if err != nil {
		return nil, err
	}
	chunk := me.Limits.DefaultChunkSize
	if chunk < 1<<20 || chunk > 8<<20 || chunk&(chunk-1) != 0 {
		chunk = 4 << 20
	}
	// Cap chunks at 1 MiB so slow server links make visible progress and each
	// request stays well below the normal 60-second API timeout.
	if chunk > 1<<20 {
		chunk = 1 << 20
	}
	eng := &Engine{
		cfg:     cfg,
		api:     client,
		state:   st,
		device:  me.Device,
		limits:  me.Limits,
		logger:  logger,
		syncers: map[string]*Syncer{},
		chunk:   chunk,
		workers: cfg.Client.Workers,
		hub:     newHub(),
	}
	for _, sc := range cfg.SyncSets {
		ss, ok := byID[sc.ID]
		if !ok {
			return nil, fmt.Errorf("sync set %q is not granted to device %q", sc.ID, me.Device.Name)
		}
		eng.hub.AddSet(sc.ID, ss.Name, ss.Mode, sc.LocalRoot)
		if prev, err := st.Load(sc.ID); err == nil {
			for rel, e := range prev.Entries {
				if e == nil || e.Deleted || e.Kind != "file" {
					continue
				}
				if orig, ok := ConflictOriginal(rel); ok {
					eng.hub.AddConflict(sc.ID, orig, rel, time.Time{})
				}
			}
		}
		if err := os.MkdirAll(sc.LocalRoot, 0o755); err != nil {
			return nil, fmt.Errorf("create local root %s: %w", sc.LocalRoot, err)
		}
		sy := &Syncer{
			eng:  eng,
			ss:   ss,
			cfg:  sc,
			wake: make(chan struct{}, 1),
		}
		eng.syncers[sc.ID] = sy
		eng.order = append(eng.order, sc.ID)
	}
	return eng, nil
}

// Device returns the authenticated device.
func (e *Engine) Device() api.Device { return e.device }

// Run starts all syncers and the WebSocket listener; it blocks until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, id := range e.order {
		wg.Add(1)
		go func(sy *Syncer) {
			defer wg.Done()
			sy.Run(ctx)
		}(e.syncers[id])
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		e.api.RunWS(ctx, e.order, func(id string) {
			if sy, ok := e.syncers[id]; ok {
				sy.Trigger()
			}
		})
	}()
	wg.Wait()
}

// RunOnce performs one sync pass for every sync set and returns.
func (e *Engine) RunOnce(ctx context.Context) {
	for _, id := range e.order {
		e.syncers[id].syncOnce(ctx)
	}
}

// TriggerAll requests an immediate sync for every sync set.
func (e *Engine) TriggerAll() {
	for _, sy := range e.syncers {
		sy.Trigger()
	}
}

// Trigger requests an immediate sync for one sync set.
func (e *Engine) Trigger(id string) {
	if sy, ok := e.syncers[id]; ok {
		sy.Trigger()
	}
}

// Status returns a snapshot of the runtime status collected by the engine.
func (e *Engine) Status() Snapshot {
	if e.hub == nil {
		return Snapshot{}
	}
	return e.hub.Snapshot()
}

// Pause suspends all sync passes until Resume is called.
func (e *Engine) Pause() {
	e.paused.Store(true)
	e.hub.SetPaused(true)
	e.hub.AddActivity("info", "同步已暂停")
}

// Resume re-enables sync passes and triggers an immediate sync.
func (e *Engine) Resume() {
	e.paused.Store(false)
	e.hub.SetPaused(false)
	e.hub.AddActivity("info", "同步已恢复")
	e.TriggerAll()
}

// Paused reports whether sync passes are suspended.
func (e *Engine) Paused() bool { return e.paused.Load() }

// Note records a user-facing activity line.
func (e *Engine) Note(message string) {
	e.hub.AddActivity("info", message)
}

func (e *Engine) logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	e.logger.Printf("%s", msg)
	if e.hub != nil {
		e.hub.AddActivity("info", msg)
	}
}

// Syncer syncs one server sync set with one local directory.
type Syncer struct {
	eng     *Engine
	ss      api.SyncSet
	cfg     config.SyncSetConfig
	wake    chan struct{}
	mu      sync.Mutex
	stateMu sync.Mutex
	watcher *dirWatcher
	root    *os.Root
}

// Mode returns the server-defined mode.
func (s *Syncer) Mode() string { return s.ss.Mode }

// Trigger schedules an immediate sync.
func (s *Syncer) Trigger() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run periodically and reactively syncs until ctx is cancelled.
func (s *Syncer) Run(ctx context.Context) {
	s.syncOnce(ctx)

	if w, err := newDirWatcher(s.cfg.LocalRoot, s.cfg.Ignore, s.Trigger); err == nil {
		s.watcher = w
		defer w.Close()
	} else {
		s.eng.logf("[%s] watcher disabled: %v", s.ss.ID, err)
	}

	rescan := time.Duration(s.eng.cfg.Client.RescanIntervalSec) * time.Second
	ticker := time.NewTicker(rescan)
	defer ticker.Stop()
	poll := time.NewTicker(5 * time.Minute)
	defer poll.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
		case <-poll.C:
		}
		if s.eng.Paused() {
			continue
		}
		s.syncOnce(ctx)
	}
}

func (s *Syncer) syncOnce(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || s.eng.Paused() {
		return
	}
	root, err := os.OpenRoot(s.cfg.LocalRoot)
	if err != nil {
		s.eng.logf("[%s] open sync root: %v", s.ss.ID, err)
		s.eng.hub.SetState(s.ss.ID, "error", err.Error())
		return
	}
	s.root = root
	defer func() {
		s.root = nil
		_ = root.Close()
	}()
	s.eng.hub.SetState(s.ss.ID, "syncing", "")
	st, err := s.eng.state.Load(s.ss.ID)
	if err != nil {
		s.eng.logf("[%s] load state: %v", s.ss.ID, err)
		return
	}
	defer func() {
		if err := s.eng.state.Save(st); err != nil {
			s.eng.logf("[%s] save state: %v", s.ss.ID, err)
		}
	}()

	var syncErr error
	if s.ss.Mode == modeUploadOnly {
		// Backup mode never downloads; just scan and push local content.
		st.Initialized = true
		if err := s.drainChanges(ctx, st); err != nil {
			syncErr = err
		}
	} else if !st.Initialized {
		if err := s.initialSync(ctx, st); err != nil {
			if errors.Is(err, errCursorExpired) {
				err = s.initialSync(ctx, st)
			}
			syncErr = err
		}
	} else {
		if err := s.pullChanges(ctx, st); err != nil {
			if errors.Is(err, errCursorExpired) {
				s.eng.logf("[%s] cursor expired, rebuilding from manifest", s.ss.ID)
				if err2 := s.initialSync(ctx, st); err2 != nil {
					syncErr = err2
				}
			} else {
				syncErr = err
			}
		}
	}
	if syncErr == nil {
		if err := s.pushLocal(ctx, st); err != nil {
			syncErr = err
		}
	}
	if syncErr != nil && ctx.Err() == nil {
		s.eng.logf("[%s] sync: %v", s.ss.ID, syncErr)
		s.eng.hub.SetState(s.ss.ID, "error", syncErr.Error())
	} else if syncErr == nil {
		s.eng.hub.MarkSynced(s.ss.ID)
	}
	if st.Cursor > 0 {
		if err := s.eng.api.ReportCursor(ctx, s.ss.ID, st.Cursor); err != nil && ctx.Err() == nil {
			s.eng.logf("[%s] report cursor: %v", s.ss.ID, err)
		}
	}
}

func (s *Syncer) save(st *state.State) {
	if err := s.eng.state.Save(st); err != nil {
		s.eng.logf("[%s] save state: %v", s.ss.ID, err)
	}
}
