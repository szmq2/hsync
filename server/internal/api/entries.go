package api

import (
	"net/http"

	"hsync/server/internal/apierr"
	"hsync/server/internal/store"
)

type mkdirRequest struct {
	Path        string `json:"path"`
	BaseVersion int64  `json:"base_version"`
}

func (a *API) mkdir(w http.ResponseWriter, r *http.Request) {
	ss, ok := a.access(w, r, r.PathValue("sync_set_id"))
	if !ok {
		return
	}
	var req mkdirRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.BaseVersion < 0 {
		writeError(w, apierr.BadRequest("base_version must be >= 0"))
		return
	}
	entry, seq, err := a.store.Mkdir(r.Context(), deviceFrom(r).ID, ss, req.Path, req.BaseVersion)
	if err != nil {
		writeError(w, err)
		return
	}
	if seq > 0 {
		a.hub.Notify(ss.ID, seq)
	}
	writeJSON(w, 200, struct {
		File *store.FileEntry `json:"file"`
	}{File: entry})
}

func (a *API) deleteEntries(w http.ResponseWriter, r *http.Request) {
	ss, ok := a.access(w, r, r.PathValue("sync_set_id"))
	if !ok {
		return
	}
	var req store.DeleteRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if len(req.Items) > a.opts.MaxBatchItems {
		writeError(w, apierr.BadRequest("too many delete items"))
		return
	}
	for _, item := range req.Items {
		if item.FileID <= 0 || item.BaseVersion < 0 {
			writeError(w, apierr.BadRequest("each item needs file_id > 0 and base_version >= 0"))
			return
		}
	}
	result, seq, err := a.store.DeleteEntries(r.Context(), deviceFrom(r).ID, ss, req)
	if err != nil {
		writeError(w, err)
		return
	}
	if result.DeletedFiles+result.DeletedDirs > 0 {
		a.hub.Notify(ss.ID, seq)
	}
	if result.Errors == nil {
		result.Errors = []store.DeleteError{}
	}
	writeJSON(w, 200, struct {
		DeletedFiles int                 `json:"deleted_files"`
		DeletedDirs  int                 `json:"deleted_dirs"`
		LastSeq      int64               `json:"last_seq"`
		Errors       []store.DeleteError `json:"errors"`
	}{
		DeletedFiles: result.DeletedFiles,
		DeletedDirs:  result.DeletedDirs,
		LastSeq:      seq,
		Errors:       result.Errors,
	})
}
