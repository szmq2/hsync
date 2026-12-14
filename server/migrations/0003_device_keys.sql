-- 设备公钥绑定：首次登记时上传 ECDSA P-256 公钥（Base64 SPKI DER），
-- 之后所有 /api/v1 请求必须用对应私钥签名。
CREATE TABLE IF NOT EXISTS device_keys (
    device_id   TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    public_key  TEXT NOT NULL,
    enrolled_at INTEGER NOT NULL
);
