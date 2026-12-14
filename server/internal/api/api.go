package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hsync/server/internal/apierr"
	"hsync/server/internal/store"
)

// Options are the server limits advertised to clients.
type Options struct {
	Version          string
	DefaultChunkSize int64
	MaxChunkSize     int64
	MaxBatchItems    int
	MaxPathBytes     int
}

// API implements the hsync REST and WebSocket surface.
type API struct {
	store  *store.Store
	hub    *Hub
	opts   Options
	replay *replayGuard
}

type deviceContextKey struct{}

// NewRouter builds the HTTP handler.
func NewRouter(st *store.Store, hub *Hub, opts Options) http.Handler {
	a := &API{store: st, hub: hub, opts: opts, replay: newReplayGuard()}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", a.health)
	mux.Handle("POST /api/v1/devices/enroll", a.tokenAuth(http.HandlerFunc(a.enroll)))
	mux.Handle("GET /api/v1/me", a.signed(http.HandlerFunc(a.me)))
	mux.Handle("GET /api/v1/sync-sets", a.signed(http.HandlerFunc(a.listSyncSets)))
	mux.Handle("GET /api/v1/sync-sets/{sync_set_id}", a.signed(http.HandlerFunc(a.getSyncSet)))
	mux.Handle("GET /api/v1/sync-sets/{sync_set_id}/manifest", a.signed(http.HandlerFunc(a.manifest)))
	mux.Handle("GET /api/v1/sync-sets/{sync_set_id}/changes", a.signed(http.HandlerFunc(a.changes)))
	mux.Handle("POST /api/v1/sync-sets/{sync_set_id}/cursor", a.signed(http.HandlerFunc(a.reportCursor)))
	mux.Handle("POST /api/v1/sync-sets/{sync_set_id}/uploads", a.signed(http.HandlerFunc(a.createUpload)))
	mux.Handle("GET /api/v1/sync-sets/{sync_set_id}/files/{file_id}/versions/{version}", a.signed(http.HandlerFunc(a.download)))
	mux.Handle("POST /api/v1/sync-sets/{sync_set_id}/entries/mkdir", a.signed(http.HandlerFunc(a.mkdir)))
	mux.Handle("POST /api/v1/sync-sets/{sync_set_id}/entries/delete", a.signed(http.HandlerFunc(a.deleteEntries)))
	mux.Handle("GET /api/v1/uploads/{upload_id}", a.signed(http.HandlerFunc(a.getUpload)))
	mux.Handle("DELETE /api/v1/uploads/{upload_id}", a.signed(http.HandlerFunc(a.cancelUpload)))
	mux.Handle("PUT /api/v1/uploads/{upload_id}/parts/{part_index}", a.signed(http.HandlerFunc(a.putUploadPart)))
	mux.Handle("POST /api/v1/uploads/{upload_id}/complete", a.signed(http.HandlerFunc(a.completeUpload)))
	mux.Handle("GET /api/v1/trash", a.signed(http.HandlerFunc(a.listTrash)))
	mux.Handle("POST /api/v1/trash/{trash_id}/restore", a.signed(http.HandlerFunc(a.restoreTrash)))
	mux.Handle("DELETE /api/v1/trash/{trash_id}", a.signed(http.HandlerFunc(a.purgeTrash)))
	mux.Handle("GET /api/v1/ws", a.signed(http.HandlerFunc(a.websocket)))

	return recoverer(mux)
}

func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("panic serving %s %s: %v", r.Method, r.URL.Path, v)
				writeError(w, apierr.New(500, "internal", "internal server error"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// enroll binds the client's public key to the device identified by its
// one-time enrollment token. Repeating the same key is idempotent.
func (a *API) enroll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PublicKey string `json:"public_key"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	key := strings.TrimSpace(req.PublicKey)
	if _, err := parseDevicePublicKey(key); err != nil {
		writeError(w, apierr.BadRequest(err.Error()))
		return
	}
	device := deviceFrom(r)
	if err := a.store.EnrollDeviceKey(r.Context(), device.ID, key); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device":      device,
		"enrolled":    true,
		"server_time": time.Now().Unix(),
	})
}

func bearerToken(r *http.Request) (string, bool) {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		return "", false
	}
	return parts[1], parts[1] != ""
}

func deviceFrom(r *http.Request) *store.Device {
	d, _ := r.Context().Value(deviceContextKey{}).(*store.Device)
	return d
}

func (a *API) access(w http.ResponseWriter, r *http.Request, syncSetID string) (*store.SyncSet, bool) {
	device := deviceFrom(r)
	ss, err := a.store.GetSyncSetForDevice(r.Context(), device.ID, syncSetID)
	if err != nil {
		writeError(w, err)
		return nil, false
	}
	return ss, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

type errorEnvelope struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

func writeError(w http.ResponseWriter, err error) {
	var ae *apierr.Error
	if errors.As(err, &ae) {
		writeJSON(w, ae.Status, errorEnvelope{Error: errorPayload{Code: ae.Code, Message: ae.Message, Details: ae.Details}})
		return
	}
	log.Printf("internal error: %v", err)
	writeJSON(w, 500, errorEnvelope{Error: errorPayload{Code: "internal", Message: "internal server error"}})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return apierr.BadRequest("request body is required")
		}
		return apierr.BadRequest("invalid JSON body: " + err.Error())
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return apierr.BadRequest("request body must contain a single JSON object")
	}
	return nil
}

func parseInt64Param(r *http.Request, name string, def int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, apierr.BadRequest(name + " must be an integer")
	}
	return v, nil
}

func pathInt64(r *http.Request, name string) (int64, error) {
	v, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil {
		return 0, apierr.BadRequest(name + " must be an integer")
	}
	return v, nil
}
