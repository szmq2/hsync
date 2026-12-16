package admin

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"hsync/server/internal/apierr"
	"hsync/server/internal/store"
)

type deviceItem struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt *int64 `json:"last_seen_at"`
	RevokedAt  *int64 `json:"revoked_at"`
	Online     bool   `json:"online"`
	Enrolled   bool   `json:"enrolled"`
}

func newDeviceItem(d store.Device, now int64) deviceItem {
	online := d.RevokedAt == nil && d.LastSeenAt != nil &&
		now-*d.LastSeenAt <= store.AdminOnlineWindow.Milliseconds()
	return deviceItem{
		ID:         d.ID,
		Name:       d.Name,
		CreatedAt:  d.CreatedAt,
		LastSeenAt: d.LastSeenAt,
		RevokedAt:  d.RevokedAt,
		Online:     online,
		Enrolled:   d.PublicKey != nil,
	}
}

type syncSetItem struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	RootPath               string `json:"root_path"`
	Mode                   string `json:"mode"`
	DeleteConfirmThreshold int    `json:"delete_confirm_threshold"`
	CreatedAt              int64  `json:"created_at"`
	UpdatedAt              int64  `json:"updated_at"`
	Files                  int64  `json:"files"`
	Bytes                  int64  `json:"bytes"`
}

func newSyncSetItem(s store.SyncSetStats) syncSetItem {
	return syncSetItem{
		ID:                     s.ID,
		Name:                   s.Name,
		RootPath:               s.RootPath,
		Mode:                   s.Mode,
		DeleteConfirmThreshold: s.DeleteConfirmThreshold,
		CreatedAt:              s.CreatedAt,
		UpdatedAt:              s.UpdatedAt,
		Files:                  s.Files,
		Bytes:                  s.Bytes,
	}
}

type changeItem struct {
	Seq         int64   `json:"seq"`
	SyncSetID   string  `json:"sync_set_id"`
	SyncSetName string  `json:"sync_set_name"`
	Op          string  `json:"op"`
	Path        string  `json:"path"`
	Kind        string  `json:"kind"`
	Size        int64   `json:"size"`
	DeviceID    *string `json:"device_id"`
	DeviceName  *string `json:"device_name"`
	CreatedAt   int64   `json:"created_at"`
}

func newChangeItem(c store.RecentChange) changeItem {
	return changeItem{
		Seq:         c.Seq,
		SyncSetID:   c.SyncSetID,
		SyncSetName: c.SyncSetName,
		Op:          c.Op,
		Path:        c.Path,
		Kind:        c.Kind,
		Size:        c.Size,
		DeviceID:    c.DeviceID,
		DeviceName:  c.DeviceName,
		CreatedAt:   c.CreatedAt,
	}
}

type trashItem struct {
	ID           string  `json:"id"`
	SyncSetID    string  `json:"sync_set_id"`
	OriginalPath string  `json:"original_path"`
	Version      int64   `json:"version"`
	Size         int64   `json:"size"`
	Reason       string  `json:"reason"`
	DeviceID     *string `json:"device_id"`
	CreatedAt    int64   `json:"created_at"`
	ExpiresAt    int64   `json:"expires_at"`
	RestoredAt   *int64  `json:"restored_at"`
}

func newTrashItem(t store.TrashEntry) trashItem {
	return trashItem{
		ID:           t.ID,
		SyncSetID:    t.SyncSetID,
		OriginalPath: t.OriginalPath,
		Version:      t.Version,
		Size:         t.Size,
		Reason:       t.Reason,
		DeviceID:     t.DeviceID,
		CreatedAt:    t.CreatedAt,
		ExpiresAt:    t.ExpiresAt,
		RestoredAt:   t.RestoredAt,
	}
}

