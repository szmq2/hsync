package api_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"hsync/server/internal/api"
	"hsync/server/internal/store"
)

const chunkSize = 1 << 20

type testEnv struct {
	st       *store.Store
	srv      *httptest.Server
	device   *store.Device
	syncSet  *store.SyncSet
	deviceID string
	key      *ecdsa.PrivateKey
}

// newDeviceKey generates a P-256 key pair as the client would.
func newDeviceKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	return key, base64.StdEncoding.EncodeToString(der)
}

// signingPayload must match the server's canonical string.
func signingPayload(method, requestURI, timestamp, nonce string) []byte {
	return []byte("hsync-v1\n" + method + "\n" + requestURI + "\n" + timestamp + "\n" + nonce)
}

func signHeaders(t *testing.T, key *ecdsa.PrivateKey, deviceID, method, requestURI string) http.Header {
	t.Helper()
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	rawNonce := make([]byte, 16)
	if _, err := rand.Read(rawNonce); err != nil {
		t.Fatalf("nonce: %v", err)
	}
	nonce := hex.EncodeToString(rawNonce)
	sum := sha256.Sum256(signingPayload(method, requestURI, timestamp, nonce))
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	h := http.Header{}
	h.Set("X-Hsync-Device", deviceID)
	h.Set("X-Hsync-Timestamp", timestamp)
	h.Set("X-Hsync-Nonce", nonce)
	h.Set("X-Hsync-Signature", base64.StdEncoding.EncodeToString(sig))
	return h
}

func newTestEnv(t *testing.T, mode string, threshold int) *testEnv {
	return newTestEnvWithTrash(t, mode, threshold, store.TrashConfig{RetentionDays: 30, MaxBytes: 1 << 30})
}

func newTestEnvWithTrash(t *testing.T, mode string, threshold int, trash store.TrashConfig) *testEnv {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data with space")
	st, err := store.Open(dataDir, store.Options{
		Trash:        trash,
		UploadExpiry: time.Hour,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	device, _, err := st.CreateDevice(t.Context(), "test-device")
	if err != nil {
		t.Fatalf("create device: %v", err)
	}
	key, pubKey := newDeviceKey(t)
	if err := st.EnrollDeviceKey(t.Context(), device.ID, pubKey); err != nil {
		t.Fatalf("enroll device key: %v", err)
	}
	ss, err := st.CreateSyncSet(t.Context(), "photos", "Photos", "photos", mode, threshold)
	if err != nil {
		t.Fatalf("create sync set: %v", err)
	}
	if err := st.GrantSyncSet(t.Context(), ss.ID, device.ID, ""); err != nil {
		t.Fatalf("grant: %v", err)
	}
	hub := api.NewHub(st)
	router := api.NewRouter(st, hub, api.Options{
		Version:          "test",
		DefaultChunkSize: chunkSize,
		MaxChunkSize:     8 << 20,
		MaxBatchItems:    1000,
		MaxPathBytes:     1024,
	})
	srv := httptest.NewServer(router)
	env := &testEnv{st: st, srv: srv, device: device, syncSet: ss, deviceID: device.ID, key: key}
	t.Cleanup(func() {
		srv.Close()
		st.Close()
	})
	return env
}

func (e *testEnv) request(t *testing.T, method, path string, body []byte, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	for k, v := range signHeaders(t, e.key, e.deviceID, req.Method, req.URL.RequestURI()) {
		req.Header[k] = v
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, data
}

func (e *testEnv) jsonRequest(t *testing.T, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
	}
	return e.request(t, method, path, data, map[string]string{"Content-Type": "application/json"})
}

func contentHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type uploadSession struct {
	UploadID      string `json:"upload_id"`
	Status        string `json:"status"`
	ReceivedParts []int  `json:"received_parts"`
	ChunkSize     int64  `json:"chunk_size"`
}

type fileEnvelope struct {
	File store.FileEntry `json:"file"`
}

func (e *testEnv) createUpload(t *testing.T, path string, content []byte, base int64) uploadSession {
	t.Helper()
	req := map[string]any{
		"upload_id":    uuid.NewString(),
		"path":         path,
		"base_version": base,
		"size":         len(content),
		"mtime":        1765000000000,
		"chunk_size":   chunkSize,
		"content_hash": contentHash(content),
	}
	resp, body := e.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/uploads", req)
	if resp.StatusCode != 201 {
		t.Fatalf("create upload status=%d body=%s", resp.StatusCode, body)
	}
	var session uploadSession
	if err := json.Unmarshal(body, &session); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	return session
}

func (e *testEnv) upload(t *testing.T, path string, content []byte, base int64) store.FileEntry {
	t.Helper()
	session := e.createUpload(t, path, content, base)
	for i := 0; i*chunkSize < len(content); i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > len(content) {
			end = len(content)
		}
		part := content[start:end]
		resp, body := e.request(t, "PUT",
			fmt.Sprintf("/api/v1/uploads/%s/parts/%d", session.UploadID, i),
			part, map[string]string{"X-Chunk-SHA256": contentHash(part)})
		if resp.StatusCode != 204 {
			t.Fatalf("put part %d status=%d body=%s", i, resp.StatusCode, body)
		}
	}
	resp, body := e.jsonRequest(t, "POST", "/api/v1/uploads/"+session.UploadID+"/complete",
		map[string]string{"content_hash": contentHash(content)})
	if resp.StatusCode != 200 {
		t.Fatalf("complete status=%d body=%s", resp.StatusCode, body)
	}
	var env fileEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode file: %v", err)
	}
	return env.File
}

