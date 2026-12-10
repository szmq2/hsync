package api

import (
	"net/http"
	"time"

	"hsync/server/internal/store"
)

type healthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	Time    int64  `json:"time"`
}

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, healthResponse{Status: "ok", Version: a.opts.Version, Time: time.Now().UnixMilli()})
}

type limitsResponse struct {
	DefaultChunkSize int64 `json:"default_chunk_size"`
	MaxChunkSize     int64 `json:"max_chunk_size"`
	MaxPathBytes     int   `json:"max_path_bytes"`
	MaxBatchItems    int   `json:"max_batch_items"`
}

type meResponse struct {
	Device        *store.Device  `json:"device"`
	ServerVersion string         `json:"server_version"`
	Limits        limitsResponse `json:"limits"`
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, meResponse{
		Device:        deviceFrom(r),
		ServerVersion: a.opts.Version,
		Limits: limitsResponse{
			DefaultChunkSize: a.opts.DefaultChunkSize,
			MaxChunkSize:     a.opts.MaxChunkSize,
			MaxPathBytes:     a.opts.MaxPathBytes,
			MaxBatchItems:    a.opts.MaxBatchItems,
		},
	})
}

type syncSetList struct {
	Items []store.SyncSet `json:"items"`
}

func (a *API) listSyncSets(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListSyncSetsForDevice(r.Context(), deviceFrom(r).ID)
	if err != nil {
		writeError(w, err)
		return
	}
	if items == nil {
		items = []store.SyncSet{}
	}
	writeJSON(w, 200, syncSetList{Items: items})
}

func (a *API) getSyncSet(w http.ResponseWriter, r *http.Request) {
	ss, ok := a.access(w, r, r.PathValue("sync_set_id"))
	if !ok {
		return
	}
	writeJSON(w, 200, ss)
}
