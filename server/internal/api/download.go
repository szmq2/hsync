package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"hsync/server/internal/apierr"
)

func (a *API) download(w http.ResponseWriter, r *http.Request) {
	ss, ok := a.access(w, r, r.PathValue("sync_set_id"))
	if !ok {
		return
	}
	fileID, err := pathInt64(r, "file_id")
	if err != nil {
		writeError(w, err)
		return
	}
	version, err := pathInt64(r, "version")
	if err != nil {
		writeError(w, err)
		return
	}
	entry, err := a.store.GetFile(r.Context(), ss.ID, fileID)
	if err != nil {
		writeError(w, err)
		return
	}
	if entry.Deleted || entry.Kind != "file" {
		writeError(w, apierr.NotFound("file not found"))
		return
	}
	if version != entry.Version {
		writeError(w, apierr.Conflict("version_not_current", "requested version is not the current version",
			map[string]any{"current": entry}))
		return
	}
	path, err := a.store.ContentPath(ss, entry.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, apierr.New(500, "internal", "file content is missing on the server"))
			return
		}
		writeError(w, err)
		return
	}
	defer f.Close()

	hash := ""
	if entry.ContentHash != nil {
		hash = *entry.ContentHash
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-SHA256", hash)
	w.Header().Set("X-File-Version", strconv.FormatInt(entry.Version, 10))
	w.Header().Set("ETag", `"f`+strconv.FormatInt(entry.FileID, 10)+`-v`+strconv.FormatInt(entry.Version, 10)+`-`+hash+`"`)
	http.ServeContent(w, r, filepath.Base(entry.Path), time.UnixMilli(entry.Mtime), f)
}