func (e *testEnv) download(t *testing.T, file store.FileEntry, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	return e.request(t, "GET",
		fmt.Sprintf("/api/v1/sync-sets/photos/files/%d/versions/%d", file.FileID, file.Version),
		nil, headers)
}

func TestAuthAndSyncSets(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)

	resp, _ := http.Get(env.srv.URL + "/api/v1/me")
	if resp.StatusCode != 401 {
		t.Fatalf("unsigned status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	badSig := base64.StdEncoding.EncodeToString([]byte("not-a-signature"))
	resp, body := env.request(t, "GET", "/api/v1/me", nil, map[string]string{"X-Hsync-Signature": badSig})
	if resp.StatusCode != 401 {
		t.Fatalf("bad signature status=%d body=%s", resp.StatusCode, body)
	}
	resp.Body.Close()

	nonce := hex.EncodeToString([]byte("fixed-nonce-0123"))
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	sum := sha256.Sum256(signingPayload("GET", "/api/v1/me", timestamp, nonce))
	sig, err := ecdsa.SignASN1(rand.Reader, env.key, sum[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	replay := map[string]string{
		"X-Hsync-Device":    env.deviceID,
		"X-Hsync-Timestamp": timestamp,
		"X-Hsync-Nonce":     nonce,
		"X-Hsync-Signature": base64.StdEncoding.EncodeToString(sig),
	}
	resp, body = env.request(t, "GET", "/api/v1/me", nil, replay)
	if resp.StatusCode != 200 {
		t.Fatalf("first replay request status=%d body=%s", resp.StatusCode, body)
	}
	resp.Body.Close()
	resp, body = env.request(t, "GET", "/api/v1/me", nil, replay)
	if resp.StatusCode != 401 || !bytes.Contains(body, []byte("replay_detected")) {
		t.Fatalf("replay status=%d body=%s", resp.StatusCode, body)
	}
	resp.Body.Close()

	stale := map[string]string{
		"X-Hsync-Timestamp": strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10),
	}
	resp, body = env.request(t, "GET", "/api/v1/me", nil, stale)
	if resp.StatusCode != 401 || !bytes.Contains(body, []byte("stale_timestamp")) {
		t.Fatalf("stale status=%d body=%s", resp.StatusCode, body)
	}
	resp.Body.Close()

	resp, body = env.request(t, "GET", "/api/v1/me", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("me status=%d body=%s", resp.StatusCode, body)
	}
	var me struct {
		Device store.Device               `json:"device"`
		Limits map[string]json.RawMessage `json:"limits"`
	}
	if err := json.Unmarshal(body, &me); err != nil {
		t.Fatalf("decode me: %v", err)
	}
	if me.Device.Name != "test-device" {
		t.Fatalf("unexpected device: %+v", me.Device)
	}

	resp, body = env.request(t, "GET", "/api/v1/sync-sets", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("sync sets status=%d body=%s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte(`"photos"`)) {
		t.Fatalf("sync set missing: %s", body)
	}

	if err := env.st.RevokeDevice(t.Context(), "test-device"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	resp, body = env.request(t, "GET", "/api/v1/me", nil, nil)
	if resp.StatusCode != 401 || !bytes.Contains(body, []byte("device_revoked")) {
		t.Fatalf("revoked status=%d body=%s", resp.StatusCode, body)
	}
}

func TestDeviceEnrollment(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	device, token, err := env.st.CreateDevice(t.Context(), "phone")
	if err != nil {
		t.Fatalf("create device: %v", err)
	}

	// Un-enrolled devices cannot sign requests.
	key, pubKey := newDeviceKey(t)
	req, err := http.NewRequest("GET", env.srv.URL+"/api/v1/me", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range signHeaders(t, key, device.ID, "GET", "/api/v1/me") {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 || !bytes.Contains(data, []byte("not_enrolled")) {
		t.Fatalf("unenrolled status=%d body=%s", resp.StatusCode, data)
	}

	enroll := func(tok, pub string) (*http.Response, []byte) {
		body, _ := json.Marshal(map[string]string{"public_key": pub})
		r, err := http.NewRequest("POST", env.srv.URL+"/api/v1/devices/enroll", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("new enroll request: %v", err)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("do enroll: %v", err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp, out
	}

	if resp, body := enroll("wrong-token", pubKey); resp.StatusCode != 401 {
		t.Fatalf("bad token enroll status=%d body=%s", resp.StatusCode, body)
	}
	if resp, body := enroll(token, "not-a-key"); resp.StatusCode != 400 {
		t.Fatalf("bad key enroll status=%d body=%s", resp.StatusCode, body)
	}
	if resp, body := enroll(token, pubKey); resp.StatusCode != 200 {
		t.Fatalf("enroll status=%d body=%s", resp.StatusCode, body)
	}
	// Same key again is idempotent.
	if resp, body := enroll(token, pubKey); resp.StatusCode != 200 {
		t.Fatalf("re-enroll status=%d body=%s", resp.StatusCode, body)
	}
	// A different key cannot take over an enrolled device.
	_, otherPub := newDeviceKey(t)
	if resp, body := enroll(token, otherPub); resp.StatusCode != 409 {
		t.Fatalf("rebind status=%d body=%s", resp.StatusCode, body)
	}

	// The enrolled key now authenticates.
	req, err = http.NewRequest("GET", env.srv.URL+"/api/v1/me", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range signHeaders(t, key, device.ID, "GET", "/api/v1/me") {
		req.Header[k] = v
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	data, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("signed me status=%d body=%s", resp.StatusCode, data)
	}
}

func TestUploadDownloadChangesAndVersions(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	content := bytes.Repeat([]byte("hsync-m1-"), 300000) // 2.7 MiB

	file := env.upload(t, "2026/photo.bin", content, 0)
	if file.Version != 1 || file.Size != int64(len(content)) || file.ContentHash == nil || *file.ContentHash != contentHash(content) {
		t.Fatalf("unexpected file: %+v", file)
	}

	resp, body := env.request(t, "GET", "/api/v1/sync-sets/photos/changes?since_seq=0", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("changes status=%d body=%s", resp.StatusCode, body)
	}
	var changes struct {
		Items []store.Change `json:"items"`
	}
	if err := json.Unmarshal(body, &changes); err != nil {
		t.Fatalf("decode changes: %v", err)
	}
	if len(changes.Items) == 0 || changes.Items[len(changes.Items)-1].Op != "upsert" {
		t.Fatalf("unexpected changes: %s", body)
	}

	resp, body = env.request(t, "GET", "/api/v1/sync-sets/photos/manifest?limit=10", nil, nil)
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"2026/photo.bin"`)) {
		t.Fatalf("manifest status=%d body=%s", resp.StatusCode, body)
	}

	resp, body = env.download(t, file, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("download status=%d body=%s", resp.StatusCode, body)
	}
	if contentHash(body) != contentHash(content) {
		t.Fatalf("download hash mismatch")
	}
	if resp.Header.Get("X-Content-SHA256") != contentHash(content) {
		t.Fatalf("missing hash header")
	}

	resp, body = env.download(t, file, map[string]string{"Range": "bytes=0-1023"})
	if resp.StatusCode != 206 || len(body) != 1024 {
		t.Fatalf("range status=%d len=%d", resp.StatusCode, len(body))
	}

	resp, _ = env.download(t, file, map[string]string{"If-None-Match": resp.Header.Get("ETag")})
	if resp.StatusCode != 304 {
		t.Fatalf("etag status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	// Same path with base 0 must conflict.
	session := eSession(t, env, "2026/photo.bin", []byte("other"), 0)
	if session != 409 {
		t.Fatalf("base 0 conflict status=%d", session)
	}

	updated := env.upload(t, "2026/photo.bin", []byte("version-two"), 1)
	if updated.Version != 2 {
		t.Fatalf("expected version 2, got %+v", updated)
	}
	resp, body = env.request(t, "GET", "/api/v1/trash?sync_set_id=photos", nil, nil)
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"overwrite"`)) {
		t.Fatalf("trash status=%d body=%s", resp.StatusCode, body)
	}

	resp, body = env.download(t, file, nil)
	if resp.StatusCode != 409 || !bytes.Contains(body, []byte("version_not_current")) {
		t.Fatalf("old version status=%d body=%s", resp.StatusCode, body)
	}
}

func eSession(t *testing.T, env *testEnv, path string, content []byte, base int64) int {
	t.Helper()
	req := map[string]any{
		"upload_id":    uuid.NewString(),
		"path":         path,
		"base_version": base,
		"size":         len(content),
		"mtime":        1765000000000,
		"chunk_size":   chunkSize,
		"content_hash": contentHash(content),
	}
	resp, _ := env.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/uploads", req)
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestUploadResumeAndCancel(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	content := bytes.Repeat([]byte("x"), int(2.5*chunkSize))
	session := env.createUpload(t, "resume.bin", content, 0)

	first := content[:chunkSize]
	resp, body := env.request(t, "PUT", "/api/v1/uploads/"+session.UploadID+"/parts/0",
		first, map[string]string{"X-Chunk-SHA256": contentHash(first)})
	if resp.StatusCode != 204 {
		t.Fatalf("part 0 status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = env.request(t, "GET", "/api/v1/uploads/"+session.UploadID, nil, nil)
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"received_parts":[0]`)) {
		t.Fatalf("resume status=%d body=%s", resp.StatusCode, body)
	}
	resp, _ = env.request(t, "DELETE", "/api/v1/uploads/"+session.UploadID, nil, nil)
	if resp.StatusCode != 204 {
		t.Fatalf("cancel status=%d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestEmptyFileUpload(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	file := env.upload(t, "empty.txt", nil, 0)
	if file.Size != 0 || file.Version != 1 {
		t.Fatalf("unexpected empty file: %+v", file)
	}
	resp, body := env.download(t, file, nil)
	if resp.StatusCode != 200 || len(body) != 0 {
		t.Fatalf("empty download status=%d len=%d", resp.StatusCode, len(body))
	}
}

func TestConflictCopyUpload(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	original := env.upload(t, "note.txt", []byte("remote"), 0)

	if code := eSession(t, env, "note.txt", []byte("local"), 0); code != 409 {
		t.Fatalf("expected version conflict, got %d", code)
	}
	copyFile := env.upload(t, "note (conflict test-device 20261206-120000).txt", []byte("local"), 0)
	if copyFile.Version != 1 || copyFile.Path == original.Path {
		t.Fatalf("unexpected conflict copy: %+v", copyFile)
	}
	resp, body := env.request(t, "GET", "/api/v1/sync-sets/photos/manifest?limit=100", nil, nil)
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte("note (conflict")) || !bytes.Contains(body, []byte(`"note.txt"`)) {
		t.Fatalf("manifest missing conflict copy: %s", body)
	}
}

func TestUploadValidationAndResumeComplete(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	content := bytes.Repeat([]byte("r"), int(2.5*chunkSize))
	session := env.createUpload(t, "validate.bin", content, 0)

	part0 := content[:chunkSize]
	resp, body := env.request(t, "PUT", "/api/v1/uploads/"+session.UploadID+"/parts/0",
		part0, map[string]string{"X-Chunk-SHA256": strings.Repeat("0", 64)})
	if resp.StatusCode != 422 || !bytes.Contains(body, []byte("hash_mismatch")) {
		t.Fatalf("bad part hash status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = env.request(t, "PUT", "/api/v1/uploads/"+session.UploadID+"/parts/0",
		part0, map[string]string{"X-Chunk-SHA256": contentHash(part0)})
	if resp.StatusCode != 204 {
		t.Fatalf("good part status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = env.jsonRequest(t, "POST", "/api/v1/uploads/"+session.UploadID+"/complete",
		map[string]string{"content_hash": contentHash(content)})
	if resp.StatusCode != 409 || !bytes.Contains(body, []byte("upload_incomplete")) {
		t.Fatalf("incomplete status=%d body=%s", resp.StatusCode, body)
	}
	for i := 1; i*chunkSize < len(content); i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > len(content) {
			end = len(content)
		}
		part := content[start:end]
		resp, body = env.request(t, "PUT",
			fmt.Sprintf("/api/v1/uploads/%s/parts/%d", session.UploadID, i),
			part, map[string]string{"X-Chunk-SHA256": contentHash(part)})
		if resp.StatusCode != 204 {
			t.Fatalf("part %d status=%d body=%s", i, resp.StatusCode, body)
		}
	}
	resp, body = env.jsonRequest(t, "POST", "/api/v1/uploads/"+session.UploadID+"/complete",
		map[string]string{"content_hash": contentHash(content)})
	if resp.StatusCode != 200 {
		t.Fatalf("complete after resume status=%d body=%s", resp.StatusCode, body)
	}
}

func TestDeleteThresholdAndTrashRestore(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 1)
	a := env.upload(t, "a.txt", []byte("aaa"), 0)
	b := env.upload(t, "b.txt", []byte("bbb"), 0)
	c := env.upload(t, "c.txt", []byte("ccc"), 0)
	_ = c

	req := map[string]any{"items": []map[string]any{
		{"file_id": a.FileID, "base_version": a.Version},
		{"file_id": b.FileID, "base_version": b.Version},
	}}
	resp, body := env.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/entries/delete", req)
	if resp.StatusCode != 409 || !bytes.Contains(body, []byte("confirmation_required")) {
		t.Fatalf("threshold status=%d body=%s", resp.StatusCode, body)
	}
	req["confirm"] = true
	resp, body = env.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/entries/delete", req)
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"deleted_files":2`)) {
		t.Fatalf("delete status=%d body=%s", resp.StatusCode, body)
	}

	resp, body = env.request(t, "GET", "/api/v1/trash?sync_set_id=photos", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("trash status=%d body=%s", resp.StatusCode, body)
	}
	var trash struct {
		Items []struct {
			ID           string `json:"id"`
			OriginalPath string `json:"original_path"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &trash); err != nil {
		t.Fatalf("decode trash: %v", err)
	}
	if len(trash.Items) != 2 {
		t.Fatalf("expected 2 trash items, got %d: %s", len(trash.Items), body)
	}
	var restoreID string
	for _, item := range trash.Items {
		if item.OriginalPath == "a.txt" {
			restoreID = item.ID
		}
	}
	resp, body = env.jsonRequest(t, "POST", "/api/v1/trash/"+restoreID+"/restore", map[string]string{})
	if resp.StatusCode != 200 {
		t.Fatalf("restore status=%d body=%s", resp.StatusCode, body)
	}
	var restored fileEnvelope
	if err := json.Unmarshal(body, &restored); err != nil {
		t.Fatalf("decode restored: %v", err)
	}
	if restored.File.Path != "a.txt" || restored.File.Version != a.Version+2 {
		t.Fatalf("unexpected restored file: %+v", restored.File)
	}
	resp, body = env.download(t, restored.File, nil)
	if resp.StatusCode != 200 || string(body) != "aaa" {
		t.Fatalf("restored download status=%d body=%q", resp.StatusCode, body)
	}

	for _, item := range trash.Items {
		if item.OriginalPath == "b.txt" {
			resp, _ = env.request(t, "DELETE", "/api/v1/trash/"+item.ID, nil, nil)
			if resp.StatusCode != 204 {
				t.Fatalf("purge status=%d", resp.StatusCode)
			}
			resp.Body.Close()
		}
	}
}

func TestRecursiveMkdirDelete(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	resp, body := env.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/entries/mkdir", map[string]any{"path": "dir"})
	if resp.StatusCode != 200 {
		t.Fatalf("mkdir status=%d body=%s", resp.StatusCode, body)
	}
	env.upload(t, "dir/a.txt", []byte("a"), 0)
	env.upload(t, "dir/b.txt", []byte("b"), 0)

	resp, body = env.request(t, "GET", "/api/v1/sync-sets/photos/manifest?limit=100", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("manifest status=%d", resp.StatusCode)
	}
	var manifest struct {
		Items []store.FileEntry `json:"items"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	var dirID int64
	for _, item := range manifest.Items {
		if item.Path == "dir" {
			dirID = item.FileID
		}
	}
	if dirID == 0 {
		t.Fatalf("dir not in manifest: %s", body)
	}
	req := map[string]any{
		"items":     []map[string]any{{"file_id": dirID, "base_version": 1}},
		"recursive": true,
		"confirm":   true,
	}
	resp, body = env.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/entries/delete", req)
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"deleted_files":2`)) || !bytes.Contains(body, []byte(`"deleted_dirs":1`)) {
		t.Fatalf("recursive delete status=%d body=%s", resp.StatusCode, body)
	}
}

func TestModes(t *testing.T) {
	readOnly := newTestEnv(t, store.ModeReadOnly, 20)
	if code := eSession(t, readOnly, "x.txt", []byte("x"), 0); code != 403 {
		t.Fatalf("read-only upload status=%d", code)
	}

	uploadOnly := newTestEnv(t, store.ModeUploadOnly, 20)
	f := uploadOnly.upload(t, "backup.txt", []byte("one"), 0)
	f = uploadOnly.upload(t, "backup.txt", []byte("two"), 0)
	if f.Version != 2 {
		t.Fatalf("upload-only overwrite version=%d", f.Version)
	}
	req := map[string]any{"items": []map[string]any{{"file_id": f.FileID, "base_version": f.Version}}}
	resp, body := uploadOnly.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/entries/delete", req)
	if resp.StatusCode != 403 || !bytes.Contains(body, []byte("mode_upload_only")) {
		t.Fatalf("upload-only delete status=%d body=%s", resp.StatusCode, body)
	}
}

func TestManifestTombstones(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	f := env.upload(t, "gone.txt", []byte("bye"), 0)
	req := map[string]any{"items": []map[string]any{{"file_id": f.FileID, "base_version": f.Version}}}
	resp, body := env.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/entries/delete", req)
	if resp.StatusCode != 200 {
		t.Fatalf("delete status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = env.request(t, "GET", "/api/v1/sync-sets/photos/manifest", nil, nil)
	if bytes.Contains(body, []byte(`"gone.txt"`)) {
		t.Fatalf("deleted entry leaked into manifest: %s", body)
	}
	resp, body = env.request(t, "GET", "/api/v1/sync-sets/photos/manifest?include_deleted=true", nil, nil)
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"deleted":true`)) {
		t.Fatalf("tombstone manifest status=%d body=%s", resp.StatusCode, body)
	}
}

func TestPathTraversalRejected(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	req := map[string]any{
		"upload_id":    uuid.NewString(),
		"path":         "../escape.txt",
		"base_version": 0,
		"size":         1,
		"mtime":        1,
		"chunk_size":   chunkSize,
		"content_hash": contentHash([]byte("x")),
	}
	resp, body := env.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/uploads", req)
	if resp.StatusCode != 400 {
		t.Fatalf("traversal status=%d body=%s", resp.StatusCode, body)
	}
}

func TestWebSocketNotify(t *testing.T) {
	env := newTestEnv(t, store.ModeBidirectional, 20)
	wsURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/api/v1/ws"
	header := signHeaders(t, env.key, env.deviceID, "GET", "/api/v1/ws")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sync_set_ids": []string{"photos"}}); err != nil {
		t.Fatalf("ws subscribe: %v", err)
	}
	var subscribed map[string]any
	if err := conn.ReadJSON(&subscribed); err != nil {
		t.Fatalf("ws read subscribed: %v", err)
	}
	if subscribed["type"] != "subscribed" {
		t.Fatalf("unexpected ws message: %+v", subscribed)
	}

	env.upload(t, "ws.txt", []byte("notify"), 0)

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var msg map[string]any
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("ws read notify: %v", err)
		}
		if msg["type"] == "ping" {
			_ = conn.WriteJSON(map[string]any{"type": "pong"})
			continue
		}
		if msg["type"] != "notify" || msg["sync_set_id"] != "photos" {
			t.Fatalf("unexpected ws message: %+v", msg)
		}
		break
	}
}

func TestTrashCleanupSizeCap(t *testing.T) {
	env := newTestEnvWithTrash(t, store.ModeBidirectional, 20, store.TrashConfig{RetentionDays: 30, MaxBytes: 5})
	f := env.upload(t, "big.txt", []byte("0123456789"), 0)
	req := map[string]any{"items": []map[string]any{{"file_id": f.FileID, "base_version": f.Version}}}
	resp, body := env.jsonRequest(t, "POST", "/api/v1/sync-sets/photos/entries/delete", req)
	if resp.StatusCode != 200 {
		t.Fatalf("delete status=%d body=%s", resp.StatusCode, body)
	}
	entries, _, err := env.st.ListTrash(t.Context(), env.device.ID, "photos", 0, 100)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one trash entry, got %d err=%v", len(entries), err)
	}
	if err := env.st.CleanTrash(t.Context()); err != nil {
		t.Fatalf("clean trash: %v", err)
	}
	entries, _, err = env.st.ListTrash(t.Context(), env.device.ID, "photos", 0, 100)
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected trash to be empty, got %d err=%v", len(entries), err)
	}
}
