package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"hsync/server/internal/apierr"
	"hsync/server/internal/store"
)

type uploadSessionResponse struct {
	UploadID      string           `json:"upload_id"`
	Path          string           `json:"path"`
	Status        string           `json:"status"`
	ChunkSize     int64            `json:"chunk_size"`
	Size          int64            `json:"size"`
	ReceivedParts []int            `json:"received_parts"`
	ExpiresAt     int64            `json:"expires_at"`
	File          *store.FileEntry `json:"file"`
}

func (a *API) sessionResponse(r *http.Request, u *store.Upload) (*uploadSessionResponse, error) {
	resp := &uploadSessionResponse{
		UploadID:      u.ID,
		Path:          u.Path,
		Status:        u.Status,
		ChunkSize:     u.ChunkSize,
		Size:          u.Size,
		ReceivedParts: u.ReceivedParts,
		ExpiresAt:     u.ExpiresAt,
	}
	if resp.ReceivedParts == nil {
		resp.ReceivedParts = []int{}
	}
	if u.Status == "completed" && u.ResultFileID != nil {
		entry, err := a.store.GetFile(r.Context(), u.SyncSetID, *u.ResultFileID)
		if err != nil {
			return nil, err
		}
		resp.File = entry
	}
	return resp, nil
}

func (a *API) createUpload(w http.ResponseWriter, r *http.Request) {
	ss, ok := a.access(w, r, r.PathValue("sync_set_id"))
	if !ok {
		return
	}
	var req store.UploadRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	u, err := a.store.CreateUpload(r.Context(), deviceFrom(r).ID, ss, req)
	if err != nil {
		writeError(w, err)
		return
	}
	resp, err := a.sessionResponse(r, u)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 201, resp)
}

func (a *API) getUpload(w http.ResponseWriter, r *http.Request) {
	u, err := a.store.UploadForDevice(r.Context(), deviceFrom(r).ID, r.PathValue("upload_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	resp, err := a.sessionResponse(r, u)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, resp)
}

func (a *API) cancelUpload(w http.ResponseWriter, r *http.Request) {
	if err := a.store.CancelUpload(r.Context(), deviceFrom(r).ID, r.PathValue("upload_id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(204)
}

func (a *API) putUploadPart(w http.ResponseWriter, r *http.Request) {
	idx, err := pathInt64(r, "part_index")
	if err != nil {
		writeError(w, err)
		return
	}
	if idx < 0 {
		writeError(w, apierr.BadRequest("part_index must be >= 0"))
		return
	}
	declared := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Chunk-SHA256")))
	if declared == "" {
		writeError(w, apierr.BadRequest("X-Chunk-SHA256 header is required"))
		return
	}
	if r.ContentLength > a.opts.MaxChunkSize {
		writeError(w, apierr.New(413, "too_large", "chunk exceeds the maximum chunk size"))
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, a.opts.MaxChunkSize+1))
	if err != nil {
		writeError(w, apierr.BadRequest("failed to read chunk body"))
		return
	}
	if int64(len(data)) > a.opts.MaxChunkSize {
		writeError(w, apierr.New(413, "too_large", "chunk exceeds the maximum chunk size"))
		return
	}
	if err := a.store.PutUploadPart(r.Context(), deviceFrom(r).ID, r.PathValue("upload_id"), int(idx), data, declared); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(204)
}

func (a *API) completeUpload(w http.ResponseWriter, r *http.Request) {
	var supplied string
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, apierr.BadRequest("failed to read request body"))
		return
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		var req struct {
			ContentHash string `json:"content_hash"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, apierr.BadRequest("invalid JSON body: "+err.Error()))
			return
		}
		supplied = req.ContentHash
	}
	entry, seq, err := a.store.CompleteUpload(r.Context(), deviceFrom(r).ID, r.PathValue("upload_id"), supplied)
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
