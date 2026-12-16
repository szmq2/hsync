package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"hsync/server/internal/apierr"
	"hsync/server/migrations"

	_ "modernc.org/sqlite"
)

// Options controls server-side storage behavior.
type Options struct {
	Trash        TrashConfig
	UploadExpiry time.Duration
}

// Store owns the SQLite database and the on-disk content tree.
type Store struct {
	db      *sql.DB
	dataDir string
	opts    Options
	writeMu sync.Mutex // serializes content mutations and trash file operations
}

var syncSetIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Open opens (and initializes) a data directory.
func Open(dataDir string, opts Options) (*Store, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if opts.UploadExpiry <= 0 {
		opts.UploadExpiry = 24 * time.Hour
	}
	for _, dir := range []string{"files", "trash", filepath.Join("tmp", "uploads")} {
		if err := mkdirAll(filepath.Join(abs, dir)); err != nil {
			return nil, err
		}
	}

	dsn := sqliteDSN(filepath.Join(abs, "hsync.db"))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, dataDir: abs, opts: opts}, nil
}

func sqliteDSN(path string) string {
	return "file:" + filepath.ToSlash(path) +
		"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
}

func migrate(db *sql.DB) error {
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		body, err := migrations.FS.ReadFile(entry.Name())
		if err != nil {
			return err
		}
		if _, err := db.Exec(string(body)); err != nil {
			return fmt.Errorf("apply migration %s: %w", entry.Name(), err)
		}
	}
	return nil
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

// DataDir returns the absolute data directory.
func (s *Store) DataDir() string { return s.dataDir }

// UploadExpiry returns the configured upload session lifetime.
func (s *Store) UploadExpiry() time.Duration { return s.opts.UploadExpiry }

// TrashConfig returns the active trash configuration.
func (s *Store) TrashConfig() TrashConfig { return s.opts.Trash }

func nowMs() int64 { return time.Now().UnixMilli() }

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// GenerateToken returns a new enrollment token and its SHA-256 hash.
func GenerateToken() (token, hash string, err error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	token = "hsync_" + base64.RawURLEncoding.EncodeToString(raw[:])
	return token, HashToken(token), nil
}

// HashToken returns the lowercase hex SHA-256 of a token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ValidateSyncSetID checks the public sync set identifier format.
func ValidateSyncSetID(id string) error {
	if !syncSetIDPattern.MatchString(id) {
		return apierr.BadRequest("sync_set_id must match ^[a-z0-9][a-z0-9_-]{0,63}$")
	}
	return nil
}

// ValidatePath checks a sync-set-relative path before it is used on disk or in SQL.
func ValidatePath(p string) error {
	if p == "" {
		return apierr.BadRequest("path must not be empty")
	}
	if len(p) > 1024 {
		return apierr.BadRequest("path is longer than 1024 bytes")
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return apierr.BadRequest("path must not start or end with /")
	}
	if strings.Contains(p, "\\") {
		return apierr.BadRequest("path must use / separators")
	}
	for _, r := range p {
		if r == 0 || r < 0x20 || r == 0x7f {
			return apierr.BadRequest("path contains a control character")
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" {
			return apierr.BadRequest("path contains an empty segment")
		}
		if seg == "." || seg == ".." {
			return apierr.BadRequest("path must not contain . or .. segments")
		}
		if len(seg) > 255 {
			return apierr.BadRequest("path segment is longer than 255 bytes")
		}
	}
	return nil
}

// NormalizeRootPath validates a sync-set root and returns its canonical form.
// The result is relative to data/files, uses / separators and contains no "."
// or ".." segments. An empty result means the whole data/files tree.
func NormalizeRootPath(p string) (string, error) {
	for _, r := range p {
		if r == 0 || r < 0x20 || r == 0x7f {
			return "", apierr.BadRequest("root contains a control character")
		}
	}
	if p == "" {
		return "", nil
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return "", apierr.BadRequest("root must be relative to data/files")
	}
	if len(p) >= 2 && p[1] == ':' && isASCIIAlpha(p[0]) {
		return "", apierr.BadRequest("root must not contain a drive letter")
	}
	cleaned := path.Clean(strings.ReplaceAll(p, "\\", "/"))
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", apierr.BadRequest("root must stay under data/files")
	}
	if strings.HasPrefix(cleaned, "/") {
		return "", apierr.BadRequest("root must be relative to data/files")
	}
	if err := ValidatePath(cleaned); err != nil {
		return "", err
	}
	return cleaned, nil
}

func isASCIIAlpha(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// ValidateRootPath checks a stored sync set root path. An empty root is valid
// and denotes the whole data/files tree.
func ValidateRootPath(p string) error {
	if p == "" {
		return nil
	}
	normalized, err := NormalizeRootPath(p)
	if err != nil {
		return err
	}
	if normalized != p {
		return apierr.BadRequest("root path is not normalized")
	}
	return nil
}

func mkdirAll(path string) error {
	return os.MkdirAll(path, 0o700)
}

// contentPath joins a sync set root and a validated relative path.
func (s *Store) contentPath(ss *SyncSet, rel string) (string, error) {
	if err := ValidatePath(rel); err != nil {
		return "", err
	}
	if err := ValidateRootPath(ss.RootPath); err != nil {
		return "", err
	}
	root, err := joinUnder(filepath.Join(s.dataDir, "files"), ss.RootPath)
	if err != nil {
		return "", err
	}
	return joinUnder(root, rel)
}

// ContentPath exposes the physical path of a sync-set-relative file.
func (s *Store) ContentPath(ss *SyncSet, rel string) (string, error) {
	return s.contentPath(ss, rel)
}

// syncSetRoot returns the physical root directory for a sync set.
func (s *Store) syncSetRoot(ss *SyncSet) (string, error) {
	root, err := joinUnder(filepath.Join(s.dataDir, "files"), ss.RootPath)
	if err != nil {
		return "", err
	}
	return root, nil
}

// trashStoragePath resolves a storage path recorded relative to the data dir.
func (s *Store) trashStoragePath(storage string) (string, error) {
	return joinUnder(s.dataDir, storage)
}

func joinUnder(root, rel string) (string, error) {
	full := filepath.Join(root, filepath.FromSlash(rel))
	checked, err := filepath.Rel(root, full)
	if err != nil {
		return "", err
	}
	if checked == ".." || strings.HasPrefix(checked, ".."+string(filepath.Separator)) || filepath.IsAbs(checked) {
		return "", apierr.BadRequest("path escapes its root")
	}
	return full, nil
}

func nullString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// deviceIDOrNil 把空设备 ID 转为 NULL（管理端操作不归属任何设备）。
func deviceIDOrNil(id string) any {
	if id == "" {
		return nil
	}
	return id
}

func stringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	out := v.String
	return &out
}

func int64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	out := v.Int64
	return &out
}

func (s *Store) maxSeq(ctx context.Context) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM changes`).Scan(&seq)
	return seq, err
}

func (s *Store) maxSeqTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	var seq int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM changes`).Scan(&seq)
	return seq, err
}
