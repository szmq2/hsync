// Package api is a typed REST/WebSocket client for the hsync Server v1 API.
package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client talks to one hsync server.
type Client struct {
	BaseURL  string // e.g. http://127.0.0.1:18080, without /api/v1
	DeviceID string
	Key      *ecdsa.PrivateKey
	HTTP     *http.Client
	// UploadHTTP allows slow links to finish a chunk without the normal
	// 60-second API timeout. Chunk progress is still bounded by the server's
	// upload session expiry.
	UploadHTTP *http.Client
}

// New validates the server URL and creates a client that signs every request
// with the device key.
func New(baseURL, deviceID string, key *ecdsa.PrivateKey) (*Client, error) {
	normalized, err := ValidateServerURL(baseURL)
	if err != nil {
		return nil, err
	}
	return &Client{
		BaseURL:    normalized,
		DeviceID:   deviceID,
		Key:        key,
		HTTP:       &http.Client{Timeout: 60 * time.Second},
		UploadHTTP: &http.Client{Timeout: 10 * time.Minute},
	}, nil
}

// ValidateServerURL rejects plaintext HTTP to non-loopback hosts.
func ValidateServerURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("server_url is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid server_url: %w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch u.Scheme {
	case "http", "https":
	default:
		return "", fmt.Errorf("unsupported server_url scheme %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return "", errors.New("server_url has no host")
	}
	if u.User != nil {
		return "", errors.New("server_url must not contain userinfo")
	}
	if u.Scheme == "http" && !isLoopbackHost(host) {
		return "", fmt.Errorf("refusing plaintext http:// to non-loopback host %q; use https://", host)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Error is a protocol error envelope.
type Error struct {
	Status  int
	Code    string
	Message string
	Details json.RawMessage
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s (http %d): %s", e.Code, e.Status, e.Message)
}

// IsCode reports whether err is an *Error with the given code.
func IsCode(err error, code string) bool {
	ae, ok := err.(*Error)
	return ok && ae.Code == code
}

// CurrentEntry extracts details.current from an error, if present.
func CurrentEntry(err error) (*FileEntry, bool) {
	ae, ok := err.(*Error)
	if !ok || len(ae.Details) == 0 {
		return nil, false
	}
	var v struct {
		Current *FileEntry `json:"current"`
	}
	if json.Unmarshal(ae.Details, &v) != nil || v.Current == nil {
		return nil, false
	}
	return v.Current, true
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	if err := signRequest(req, c.DeviceID, c.Key); err != nil {
		return nil, err
	}
	return req, nil
}

func (c *Client) do(req *http.Request, out any) error {
	return c.doWith(c.HTTP, req, out)
}

func (c *Client) doWith(client *http.Client, req *http.Request, out any) error {
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readError(resp)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func readError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var env struct {
		Error struct {
			Code    string          `json:"code"`
			Message string          `json:"message"`
			Details json.RawMessage `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Error.Code != "" {
		return &Error{Status: resp.StatusCode, Code: env.Error.Code, Message: env.Error.Message, Details: env.Error.Details}
	}
	code := fmt.Sprintf("http_%d", resp.StatusCode)
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		code = "range_not_satisfiable"
	}
	return &Error{Status: resp.StatusCode, Code: code, Message: strings.TrimSpace(string(raw))}
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	req, err := c.newRequest(ctx, method, path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.do(req, out)
}

// ---- Types ----

type Device struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"created_at"`
}

type Limits struct {
	DefaultChunkSize int64 `json:"default_chunk_size"`
	MaxChunkSize     int64 `json:"max_chunk_size"`
	MaxPathBytes     int   `json:"max_path_bytes"`
	MaxBatchItems    int   `json:"max_batch_items"`
}

type MeResponse struct {
	Device        Device `json:"device"`
	ServerVersion string `json:"server_version"`
	Limits        Limits `json:"limits"`
}

type SyncSet struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	RootPath               string `json:"root_path"`
	Mode                   string `json:"mode"`
	DeleteConfirmThreshold int    `json:"delete_confirm_threshold"`
	CreatedAt              int64  `json:"created_at"`
	UpdatedAt              int64  `json:"updated_at"`
}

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
}

func (f FileEntry) Hash() string {
	if f.ContentHash == nil {
		return ""
	}
	return *f.ContentHash
}

type ManifestResponse struct {
	Items       []FileEntry `json:"items"`
	NextCursor  *string     `json:"next_cursor"`
	SnapshotSeq int64       `json:"snapshot_seq"`
}

type Change struct {
	Seq         int64   `json:"seq"`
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

func (c Change) Hash() string {
	if c.ContentHash == nil {
		return ""
	}
	return *c.ContentHash
}

type ChangesResponse struct {
	Items   []Change `json:"items"`
	NextSeq int64    `json:"next_seq"`
	HasMore bool     `json:"has_more"`
}

type UploadCreateRequest struct {
	UploadID    string `json:"upload_id"`
	Path        string `json:"path"`
	BaseVersion int64  `json:"base_version"`
	Size        int64  `json:"size"`
	Mtime       int64  `json:"mtime"`
	ChunkSize   int64  `json:"chunk_size"`
	ContentHash string `json:"content_hash"`
}

type UploadSession struct {
	UploadID      string     `json:"upload_id"`
	Path          string     `json:"path"`
	Status        string     `json:"status"`
	ChunkSize     int64      `json:"chunk_size"`
	Size          int64      `json:"size"`
	ReceivedParts []int      `json:"received_parts"`
	ExpiresAt     int64      `json:"expires_at"`
	File          *FileEntry `json:"file"`
}

type DeleteItem struct {
	FileID      int64 `json:"file_id"`
	BaseVersion int64 `json:"base_version"`
}

type DeleteRequest struct {
	Items     []DeleteItem `json:"items"`
	Recursive bool         `json:"recursive"`
	Confirm   bool         `json:"confirm"`
}

type DeleteError struct {
	FileID  int64      `json:"file_id"`
	Code    string     `json:"code"`
	Message string     `json:"message"`
	Current *FileEntry `json:"current"`
}

type DeleteResponse struct {
	DeletedFiles int           `json:"deleted_files"`
	DeletedDirs  int           `json:"deleted_dirs"`
	LastSeq      int64         `json:"last_seq"`
	Errors       []DeleteError `json:"errors"`
}

// ---- Methods ----

func (c *Client) Me(ctx context.Context) (*MeResponse, error) {
	var out MeResponse
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/me", nil, &out)
	return &out, err
}

func (c *Client) SyncSets(ctx context.Context) ([]SyncSet, error) {
	var out struct {
		Items []SyncSet `json:"items"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/sync-sets", nil, &out)
	return out.Items, err
}

func (c *Client) Manifest(ctx context.Context, syncSetID, cursor string, limit int, includeDeleted bool) (*ManifestResponse, error) {
	q := url.Values{}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	q.Set("limit", strconv.Itoa(limit))
	if includeDeleted {
		q.Set("include_deleted", "true")
	}
	var out ManifestResponse
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/sync-sets/"+url.PathEscape(syncSetID)+"/manifest?"+q.Encode(), nil, &out)
	return &out, err
}

func (c *Client) Changes(ctx context.Context, syncSetID string, sinceSeq int64, limit int) (*ChangesResponse, error) {
	q := url.Values{}
	q.Set("since_seq", strconv.FormatInt(sinceSeq, 10))
	q.Set("limit", strconv.Itoa(limit))
	var out ChangesResponse
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/sync-sets/"+url.PathEscape(syncSetID)+"/changes?"+q.Encode(), nil, &out)
	return &out, err
}

func (c *Client) ReportCursor(ctx context.Context, syncSetID string, seq int64) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/sync-sets/"+url.PathEscape(syncSetID)+"/cursor", map[string]int64{"last_seq": seq}, nil)
}

func (c *Client) CreateUpload(ctx context.Context, syncSetID string, req UploadCreateRequest) (*UploadSession, error) {
	var out UploadSession
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/sync-sets/"+url.PathEscape(syncSetID)+"/uploads", req, &out)
	return &out, err
}

func (c *Client) GetUpload(ctx context.Context, uploadID string) (*UploadSession, error) {
	var out UploadSession
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/uploads/"+url.PathEscape(uploadID), nil, &out)
	return &out, err
}

func (c *Client) PutPart(ctx context.Context, uploadID string, index int, data []byte, sha256Hex string) error {
	req, err := c.newRequest(ctx, http.MethodPut,
		"/api/v1/uploads/"+url.PathEscape(uploadID)+"/parts/"+strconv.Itoa(index), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Chunk-SHA256", sha256Hex)
	return c.doWith(c.UploadHTTP, req, nil)
}

func (c *Client) CompleteUpload(ctx context.Context, uploadID, contentHash string) (*FileEntry, error) {
	var out struct {
		File *FileEntry `json:"file"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/uploads/"+url.PathEscape(uploadID)+"/complete",
		map[string]string{"content_hash": contentHash}, &out)
	if err != nil {
		return nil, err
	}
	return out.File, nil
}

func (c *Client) CancelUpload(ctx context.Context, uploadID string) error {
	req, err := c.newRequest(ctx, http.MethodDelete, "/api/v1/uploads/"+url.PathEscape(uploadID), nil)
	if err != nil {
		return err
	}
	return c.do(req, nil)
}

// DownloadResult reports the download response metadata.
type DownloadResult struct {
	Status      int
	ContentHash string
	FileVersion int64
	ETag        string
	Written     int64
}

// Download streams a file version into w. offset > 0 requests a byte range.
func (c *Client) Download(ctx context.Context, syncSetID string, fileID, version, offset int64, etag string, w io.Writer) (*DownloadResult, error) {
	path := fmt.Sprintf("/api/v1/sync-sets/%s/files/%d/versions/%d", url.PathEscape(syncSetID), fileID, version)
	req, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if etag != "" {
			req.Header.Set("If-Range", etag)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return nil, readError(resp)
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return nil, err
	}
	v, _ := strconv.ParseInt(resp.Header.Get("X-File-Version"), 10, 64)
	return &DownloadResult{
		Status:      resp.StatusCode,
		ContentHash: resp.Header.Get("X-Content-SHA256"),
		FileVersion: v,
		ETag:        resp.Header.Get("ETag"),
		Written:     n,
	}, nil
}

func (c *Client) Mkdir(ctx context.Context, syncSetID, path string, baseVersion int64) (*FileEntry, error) {
	var out struct {
		File *FileEntry `json:"file"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/sync-sets/"+url.PathEscape(syncSetID)+"/entries/mkdir",
		map[string]any{"path": path, "base_version": baseVersion}, &out)
	if err != nil {
		return nil, err
	}
	return out.File, nil
}

func (c *Client) DeleteEntries(ctx context.Context, syncSetID string, req DeleteRequest) (*DeleteResponse, error) {
	var out DeleteResponse
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/sync-sets/"+url.PathEscape(syncSetID)+"/entries/delete", req, &out)
	return &out, err
}

// WSURL converts the base URL to the WebSocket endpoint.
func (c *Client) WSURL() (string, error) {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf("unsupported server scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/ws"
	return u.String(), nil
}