func (h *Handler) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	o, err := h.store.Overview(ctx)
	if err != nil {
		writeError(w, err)
		return
	}
	sets, err := h.store.ListSyncSetsWithStats(ctx)
	if err != nil {
		writeError(w, err)
		return
	}
	recent, err := h.store.RecentChanges(ctx, 10)
	if err != nil {
		writeError(w, err)
		return
	}
	setItems := make([]syncSetItem, 0, len(sets))
	for _, s := range sets {
		setItems = append(setItems, newSyncSetItem(s))
	}
	changes := make([]changeItem, 0, len(recent))
	for _, c := range recent {
		changes = append(changes, newChangeItem(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        h.opts.Version,
		"devices":        map[string]int{"total": o.DevicesTotal, "online": o.DevicesOnline},
		"sync_sets":      o.SyncSets,
		"files":          map[string]int64{"count": o.Files, "bytes": o.FileBytes},
		"trash":          map[string]int64{"count": o.TrashCount, "bytes": o.TrashBytes},
		"sync_set_stats": setItems,
		"recent_changes": changes,
	})
}

func (h *Handler) listDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := h.store.ListDevices(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	now := time.Now().UnixMilli()
	items := make([]deviceItem, 0, len(devices))
	for _, d := range devices {
		items = append(items, newDeviceItem(d, now))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) createDevice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, apierr.BadRequest("设备名称不能为空"))
		return
	}
	if len(name) > 128 {
		writeError(w, apierr.BadRequest("设备名称过长（最多 128 字节）"))
		return
	}
	device, token, err := h.store.CreateDevice(r.Context(), name)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			writeError(w, apierr.Conflict("device_exists", "同名设备已存在", nil))
			return
		}
		writeError(w, apierr.BadRequest(err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device": newDeviceItem(*device, time.Now().UnixMilli()),
		"token":  token,
	})
}

