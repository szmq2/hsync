// Package state persists per-sync-set client state (cursor, entry versions,
// local fingerprints and resumable upload sessions).
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Entry tracks one path known to both sides.
type Entry struct {
	FileID  int64  `json:"file_id"`
	Kind    string `json:"kind"` // file | dir
	Version int64  `json:"version"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"`
	Hash    string `json:"content_hash"`
	Deleted bool   `json:"deleted,omitempty"`

	LocalSize  int64  `json:"local_size"`
	LocalMtime int64  `json:"local_mtime"`
	LocalHash  string `json:"local_hash"`
	Present    bool   `json:"present"`
}

// UploadProgress remembers an upload session for resume.
type UploadProgress struct {
	UploadID    string `json:"upload_id"`
	Path        string `json:"path"`
	BaseVersion int64  `json:"base_version"`
	Size        int64  `json:"size"`
	Mtime       int64  `json:"mtime"`
	Hash        string `json:"content_hash"`
	ChunkSize   int64  `json:"chunk_size"`
	Received    []int  `json:"received"`
}

// State is the persisted state of one sync set.
type State struct {
	SyncSetID   string                     `json:"sync_set_id"`
	Initialized bool                       `json:"initialized"`
	Cursor      int64                      `json:"cursor"`
	Entries     map[string]*Entry          `json:"entries"`
	Uploads     map[string]*UploadProgress `json:"uploads,omitempty"`
}

// Store writes state files under a directory.
type Store struct {
	Dir string
	mu  sync.Mutex
}

// Open creates the state directory.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	return &Store{Dir: dir}, nil
}

func (s *Store) path(syncSetID string) string {
	return filepath.Join(s.Dir, syncSetID+".json")
}

// Load reads state for a sync set, returning an empty state when absent.
func (s *Store) Load(syncSetID string) (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &State{SyncSetID: syncSetID, Entries: map[string]*Entry{}, Uploads: map[string]*UploadProgress{}}
	raw, err := os.ReadFile(s.path(syncSetID))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, st); err != nil {
		return nil, fmt.Errorf("parse state for %s: %w", syncSetID, err)
	}
	if st.Entries == nil {
		st.Entries = map[string]*Entry{}
	}
	if st.Uploads == nil {
		st.Uploads = map[string]*UploadProgress{}
	}
	st.SyncSetID = syncSetID
	return st, nil
}

// Save atomically writes state.
func (s *Store) Save(st *State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	path := s.path(st.SyncSetID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DownloadTempName returns a resumable download temp name relative to the
// sync root, next to the target path.
func DownloadTempName(rel string, fileID, version int64) string {
	return fmt.Sprintf("%s.hsync-%d-v%d.part", rel, fileID, version)
}
