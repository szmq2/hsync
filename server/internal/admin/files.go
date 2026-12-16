package admin

import (
	"context"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"hsync/server/internal/apierr"
	"hsync/server/internal/store"
)

type fileItem struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"`
}

// syncSetFileRoot resolves a sync set's physical root under data/files.
func (h *Handler) syncSetFileRoot(ctx context.Context, syncSetID string) (*store.SyncSet, string, error) {
	if syncSetID == "" {
		return nil, "", apierr.BadRequest("缺少 sync_set_id")
	}
	ss, err := h.store.GetSyncSet(ctx, syncSetID)
	if err != nil {
		return nil, "", err
	}
	if err := store.ValidateRootPath(ss.RootPath); err != nil {
		return nil, "", err
	}
	root := filepath.Join(h.store.DataDir(), "files", filepath.FromSlash(ss.RootPath))
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, "", err
	}
	return ss, abs, nil
}

// cleanRelPath validates a browser-supplied path relative to the sync set root.
func cleanRelPath(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if len(raw) > 1024 {
		return "", apierr.BadRequest("路径过长")
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return "", apierr.BadRequest("路径不能是绝对路径")
	}
	if err := store.ValidatePath(raw); err != nil {
		return "", err
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == "." || seg == ".." {
			return "", apierr.BadRequest("路径不能包含 . 或 .. 段")
		}
		if strings.Contains(seg, ":") {
			return "", apierr.BadRequest("路径包含非法字符")
		}
	}
	return raw, nil
}

// resolveUnder returns the physical path of rel inside root, rejecting lexical
// escapes, symlinks and NTFS junctions that leave the sync set root.
func resolveUnder(root, rel string) (string, error) {
	full := root
	if rel != "" {
		full = filepath.Join(root, filepath.FromSlash(rel))
	}
	inside, err := underPath(root, full)
	if err != nil {
		return "", err
	}
	if !inside {
		return "", apierr.BadRequest("路径超出同步集根目录")
	}

	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fsError(err)
	}

	if rel != "" {
		current := root
		for _, seg := range strings.Split(rel, "/") {
			current = filepath.Join(current, seg)
			info, err := os.Lstat(current)
			if err != nil {
				return "", fsError(err)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return "", apierr.Forbidden("forbidden", "不允许访问符号链接")
			}
		}
	}

	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", fsError(err)
	}
	inside, err = underPath(realRoot, realFull)
	if err != nil {
		return "", err
	}
	if !inside {
		return "", apierr.Forbidden("forbidden", "路径超出同步集根目录")
	}
	return realFull, nil
}

// underPath reports whether target is root or below root.
func underPath(root, target string) (bool, error) {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false, apierr.BadRequest("路径超出同步集根目录")
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false, nil
	}
	return true, nil
}

func fsError(err error) error {
	if os.IsNotExist(err) {
		return apierr.NotFound("路径不存在")
	}
	if os.IsPermission(err) {
		return apierr.Forbidden("forbidden", "没有权限访问该路径")
	}
	return err
}

// deleteFile soft-deletes one path (recursively for directories) regardless of
// the sync set's mode, so upload-only sets can still be cleaned up by an
// operator. Content goes to the server trash and can be restored.
func (h *Handler) deleteFile(w http.ResponseWriter, r *http.Request) {
	if !isConfirmed(r) {
		writeError(w, apierr.BadRequest("删除需要确认（confirm=true）"))
		return
	}
	syncSetID := r.URL.Query().Get("sync_set_id")
	rel, err := cleanRelPath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, err)
		return
	}
	if rel == "" {
		writeError(w, apierr.BadRequest("缺少 path"))
		return
	}
	recursive := r.URL.Query().Get("recursive") != "false"
	result, seq, delErr := h.store.AdminDeletePaths(r.Context(), syncSetID, []string{rel}, recursive)
	if delErr != nil {
		writeError(w, delErr)
		return
	}
	if h.opts.Notify != nil && seq > 0 && result.DeletedFiles+result.DeletedDirs > 0 {
		h.opts.Notify(syncSetID, seq)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted_files": result.DeletedFiles,
		"deleted_dirs":  result.DeletedDirs,
		"last_seq":      seq,
	})
}

func (h *Handler) listFiles(w http.ResponseWriter, r *http.Request) {
	_, root, err := h.syncSetFileRoot(r.Context(), r.URL.Query().Get("sync_set_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	rel, err := cleanRelPath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, err)
		return
	}
	dir, err := resolveUnder(root, rel)
	if err != nil {
		writeError(w, err)
		return
	}
	info, err := os.Stat(dir)
	if err != nil {
		writeError(w, fsError(err))
		return
	}
	if !info.IsDir() {
		writeError(w, apierr.BadRequest("该路径不是目录"))
		return
	}
	dirents, err := os.ReadDir(dir)
	if err != nil {
		writeError(w, fsError(err))
		return
	}
	items := make([]fileItem, 0, len(dirents))
	for _, entry := range dirents {
		childInfo, err := os.Lstat(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		// Never expose symlinks: they could point outside the sync set.
		if childInfo.Mode()&os.ModeSymlink != 0 {
			continue
		}
		childRel := entry.Name()
		if rel != "" {
			childRel = rel + "/" + entry.Name()
		}
		switch {
		case childInfo.IsDir():
			items = append(items, fileItem{Name: entry.Name(), Path: childRel, Kind: "dir",
				ModTime: childInfo.ModTime().UnixMilli()})
		case childInfo.Mode().IsRegular():
			items = append(items, fileItem{Name: entry.Name(), Path: childRel, Kind: "file",
				Size: childInfo.Size(), ModTime: childInfo.ModTime().UnixMilli()})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind == "dir"
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"sync_set_id": r.URL.Query().Get("sync_set_id"),
		"path":        rel,
		"items":       items,
	})
}

func (h *Handler) downloadFile(w http.ResponseWriter, r *http.Request) {
	ss, root, err := h.syncSetFileRoot(r.Context(), r.URL.Query().Get("sync_set_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	rel, err := cleanRelPath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, err)
		return
	}
	if rel == "" {
		writeError(w, apierr.BadRequest("缺少文件路径"))
		return
	}
	full, err := resolveUnder(root, rel)
	if err != nil {
		writeError(w, err)
		return
	}
	info, err := os.Lstat(full)
	if err != nil {
		writeError(w, fsError(err))
		return
	}
	if info.IsDir() {
		writeError(w, apierr.BadRequest("不能下载目录"))
		return
	}
	if !info.Mode().IsRegular() {
		writeError(w, apierr.Forbidden("forbidden", "只能下载普通文件"))
		return
	}
	f, err := os.Open(full)
	if err != nil {
		writeError(w, fsError(err))
		return
	}
	defer f.Close()

	name := path.Base(rel)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Sync-Set-ID", ss.ID)
	http.ServeContent(w, r, name, info.ModTime(), f)
}