func (h *Handler) revokeDevice(w http.ResponseWriter, r *http.Request) {
	if err := h.store.RevokeDeviceByID(r.Context(), r.PathValue("device_id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) deleteDevice(w http.ResponseWriter, r *http.Request) {
	if err := h.store.DeleteDeviceByID(r.Context(), r.PathValue("device_id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listSyncSets(w http.ResponseWriter, r *http.Request) {
	sets, err := h.store.ListSyncSetsWithStats(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	items := make([]syncSetItem, 0, len(sets))
	for _, s := range sets {
		items = append(items, newSyncSetItem(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func validMode(mode string) bool {
	switch mode {
	case store.ModeBidirectional, store.ModeReadOnly, store.ModeUploadOnly:
		return true
	}
	return false
}

func (h *Handler) createSyncSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID              string `json:"id"`
		Name            string `json:"name"`
		Root            string `json:"root"`
		Mode            string `json:"mode"`
		DeleteThreshold *int   `json:"delete_threshold"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	id := strings.TrimSpace(req.ID)
	if err := store.ValidateSyncSetID(id); err != nil {
		writeError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, apierr.BadRequest("同步集名称不能为空"))
		return
	}
	if len(name) > 128 {
		writeError(w, apierr.BadRequest("同步集名称过长（最多 128 字节）"))
		return
	}
	root, err := store.NormalizeRootPath(strings.TrimSpace(req.Root))
	if err != nil {
		writeError(w, err)
		return
	}
	mode := req.Mode
	if mode == "" {
		mode = store.ModeBidirectional
	}
	if !validMode(mode) {
		writeError(w, apierr.BadRequest("mode 必须是 bidirectional、read_only 或 upload_only"))
		return
	}
	threshold := 20
	if req.DeleteThreshold != nil {
		threshold = *req.DeleteThreshold
	}
	if threshold < 0 {
		writeError(w, apierr.BadRequest("删除确认阈值必须 >= 0"))
		return
	}
	ss, err := h.store.CreateSyncSet(r.Context(), id, name, root, mode, threshold)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sync_set": newSyncSetItem(store.SyncSetStats{SyncSet: *ss})})
}

func (h *Handler) updateSyncSetMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if !validMode(req.Mode) {
		writeError(w, apierr.BadRequest("mode 必须是 bidirectional、read_only 或 upload_only"))
		return
	}
	ss, err := h.store.SetSyncSetMode(r.Context(), r.PathValue("sync_set_id"), req.Mode)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sync_set": newSyncSetItem(store.SyncSetStats{SyncSet: *ss})})
}

func (h *Handler) listGrants(w http.ResponseWriter, r *http.Request) {
	grants, err := h.store.ListDeviceGrants(r.Context(), r.PathValue("sync_set_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	type grantItem struct {
		DeviceID   string  `json:"device_id"`
		DeviceName string  `json:"device_name"`
		Enabled    bool    `json:"enabled"`
		Revoked    bool    `json:"revoked"`
		LastSeq    int64   `json:"last_seq"`
		LocalHint  *string `json:"local_hint"`
	}
	items := make([]grantItem, 0, len(grants))
	for _, g := range grants {
		items = append(items, grantItem{
			DeviceID:   g.DeviceID,
			DeviceName: g.DeviceName,
			Enabled:    g.Enabled,
			Revoked:    g.RevokedAt != nil,
			LastSeq:    g.LastSeq,
			LocalHint:  g.LocalHint,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) updateGrants(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Grant  []string `json:"grant"`
		Revoke []string `json:"revoke"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if len(req.Grant)+len(req.Revoke) > 500 {
		writeError(w, apierr.BadRequest("单次授权变更数量过多"))
		return
	}
	ctx := r.Context()
	syncSetID := r.PathValue("sync_set_id")
	if len(req.Grant) > 0 {
		if err := h.store.SetSyncSetGrants(ctx, syncSetID, req.Grant, true); err != nil {
			writeError(w, err)
			return
		}
	}
	if len(req.Revoke) > 0 {
		if err := h.store.SetSyncSetGrants(ctx, syncSetID, req.Revoke, false); err != nil {
			writeError(w, err)
			return
		}
	}
	h.listGrants(w, r)
}

func (h *Handler) listTrash(w http.ResponseWriter, r *http.Request) {
	limit, err := parseLimit(r, 100, 500)
	if err != nil {
		writeError(w, err)
		return
	}
	entries, err := h.store.ListTrashForAdmin(r.Context(), r.URL.Query().Get("sync_set_id"), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	items := make([]trashItem, 0, len(entries))
	for _, t := range entries {
		items = append(items, newTrashItem(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) restoreTrash(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	body, err := decodeOptionalJSON(w, r, &req)
	if err != nil {
		writeError(w, err)
		return
	}
	if !body {
		req.Path = ""
	}
	entry, seq, err := h.store.RestoreTrashAsAdmin(r.Context(), r.PathValue("trash_id"), strings.TrimSpace(req.Path))
	if err != nil {
		writeError(w, err)
		return
	}
	if seq > 0 && h.opts.Notify != nil {
		h.opts.Notify(entry.SyncSetID, seq)
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": entry, "seq": seq})
}

func (h *Handler) purgeTrash(w http.ResponseWriter, r *http.Request) {
	if !isConfirmed(r) {
		writeError(w, apierr.BadRequest("永久删除需要确认（confirm=true）"))
		return
	}
	if err := h.store.PurgeTrashAsAdmin(r.Context(), r.PathValue("trash_id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listChanges(w http.ResponseWriter, r *http.Request) {
	limit, err := parseLimit(r, 100, 500)
	if err != nil {
		writeError(w, err)
		return
	}
	changes, err := h.store.RecentChanges(r.Context(), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	items := make([]changeItem, 0, len(changes))
	for _, c := range changes {
		items = append(items, newChangeItem(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func parseLimit(r *http.Request, def, max int) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 || v > max {
		return 0, apierr.BadRequest("limit 必须在 1 到 " + strconv.Itoa(max) + " 之间")
	}
	return v, nil
}

func isConfirmed(r *http.Request) bool {
	switch strings.ToLower(r.URL.Query().Get("confirm")) {
	case "1", "true", "yes":
		return true
	}
	return false
}
