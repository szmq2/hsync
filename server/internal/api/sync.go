package api

import (
	"net/http"
	"strconv"

	"hsync/server/internal/apierr"
	"hsync/server/internal/store"
)

type manifestResponse struct {
	Items       []store.FileEntry `json:"items"`
	NextCursor  *string           `json:"next_cursor"`
	SnapshotSeq int64             `json:"snapshot_seq"`
}

func (a *API) manifest(w http.ResponseWriter, r *http.Request) {
	ss, ok := a.access(w, r, r.PathValue("sync_set_id"))
	if !ok {
		return
	}
	var after int64
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeError(w, apierr.BadRequest("cursor must be a non-negative integer"))
			return
		}
		after = v
	}
	limit, err := parseInt64Param(r, "limit", 500)
	if err != nil {
		writeError(w, err)
		return
	}
	if limit < 1 || limit > 1000 {
		writeError(w, apierr.BadRequest("limit must be between 1 and 1000"))
		return
	}
	includeDeleted := false
	if raw := r.URL.Query().Get("include_deleted"); raw != "" {
		includeDeleted, err = strconv.ParseBool(raw)
		if err != nil {
			writeError(w, apierr.BadRequest("include_deleted must be a boolean"))
			return
		}
	}
	items, nextAfter, snapshot, err := a.store.Manifest(r.Context(), ss.ID, after, int(limit), includeDeleted)
	if err != nil {
		writeError(w, err)
		return
	}
	if items == nil {
		items = []store.FileEntry{}
	}
	var next *string
	if nextAfter > 0 {
		s := strconv.FormatInt(nextAfter, 10)
		next = &s
	}
	writeJSON(w, 200, manifestResponse{Items: items, NextCursor: next, SnapshotSeq: snapshot})
}

type changesResponse struct {
	Items   []store.Change `json:"items"`
	NextSeq int64          `json:"next_seq"`
	HasMore bool           `json:"has_more"`
}

func (a *API) changes(w http.ResponseWriter, r *http.Request) {
	ss, ok := a.access(w, r, r.PathValue("sync_set_id"))
	if !ok {
		return
	}
	since, err := parseInt64Param(r, "since_seq", 0)
	if err != nil {
		writeError(w, err)
		return
	}
	if since < 0 {
		writeError(w, apierr.BadRequest("since_seq must be >= 0"))
		return
	}
	limit, err := parseInt64Param(r, "limit", 500)
	if err != nil {
		writeError(w, err)
		return
	}
	if limit < 1 || limit > 1000 {
		writeError(w, apierr.BadRequest("limit must be between 1 and 1000"))
		return
	}
	items, hasMore, err := a.store.Changes(r.Context(), ss.ID, since, int(limit))
	if err != nil {
		writeError(w, err)
		return
	}
	if items == nil {
		items = []store.Change{}
	}
	next := since
	if len(items) > 0 {
		next = items[len(items)-1].Seq
	}
	writeJSON(w, 200, changesResponse{Items: items, NextSeq: next, HasMore: hasMore})
}

type cursorReport struct {
	LastSeq int64 `json:"last_seq"`
}

func (a *API) reportCursor(w http.ResponseWriter, r *http.Request) {
	ss, ok := a.access(w, r, r.PathValue("sync_set_id"))
	if !ok {
		return
	}
	var req cursorReport
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if err := a.store.ReportCursor(r.Context(), deviceFrom(r).ID, ss.ID, req.LastSeq); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(204)
}
