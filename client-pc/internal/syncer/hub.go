package syncer

import (
	"sort"
	"sync"
	"time"
)

const (
	maxActivities = 200
	maxConflicts  = 200
)

// Activity is one recent status line shown in the desktop UI.
type Activity struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

// Transfer is an in-flight upload or download.
type Transfer struct {
	SyncSetID string    `json:"syncSetId"`
	Direction string    `json:"direction"`
	Path      string    `json:"path"`
	Done      int64     `json:"done"`
	Total     int64     `json:"total"`
	StartedAt time.Time `json:"startedAt"`
}

// Conflict is a conflict copy produced on the client.
type Conflict struct {
	SyncSetID string    `json:"syncSetId"`
	Original  string    `json:"original"`
	Copy      string    `json:"copy"`
	Time      time.Time `json:"time"`
}

// SyncSetStatus is the live status of one sync set.
type SyncSetStatus struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Mode            string    `json:"mode"`
	Root            string    `json:"root"`
	State           string    `json:"state"`
	LastSync        time.Time `json:"lastSync"`
	LastError       string    `json:"lastError"`
	UploadedFiles   int       `json:"uploadedFiles"`
	DownloadedFiles int       `json:"downloadedFiles"`
	UploadedBytes   int64     `json:"uploadedBytes"`
	DownloadedBytes int64     `json:"downloadedBytes"`
}

// Snapshot is an immutable view of the engine status.
type Snapshot struct {
	Paused         bool            `json:"paused"`
	Sets           []SyncSetStatus `json:"sets"`
	Transfers      []Transfer      `json:"transfers"`
	PendingUploads int             `json:"pendingUploads"`
	Activities     []Activity      `json:"activities"`
	Conflicts      []Conflict      `json:"conflicts"`
}

// Hub collects runtime status for the desktop UI. All methods are safe for
// concurrent use.
type Hub struct {
	mu         sync.RWMutex
	paused     bool
	sets       map[string]*SyncSetStatus
	order      []string
	transfers  map[string]*Transfer
	pending    map[string]int
	activities []Activity
	conflicts  []Conflict
	conflictOf map[string]bool
}

func newHub() *Hub {
	return &Hub{
		sets:       map[string]*SyncSetStatus{},
		transfers:  map[string]*Transfer{},
		pending:    map[string]int{},
		conflictOf: map[string]bool{},
	}
}

func transferKey(syncSetID, direction, path string) string {
	return syncSetID + "\x00" + direction + "\x00" + path
}

// AddSet registers a sync set, preserving counters when called again.
func (h *Hub) AddSet(id, name, mode, root string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set, ok := h.sets[id]
	if !ok {
		set = &SyncSetStatus{ID: id, State: "idle"}
		h.sets[id] = set
		h.order = append(h.order, id)
	}
	set.Name = name
	set.Mode = mode
	set.Root = root
}

// SetState updates the state and optional error of a sync set.
func (h *Hub) SetState(id, state, errMsg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set, ok := h.sets[id]; ok {
		set.State = state
		set.LastError = errMsg
	}
}

// MarkSynced records a successful sync pass.
func (h *Hub) MarkSynced(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set, ok := h.sets[id]; ok {
		set.State = "idle"
		set.LastError = ""
		set.LastSync = time.Now()
	}
}

// SetPendingUploads records how many upload jobs for a sync set are not finished.
func (h *Hub) SetPendingUploads(id string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n <= 0 {
		delete(h.pending, id)
		return
	}
	h.pending[id] = n
}

// DecPendingUpload marks one queued upload job as finished.
func (h *Hub) DecPendingUpload(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := h.pending[id]; n > 1 {
		h.pending[id] = n - 1
	} else {
		delete(h.pending, id)
	}
}

// AddActivity appends one line to the recent activity feed.
func (h *Hub) AddActivity(level, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.activities = append(h.activities, Activity{Time: time.Now(), Level: level, Message: msg})
	if len(h.activities) > maxActivities {
		h.activities = append([]Activity(nil), h.activities[len(h.activities)-maxActivities:]...)
	}
}

// SetPaused updates the global pause flag.
func (h *Hub) SetPaused(paused bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.paused = paused
}

// CountUpload advances upload counters for one completed file.
func (h *Hub) CountUpload(id string, bytes int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set, ok := h.sets[id]; ok {
		set.UploadedFiles++
		set.UploadedBytes += bytes
	}
}

// CountDownload advances download counters for one completed file.
func (h *Hub) CountDownload(id string, bytes int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set, ok := h.sets[id]; ok {
		set.DownloadedFiles++
		set.DownloadedBytes += bytes
	}
}

// BeginTransfer adds or resets an in-flight transfer.
func (h *Hub) BeginTransfer(id, direction, path string, total int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := transferKey(id, direction, path)
	h.transfers[key] = &Transfer{
		SyncSetID: id, Direction: direction, Path: path,
		Total: total, StartedAt: time.Now(),
	}
}

// ProgressTransfer updates the byte progress of a transfer.
func (h *Hub) ProgressTransfer(id, direction, path string, done, total int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := transferKey(id, direction, path)
	t, ok := h.transfers[key]
	if !ok {
		t = &Transfer{SyncSetID: id, Direction: direction, Path: path, StartedAt: time.Now()}
		h.transfers[key] = t
	}
	t.Done = done
	if total > 0 {
		t.Total = total
	}
}

// EndTransfer removes a completed transfer.
func (h *Hub) EndTransfer(id, direction, path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.transfers, transferKey(id, direction, path))
}

// AddConflict records a conflict copy. Duplicate copy paths are ignored.
func (h *Hub) AddConflict(id, original, copyPath string, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := id + "\x00" + copyPath
	if h.conflictOf[key] {
		return
	}
	h.conflictOf[key] = true
	h.conflicts = append(h.conflicts, Conflict{
		SyncSetID: id, Original: original, Copy: copyPath, Time: at,
	})
	if len(h.conflicts) > maxConflicts {
		h.conflicts = append([]Conflict(nil), h.conflicts[len(h.conflicts)-maxConflicts:]...)
	}
}

// Snapshot returns a copy of the current status.
func (h *Hub) Snapshot() Snapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()

	out := Snapshot{Paused: h.paused}
	for _, id := range h.order {
		if set, ok := h.sets[id]; ok {
			out.Sets = append(out.Sets, *set)
		}
	}
	for _, t := range h.transfers {
		out.Transfers = append(out.Transfers, *t)
	}
	for _, n := range h.pending {
		out.PendingUploads += n
	}
	sort.Slice(out.Transfers, func(i, j int) bool {
		if out.Transfers[i].StartedAt.Equal(out.Transfers[j].StartedAt) {
			return out.Transfers[i].Path < out.Transfers[j].Path
		}
		return out.Transfers[i].StartedAt.Before(out.Transfers[j].StartedAt)
	})
	out.Activities = append(out.Activities, h.activities...)
	out.Conflicts = append(out.Conflicts, h.conflicts...)
	return out
}
