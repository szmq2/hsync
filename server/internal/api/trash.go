package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"hsync/server/internal/apierr"
	"hsync/server/internal/store"
)

type trashEntryResponse struct {
	ID           string  `json:"id"`
	Cursor       string  `json:"cursor"`
	SyncSetID    string  `json:"sync_set_id"`
	OriginalPath string  `json:"original_path"`
	Version      int64   `json:"version"`
	Size         int64   `json:"size"`
	ContentHash  *string `json:"content_hash"`
	Reason       string  `json:"reason"`
	DeviceID     *string `json:"device_id"`
	CreatedAt    int64   `json:"created_at"`
	ExpiresAt    int64   `json:"expires_at"`
	RestoredAt   *int64  `json:"restored_at"`
}

func (a *API) listTrash(w http.ResponseWriter, r *http.Request) {
	syncSetID := r.URL.Query().Get("sync_set_id")
	before, err := parseInt64Param(r, "cursor", 0)
	if err != nil {
		writeError(w, err)
		return
	}
	if before < 0 {
		writeError(w, apierr.BadRequest("cursor must be >= 0"))
		return
	}
	limit, err := parseInt64Param(r, "limit", 100)
	if err != nil {
		writeError(w, err)
		return
	}
	if limit < 1 || limit > 500 {
		writeError(w, apierr.BadRequest("limit must be between 1 and 500"))
		return
	}
	entries, hasMore, err := a.store.ListTrash(r.Context(), deviceFrom(r).ID, syncSetID, before, int(limit))
	if err != nil {
		writeError(w, err)
		return
	}
	items := make([]trashEntryResponse, 0, len(entries))
	for _, entry := range entries {
		items = append(items, trashEntryResponse{
			ID:           entry.ID,
			Cursor:       strconv.FormatInt(entry.Seq, 10),
			SyncSetID:    entry.SyncSetID,
			OriginalPath: entry.OriginalPath,
			Version:      entry.Version,
			Size:         entry.Size,
			ContentHash:  entry.ContentHash,
			Reason:       entry.Reason,
			DeviceID:     entry.DeviceID,
			CreatedAt:    entry.CreatedAt,
			ExpiresAt:    entry.ExpiresAt,
			RestoredAt:   entry.RestoredAt,
		})
	}
	var next *string
	if hasMore && len(items) > 0 {
		cursor := items[len(items)-1].Cursor
		next = &cursor
	}
	writeJSON(w, 200, struct {
		Items      []trashEntryResponse `json:"items"`
		NextCursor *string              `json:"next_cursor"`
	}{Items: items, NextCursor: next})
}

func (a *API) restoreTrash(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, apierr.BadRequest("failed to read request body"))
		return
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, apierr.BadRequest("invalid JSON body: "+err.Error()))
			return
		}
	}
	entry, seq, err := a.store.RestoreTrash(r.Context(), deviceFrom(r).ID, r.PathValue("trash_id"), req.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	if seq > 0 {
		a.hub.Notify(entry.SyncSetID, seq)
	}
	writeJSON(w, 200, struct {
		File *store.FileEntry `json:"file"`
	}{File: entry})
}

func (a *API) purgeTrash(w http.ResponseWriter, r *http.Request) {
	if err := a.store.PurgeTrash(r.Context(), deviceFrom(r).ID, r.PathValue("trash_id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(204)
}
