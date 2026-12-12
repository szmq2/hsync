-- Web 管理后台：管理员凭据（单行）。
-- password_hash 使用 argon2id 编码字符串，由 hsync-server admin set-password 写入。
CREATE TABLE IF NOT EXISTS admin_settings (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    password_hash TEXT NOT NULL,
    updated_at    INTEGER NOT NULL
);

INSERT OR IGNORE INTO schema_migrations (version, applied_at)
VALUES (2, CAST(strftime('%s', 'now') AS INTEGER) * 1000);
