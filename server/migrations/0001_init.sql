-- hsync 数据库初始化（SQLite）
-- 协议说明：protocol/v1.md 第 17 节
-- 所有时间字段为 Unix 毫秒；所有哈希为小写 SHA-256 十六进制。

PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;
PRAGMA synchronous = NORMAL;

CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    applied_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS devices (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER,
    revoked_at   INTEGER
);

CREATE TABLE IF NOT EXISTS sync_sets (
    id                       TEXT PRIMARY KEY,
    name                     TEXT NOT NULL,
    root_path                TEXT NOT NULL UNIQUE,
    mode                     TEXT NOT NULL CHECK (mode IN ('bidirectional', 'read_only', 'upload_only')),
    delete_confirm_threshold INTEGER NOT NULL DEFAULT 20 CHECK (delete_confirm_threshold >= 0),
    created_at               INTEGER NOT NULL,
    updated_at               INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sync_set_devices (
    sync_set_id TEXT NOT NULL REFERENCES sync_sets(id) ON DELETE CASCADE,
    device_id   TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    enabled     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    last_seq    INTEGER NOT NULL DEFAULT 0,
    local_hint  TEXT,
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (sync_set_id, device_id)
);

CREATE INDEX IF NOT EXISTS ix_sync_set_devices_device ON sync_set_devices(device_id);

CREATE TABLE IF NOT EXISTS files (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    sync_set_id  TEXT NOT NULL REFERENCES sync_sets(id) ON DELETE CASCADE,
    path         TEXT NOT NULL,
    kind         TEXT NOT NULL DEFAULT 'file' CHECK (kind IN ('file', 'dir')),
    size         INTEGER NOT NULL DEFAULT 0 CHECK (size >= 0),
    content_hash TEXT,
    version      INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    mtime        INTEGER NOT NULL DEFAULT 0,
    deleted      INTEGER NOT NULL DEFAULT 0 CHECK (deleted IN (0, 1)),
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_files_sync_path ON files(sync_set_id, path);
CREATE INDEX IF NOT EXISTS ix_files_sync_live ON files(sync_set_id, deleted, path);
CREATE INDEX IF NOT EXISTS ix_files_sync_id ON files(sync_set_id, id);

CREATE TABLE IF NOT EXISTS changes (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    sync_set_id  TEXT NOT NULL REFERENCES sync_sets(id) ON DELETE CASCADE,
    file_id      INTEGER NOT NULL,
    op           TEXT NOT NULL CHECK (op IN ('upsert', 'mkdir', 'delete', 'restore')),
    path         TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('file', 'dir')),
    size         INTEGER NOT NULL DEFAULT 0,
    content_hash TEXT,
    version      INTEGER NOT NULL,
    mtime        INTEGER NOT NULL DEFAULT 0,
    device_id    TEXT REFERENCES devices(id) ON DELETE SET NULL,
    created_at   INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS ix_changes_sync_seq ON changes(sync_set_id, seq);
CREATE INDEX IF NOT EXISTS ix_changes_created ON changes(created_at);

CREATE TABLE IF NOT EXISTS trash (
    seq           INTEGER PRIMARY KEY AUTOINCREMENT,
    id            TEXT NOT NULL UNIQUE,
    sync_set_id   TEXT NOT NULL REFERENCES sync_sets(id) ON DELETE CASCADE,
    file_id       INTEGER,
    original_path TEXT NOT NULL,
    version       INTEGER NOT NULL,
    size          INTEGER NOT NULL DEFAULT 0,
    content_hash  TEXT,
    reason        TEXT NOT NULL CHECK (reason IN ('overwrite', 'delete')),
    device_id     TEXT REFERENCES devices(id) ON DELETE SET NULL,
    storage_path  TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    restored_at   INTEGER,
    purged_at     INTEGER
);

CREATE INDEX IF NOT EXISTS ix_trash_expires ON trash(expires_at);
CREATE INDEX IF NOT EXISTS ix_trash_sync_created ON trash(sync_set_id, created_at);
CREATE INDEX IF NOT EXISTS ix_trash_sync_path ON trash(sync_set_id, original_path);

CREATE TABLE IF NOT EXISTS uploads (
    id              TEXT PRIMARY KEY,
    sync_set_id     TEXT NOT NULL REFERENCES sync_sets(id) ON DELETE CASCADE,
    device_id       TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    path            TEXT NOT NULL,
    base_version    INTEGER NOT NULL DEFAULT 0,
    size            INTEGER NOT NULL,
    mtime           INTEGER NOT NULL,
    chunk_size      INTEGER NOT NULL,
    content_hash    TEXT NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('open', 'completed', 'aborted', 'expired')),
    temp_dir        TEXT NOT NULL,
    error           TEXT,
    result_file_id  INTEGER,
    result_version  INTEGER,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    expires_at      INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS ix_uploads_expires ON uploads(expires_at);
CREATE INDEX IF NOT EXISTS ix_uploads_device ON uploads(device_id, created_at);

CREATE TABLE IF NOT EXISTS upload_parts (
    upload_id   TEXT NOT NULL REFERENCES uploads(id) ON DELETE CASCADE,
    part_index  INTEGER NOT NULL CHECK (part_index >= 0),
    offset      INTEGER NOT NULL CHECK (offset >= 0),
    size        INTEGER NOT NULL CHECK (size >= 0),
    sha256      TEXT NOT NULL,
    received_at INTEGER NOT NULL,
    PRIMARY KEY (upload_id, part_index)
);

INSERT OR IGNORE INTO schema_migrations (version, applied_at)
VALUES (1, CAST(strftime('%s', 'now') AS INTEGER) * 1000);
