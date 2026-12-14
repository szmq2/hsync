package store

// Device is a registered client device. Token plaintext is never persisted.
// PublicKey is the Base64 SPKI DER key bound at enrollment.
type Device struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	CreatedAt  int64   `json:"created_at"`
	LastSeenAt *int64  `json:"-"`
	RevokedAt  *int64  `json:"-"`
	PublicKey  *string `json:"-"`
	EnrolledAt *int64  `json:"-"`
}

// SyncSet is a server-side synchronization root.
type SyncSet struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	RootPath               string `json:"root_path"`
	Mode                   string `json:"mode"`
	DeleteConfirmThreshold int    `json:"delete_confirm_threshold"`
	CreatedAt              int64  `json:"created_at"`
	UpdatedAt              int64  `json:"updated_at"`
}

const (
	ModeBidirectional = "bidirectional"
	ModeReadOnly      = "read_only"
	ModeUploadOnly    = "upload_only"
)

// FileEntry is a live or tombstoned path in a sync set.
type FileEntry struct {
	FileID      int64   `json:"file_id"`
	SyncSetID   string  `json:"sync_set_id"`
	Path        string  `json:"path"`
	Kind        string  `json:"kind"`
	Size        int64   `json:"size"`
	ContentHash *string `json:"content_hash"`
	Version     int64   `json:"version"`
	Mtime       int64   `json:"mtime"`
	Deleted     bool    `json:"deleted"`
	CreatedAt   int64   `json:"-"`
	UpdatedAt   int64   `json:"-"`
}

// Change is one entry of the global change log.
type Change struct {
	Seq         int64   `json:"seq"`
	SyncSetID   string  `json:"-"`
	FileID      int64   `json:"file_id"`
	Op          string  `json:"op"`
	Path        string  `json:"path"`
	Kind        string  `json:"kind"`
	Size        int64   `json:"size"`
	ContentHash *string `json:"content_hash"`
	Version     int64   `json:"version"`
	Mtime       int64   `json:"mtime"`
	DeviceID    *string `json:"device_id"`
	CreatedAt   int64   `json:"created_at"`
}

// Upload is an upload session.
type Upload struct {
	ID            string
	SyncSetID     string
	DeviceID      string
	Path          string
	BaseVersion   int64
	Size          int64
	Mtime         int64
	ChunkSize     int64
	ContentHash   string
	Status        string
	TempDir       string
	ReceivedParts []int
	ResultFileID  *int64
	ResultVersion *int64
	CreatedAt     int64
	UpdatedAt     int64
	ExpiresAt     int64
}

// TrashEntry is a soft-deleted or overwritten file preserved on the server.
type TrashEntry struct {
	Seq          int64
	ID           string
	SyncSetID    string
	FileID       *int64
	OriginalPath string
	Version      int64
	Size         int64
	ContentHash  *string
	Reason       string
	DeviceID     *string
	StoragePath  string
	CreatedAt    int64
	ExpiresAt    int64
	RestoredAt   *int64
	PurgedAt     *int64
}

// UploadRequest is the validated input for creating an upload session.
type UploadRequest struct {
	UploadID    string `json:"upload_id"`
	Path        string `json:"path"`
	BaseVersion int64  `json:"base_version"`
	Size        int64  `json:"size"`
	Mtime       int64  `json:"mtime"`
	ChunkSize   int64  `json:"chunk_size"`
	ContentHash string `json:"content_hash"`
}

// DeleteItem identifies one entry to delete.
type DeleteItem struct {
	FileID      int64 `json:"file_id"`
	BaseVersion int64 `json:"base_version"`
}

// DeleteRequest is the batch delete input.
type DeleteRequest struct {
	Items     []DeleteItem `json:"items"`
	Recursive bool         `json:"recursive"`
	Confirm   bool         `json:"confirm"`
}

// DeleteError describes a per-item delete failure.
type DeleteError struct {
	FileID  int64      `json:"file_id"`
	Code    string     `json:"code"`
	Message string     `json:"message"`
	Current *FileEntry `json:"current,omitempty"`
}

// DeleteResult is the batch delete summary.
type DeleteResult struct {
	DeletedFiles int
	DeletedDirs  int
	Errors       []DeleteError
	Seq          int64
}

// TrashConfig controls server-side trash retention.
type TrashConfig struct {
	RetentionDays int
	MaxBytes      int64
}
