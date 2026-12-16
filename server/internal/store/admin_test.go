package store

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAdminTrashRestoreAndPurge(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	st, err := Open(dataDir, Options{
		Trash:        TrashConfig{RetentionDays: 30, MaxBytes: 1 << 30},
		UploadExpiry: time.Hour,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := t.Context()

	ss, err := st.CreateSyncSet(ctx, "photos", "Photos", "photos", ModeBidirectional, 20)
	if err != nil {
		t.Fatalf("create sync set: %v", err)
	}
	device, _, err := st.CreateDevice(ctx, "pc")
	if err != nil {
		t.Fatalf("create device: %v", err)
	}

	content := []byte("hello trash")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	rel := "docs/a.txt"
	abs := filepath.Join(st.DataDir(), "files", "photos", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(abs, content, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	now := nowMs()
	res, err := st.db.ExecContext(ctx,
		`INSERT INTO files (sync_set_id, path, kind, size, content_hash, version, mtime, deleted, created_at, updated_at)
		 VALUES (?, ?, 'file', ?, ?, 1, ?, 0, ?, ?)`,
		ss.ID, rel, len(content), hash, now, now, now)
	if err != nil {
		t.Fatalf("insert file: %v", err)
	}
	fileID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("file id: %v", err)
	}

	deleted, _, err := st.DeleteEntries(ctx, device.ID, ss, DeleteRequest{
		Items: []DeleteItem{{FileID: fileID, BaseVersion: 1}},
	})
	if err != nil {
		t.Fatalf("delete entries: %v", err)
	}
	if deleted.DeletedFiles != 1 {
		t.Fatalf("deleted files = %d, want 1", deleted.DeletedFiles)
	}

	trash, err := st.ListTrashForAdmin(ctx, "photos", 10)
	if err != nil {
		t.Fatalf("list trash: %v", err)
	}
	if len(trash) != 1 {
		t.Fatalf("trash entries = %d, want 1", len(trash))
	}
	trashID := trash[0].ID

	restored, _, err := st.RestoreTrashAsAdmin(ctx, trashID, "")
	if err != nil {
		t.Fatalf("admin restore: %v", err)
	}
	if restored.Path != rel || restored.Version != 3 {
		t.Fatalf("restored entry = %+v", restored)
	}
	if got, err := os.ReadFile(abs); err != nil || string(got) != string(content) {
		t.Fatalf("restored content = %q, err = %v", got, err)
	}
	trash, err = st.ListTrashForAdmin(ctx, "photos", 10)
	if err != nil || len(trash) != 0 {
		t.Fatalf("trash after restore = %d, err = %v", len(trash), err)
	}

	deleted, _, err = st.DeleteEntries(ctx, device.ID, ss, DeleteRequest{
		Items: []DeleteItem{{FileID: fileID, BaseVersion: restored.Version}},
	})
	if err != nil || deleted.DeletedFiles != 1 {
		t.Fatalf("second delete = %+v, err = %v", deleted, err)
	}
	trash, err = st.ListTrashForAdmin(ctx, "", 10)
	if err != nil || len(trash) != 1 {
		t.Fatalf("trash before purge = %d, err = %v", len(trash), err)
	}
	if err := st.PurgeTrashAsAdmin(ctx, trash[0].ID); err != nil {
		t.Fatalf("admin purge: %v", err)
	}
	trash, err = st.ListTrashForAdmin(ctx, "", 10)
	if err != nil || len(trash) != 0 {
		t.Fatalf("trash after purge = %d, err = %v", len(trash), err)
	}
}

// 管理端删除必须能作用于 upload_only 同步集（设备端删除会被拒绝）。
func TestAdminDeletePathsIgnoresMode(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	st, err := Open(dataDir, Options{
		Trash:        TrashConfig{RetentionDays: 30, MaxBytes: 1 << 30},
		UploadExpiry: time.Hour,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := t.Context()

	if _, err := st.CreateSyncSet(ctx, "phone", "Phone", "phone", ModeUploadOnly, 0); err != nil {
		t.Fatalf("create sync set: %v", err)
	}

	content := []byte("hidden photo")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	dirRel := ".globalTrash"
	fileRel := ".globalTrash/.IMG_1.jpg"
	abs := filepath.Join(st.DataDir(), "files", "phone", filepath.FromSlash(fileRel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(abs, content, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	now := nowMs()
	for _, row := range []struct {
		path string
		kind string
		size int64
	}{
		{dirRel, "dir", 0},
		{fileRel, "file", int64(len(content))},
	} {
		var hashArg any
		if row.kind == "file" {
			hashArg = hash
		}
		if _, err := st.db.ExecContext(ctx,
			`INSERT INTO files (sync_set_id, path, kind, size, content_hash, version, mtime, deleted, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, 1, ?, 0, ?, ?)`,
			"phone", row.path, row.kind, row.size, hashArg, now, now, now); err != nil {
			t.Fatalf("insert %s: %v", row.path, err)
		}
	}

	res, seq, err := st.AdminDeletePaths(ctx, "phone", []string{dirRel}, true)
	if err != nil {
		t.Fatalf("admin delete: %v", err)
	}
	if res.DeletedFiles != 1 || res.DeletedDirs != 1 {
		t.Fatalf("deleted = %+v, want 1 file + 1 dir", res)
	}
	if seq <= 0 {
		t.Fatalf("seq = %d, want > 0", seq)
	}
	live, err := st.ListLiveEntries(ctx, "phone")
	if err != nil {
		t.Fatalf("list live: %v", err)
	}
	if len(live) != 0 {
		t.Fatalf("live entries = %d, want 0", len(live))
	}
	trash, err := st.ListTrashForAdmin(ctx, "phone", 10)
	if err != nil {
		t.Fatalf("list trash: %v", err)
	}
	if len(trash) != 1 || trash[0].OriginalPath != fileRel {
		t.Fatalf("trash = %+v", trash)
	}
	if _, err := os.Stat(abs); !os.IsNotExist(err) {
		t.Fatalf("blob still present at %s: %v", abs, err)
	}
}
