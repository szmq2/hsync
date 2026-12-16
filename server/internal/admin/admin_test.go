package admin_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hsync/server/internal/admin"
	"hsync/server/internal/store"
)

const testPassword = "correct horse battery staple"

type testEnv struct {
	t       *testing.T
	st      *store.Store
	srv     *httptest.Server
	dataDir string
	client  *http.Client
	csrf    string
}

func newTestEnv(t *testing.T, withPassword bool) *testEnv {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	st, err := store.Open(dataDir, store.Options{
		Trash:        store.TrashConfig{RetentionDays: 30, MaxBytes: 1 << 30},
		UploadExpiry: time.Hour,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if withPassword {
		hash, err := admin.HashPassword(testPassword)
		if err != nil {
			t.Fatalf("hash password: %v", err)
		}
		if err := st.SetAdminPassword(t.Context(), hash); err != nil {
			t.Fatalf("set password: %v", err)
		}
	}
	srv := httptest.NewServer(admin.NewHandler(st, admin.Options{Version: "test"}))
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	env := &testEnv{
		t:       t,
		st:      st,
		srv:     srv,
		dataDir: dataDir,
		client:  &http.Client{Jar: jar},
	}
	t.Cleanup(func() {
		srv.Close()
		st.Close()
	})
	return env
}

func (e *testEnv) request(method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			reader = strings.NewReader(v)
		default:
			data, err := json.Marshal(body)
			if err != nil {
				e.t.Fatalf("marshal: %v", err)
			}
			reader = bytes.NewReader(data)
		}
	}
	req, err := http.NewRequest(method, e.srv.URL+path, reader)
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	if reader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read body: %v", err)
	}
	return resp, data
}

func (e *testEnv) login() {
	e.t.Helper()
	resp, body := e.request("POST", "/admin/api/login", map[string]string{"password": testPassword}, nil)
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("login status = %d, body = %s", resp.StatusCode, body)
	}
	var out struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.CSRFToken == "" {
		e.t.Fatalf("login response missing csrf token: %s", body)
	}
	e.csrf = out.CSRFToken
}

func (e *testEnv) withCSRF() map[string]string {
	return map[string]string{"X-CSRF-Token": e.csrf}
}

func TestAdminDisabledWithoutPassword(t *testing.T) {
	env := newTestEnv(t, false)

	resp, body := env.request("GET", "/admin/", nil, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /admin/ status = %d, want 503", resp.StatusCode)
	}
	if !bytes.Contains(body, []byte("管理后台未启用")) {
		t.Fatalf("disabled page missing notice: %s", body)
	}
	resp, body = env.request("GET", "/admin/api/overview", nil, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("overview status = %d, want 503", resp.StatusCode)
	}
	if !bytes.Contains(body, []byte("admin_not_configured")) {
		t.Fatalf("overview error code missing: %s", body)
	}
	resp, _ = env.request("POST", "/admin/api/login", map[string]string{"password": testPassword}, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("login status = %d, want 503", resp.StatusCode)
	}
}

func TestLoginSessionAndCSRF(t *testing.T) {
	env := newTestEnv(t, true)

	resp, body := env.request("GET", "/admin/api/overview", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated overview status = %d, want 401", resp.StatusCode)
	}

	resp, _ = env.request("POST", "/admin/api/login", map[string]string{"password": "wrong password"}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password status = %d, want 401", resp.StatusCode)
	}

	resp, body = env.request("POST", "/admin/api/login", map[string]string{"password": testPassword}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", resp.StatusCode, body)
	}
	setCookie := resp.Header.Get("Set-Cookie")
	if !strings.Contains(setCookie, "HttpOnly") {
		t.Fatalf("session cookie missing HttpOnly: %s", setCookie)
	}
	if !strings.Contains(setCookie, "SameSite=Strict") {
		t.Fatalf("session cookie missing SameSite=Strict: %s", setCookie)
	}
	var login struct {
		Authenticated bool   `json:"authenticated"`
		CSRFToken     string `json:"csrf_token"`
	}
	if err := json.Unmarshal(body, &login); err != nil || !login.Authenticated || login.CSRFToken == "" {
		t.Fatalf("unexpected login response: %s", body)
	}
	env.csrf = login.CSRFToken

	resp, body = env.request("GET", "/admin/api/overview", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated overview status = %d, body = %s", resp.StatusCode, body)
	}

	resp, _ = env.request("POST", "/admin/api/devices", map[string]string{"name": "phone"}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing csrf status = %d, want 403", resp.StatusCode)
	}

	resp, body = env.request("POST", "/admin/api/devices", map[string]string{"name": "phone"}, env.withCSRF())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create device status = %d, body = %s", resp.StatusCode, body)
	}
	var created struct {
		Device struct {
			ID string `json:"id"`
		} `json:"device"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.Device.ID == "" ||
		!strings.HasPrefix(created.Token, "hsync_") {
		t.Fatalf("unexpected create device response: %s", body)
	}

	resp, body = env.request("GET", "/admin/api/devices", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"phone"`)) {
		t.Fatalf("device list status = %d, body = %s", resp.StatusCode, body)
	}

	resp, body = env.request("DELETE", "/admin/api/devices/"+created.Device.ID, nil, env.withCSRF())
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("delete active device status = %d, want 409, body = %s", resp.StatusCode, body)
	}
	resp, body = env.request("POST", "/admin/api/devices/"+created.Device.ID+"/revoke", nil, env.withCSRF())
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke device status = %d, body = %s", resp.StatusCode, body)
	}
	resp, body = env.request("DELETE", "/admin/api/devices/"+created.Device.ID, nil, env.withCSRF())
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete revoked device status = %d, body = %s", resp.StatusCode, body)
	}
	resp, body = env.request("GET", "/admin/api/devices", nil, nil)
	if resp.StatusCode != http.StatusOK || bytes.Contains(body, []byte(`"phone"`)) {
		t.Fatalf("device still listed after delete: %s", body)
	}

	resp, _ = env.request("POST", "/admin/api/logout", nil, env.withCSRF())
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", resp.StatusCode)
	}
	resp, _ = env.request("GET", "/admin/api/overview", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("overview after logout status = %d, want 401", resp.StatusCode)
	}
}

func TestSessionInvalidatedByPasswordChange(t *testing.T) {
	env := newTestEnv(t, true)
	env.login()

	hash, err := admin.HashPassword("another strong password")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if err := env.st.SetAdminPassword(t.Context(), hash); err != nil {
		t.Fatalf("set password: %v", err)
	}
	resp, _ := env.request("GET", "/admin/api/overview", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("overview after password change status = %d, want 401", resp.StatusCode)
	}
}

func TestLoginRateLimit(t *testing.T) {
	env := newTestEnv(t, true)
	for i := 0; i < 5; i++ {
		resp, _ := env.request("POST", "/admin/api/login", map[string]string{"password": "nope"}, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want 401", i+1, resp.StatusCode)
		}
	}
	resp, body := env.request("POST", "/admin/api/login", map[string]string{"password": testPassword}, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("rate limited status = %d, want 429 (body %s)", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatalf("429 response missing Retry-After")
	}
}

func TestSyncSetModeAndGrants(t *testing.T) {
	env := newTestEnv(t, true)
	env.login()

	resp, body := env.request("POST", "/admin/api/sync-sets", map[string]any{
		"id": "photos", "name": "Photos", "root": "photos", "mode": "bidirectional", "delete_threshold": 50,
	}, env.withCSRF())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create sync set status = %d, body = %s", resp.StatusCode, body)
	}
	resp, body = env.request("POST", "/admin/api/sync-sets", map[string]any{
		"id": "nested", "name": "Nested", "root": "photos/sub",
	}, env.withCSRF())
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("overlapping root status = %d, want 409, body = %s", resp.StatusCode, body)
	}
	resp, body = env.request("POST", "/admin/api/sync-sets", map[string]any{
		"id": "escape", "name": "Escape", "root": "../outside",
	}, env.withCSRF())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("escaping root status = %d, want 400, body = %s", resp.StatusCode, body)
	}

	var deviceIDs []string
	for _, name := range []string{"pc", "phone"} {
		resp, body = env.request("POST", "/admin/api/devices", map[string]string{"name": name}, env.withCSRF())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create device %s status = %d, body = %s", name, resp.StatusCode, body)
		}
		var created struct {
			Device struct {
				ID string `json:"id"`
			} `json:"device"`
		}
		if err := json.Unmarshal(body, &created); err != nil {
			t.Fatalf("decode device: %v", err)
		}
		deviceIDs = append(deviceIDs, created.Device.ID)
	}

	resp, body = env.request("POST", "/admin/api/sync-sets/photos/grants",
		map[string]any{"grant": deviceIDs}, env.withCSRF())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant status = %d, body = %s", resp.StatusCode, body)
	}
	var grants struct {
		Items []struct {
			DeviceID string `json:"device_id"`
			Enabled  bool   `json:"enabled"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &grants); err != nil || len(grants.Items) != 2 {
		t.Fatalf("grant response: %s", body)
	}
	for _, g := range grants.Items {
		if !g.Enabled {
			t.Fatalf("grant not enabled: %s", body)
		}
	}

	resp, body = env.request("POST", "/admin/api/sync-sets/photos/mode",
		map[string]string{"mode": "read_only"}, env.withCSRF())
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"read_only"`)) {
		t.Fatalf("mode update status = %d, body = %s", resp.StatusCode, body)
	}

	resp, body = env.request("POST", "/admin/api/sync-sets/photos/grants",
		map[string]any{"revoke": []string{deviceIDs[0]}}, env.withCSRF())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke status = %d, body = %s", resp.StatusCode, body)
	}
	var after struct {
		Items []struct {
			DeviceID string `json:"device_id"`
			Enabled  bool   `json:"enabled"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &after); err != nil {
		t.Fatalf("decode revoke response: %v", err)
	}
	for _, g := range after.Items {
		if g.DeviceID == deviceIDs[0] && g.Enabled {
			t.Fatalf("device grant still enabled: %s", body)
		}
		if g.DeviceID == deviceIDs[1] && !g.Enabled {
			t.Fatalf("second device grant unexpectedly disabled: %s", body)
		}
	}
}

func TestFileBrowsingTraversalAndRangeDownload(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.st.CreateSyncSet(t.Context(), "photos", "Photos", "photos", store.ModeBidirectional, 20); err != nil {
		t.Fatalf("create sync set: %v", err)
	}
	root := filepath.Join(env.dataDir, "files", "photos")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "a.txt"), []byte("abcdefghij"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(env.dataDir, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	env.login()

	resp, body := env.request("GET", "/admin/api/files?sync_set_id=photos&path=", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"sub"`)) {
		t.Fatalf("root listing status = %d, body = %s", resp.StatusCode, body)
	}
	resp, body = env.request("GET", "/admin/api/files?sync_set_id=photos&path=sub", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("a.txt")) {
		t.Fatalf("sub listing status = %d, body = %s", resp.StatusCode, body)
	}

	badPaths := []string{
		"..",
		"../secret.txt",
		"sub/../../secret.txt",
		"/etc/passwd",
		`C:\windows\win.ini`,
		"sub/%2e%2e/%2e%2e/secret.txt",
	}
	for _, p := range badPaths {
		resp, body = env.request("GET", "/admin/api/files?sync_set_id=photos&path="+p, nil, nil)
		if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusForbidden &&
			resp.StatusCode != http.StatusNotFound {
			t.Fatalf("traversal path %q status = %d, body = %s", p, resp.StatusCode, body)
		}
	}

	resp, body = env.request("GET", "/admin/api/files/download?sync_set_id=photos&path=..%2Fsecret.txt", nil, nil)
	if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("download traversal status = %d, body = %s", resp.StatusCode, body)
	}

	resp, body = env.request("GET", "/admin/api/files/download?sync_set_id=photos&path=sub%2Fa.txt", nil, nil)
	if resp.StatusCode != http.StatusOK || string(body) != "abcdefghij" {
		t.Fatalf("download status = %d, body = %q", resp.StatusCode, body)
	}

	resp, body = env.request("GET", "/admin/api/files/download?sync_set_id=photos&path=sub%2Fa.txt",
		nil, map[string]string{"Range": "bytes=2-5"})
	if resp.StatusCode != http.StatusPartialContent || string(body) != "cdef" {
		t.Fatalf("range download status = %d, body = %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Range"); got != "bytes 2-5/10" {
		t.Fatalf("Content-Range = %q", got)
	}

	resp, _ = env.request("GET", "/admin/api/files/download?sync_set_id=photos&path=sub", nil, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("directory download status = %d, want 400", resp.StatusCode)
	}

	// Symlink escaping the sync set root must never be browseable or downloadable.
	if err := os.Symlink(env.dataDir, filepath.Join(root, "escape")); err == nil {
		resp, body = env.request("GET", "/admin/api/files?sync_set_id=photos&path=", nil, nil)
		if resp.StatusCode != http.StatusOK || bytes.Contains(body, []byte(`"escape"`)) {
			t.Fatalf("root listing exposed symlink: %s", body)
		}
		resp, _ = env.request("GET", "/admin/api/files/download?sync_set_id=photos&path=escape%2Fsecret.txt", nil, nil)
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("symlink download status = %d, want 400/403", resp.StatusCode)
		}
	} else {
		t.Logf("symlink not supported on this system: %v", err)
	}

	// An unauthenticated client must not reach file endpoints.
	anon := &http.Client{}
	resp, err := anon.Get(env.srv.URL + "/admin/api/files?sync_set_id=photos&path=")
	if err != nil {
		t.Fatalf("anon request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous files status = %d, want 401", resp.StatusCode)
	}
}

func TestFilePreviewAndThumbnails(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.st.CreateSyncSet(t.Context(), "media", "Media", "media", store.ModeBidirectional, 20); err != nil {
		t.Fatalf("create sync set: %v", err)
	}
	root := filepath.Join(env.dataDir, "files", "media")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeImage := func(name string, width, height int, asJPEG bool) {
		img := image.NewNRGBA(image.Rect(0, 0, width, height))
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: 120, A: 255})
			}
		}
		var buf bytes.Buffer
		if asJPEG {
			if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
				t.Fatalf("encode jpeg: %v", err)
			}
		} else if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("encode png: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, name), buf.Bytes(), 0o600); err != nil {
			t.Fatalf("write image: %v", err)
		}
	}
	writeFile := func(name, content string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeImage("small.png", 8, 8, false)
	writeImage("big.png", 640, 480, false)
	writeImage("photo.jpg", 640, 480, true)
	writeFile("note.txt", "hello preview")
	writeFile("page.html", "<script>alert(1)</script>")
	writeFile("pic.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	writeFile("doc.pdf", "%PDF-1.4\n%fake pdf\n")
	writeFile("clip.mp4", strings.Repeat("v", 100))
	writeFile("sound.mp3", strings.Repeat("a", 64))
	writeFile("data.bin", "binary")
	env.login()

	url := func(kind, name string) string {
		return "/admin/api/files/" + kind + "?sync_set_id=media&path=" + name
	}

	// Text and HTML are served as plain text, never executed as documents.
	resp, body := env.request("GET", url("preview", "note.txt"), nil, nil)
	if resp.StatusCode != http.StatusOK || string(body) != "hello preview" {
		t.Fatalf("text preview status=%d body=%q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("text content-type = %q", ct)
	}
	resp, body = env.request("GET", url("preview", "page.html"), nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("html preview status=%d type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !bytes.Contains(body, []byte("<script>")) {
		t.Fatalf("html preview should show source, got %q", body)
	}

	// SVG is served as an image with a sandboxing CSP.
	resp, _ = env.request("GET", url("preview", "pic.svg"), nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("svg status=%d type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("svg CSP = %q, want sandbox", csp)
	}

	// PDF is inline so it can be embedded in the same-origin preview iframe.
	resp, _ = env.request("GET", url("preview", "doc.pdf"), nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf status=%d type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "inline") {
		t.Fatalf("pdf content-disposition = %q", cd)
	}
	if resp.Header.Get("X-Frame-Options") != "" {
		t.Fatalf("pdf response must allow same-origin iframe, got X-Frame-Options=%q",
			resp.Header.Get("X-Frame-Options"))
	}

	// Audio and video support Range requests for seeking.
	resp, body = env.request("GET", url("preview", "clip.mp4"), nil, map[string]string{"Range": "bytes=0-4"})
	if resp.StatusCode != http.StatusPartialContent || string(body) != "vvvvv" {
		t.Fatalf("video range status=%d body=%q", resp.StatusCode, body)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "video/mp4") {
		t.Fatalf("video content-type = %q", resp.Header.Get("Content-Type"))
	}
	if got := resp.Header.Get("Content-Range"); got != "bytes 0-4/100" {
		t.Fatalf("video Content-Range = %q", got)
	}
	resp, _ = env.request("GET", url("preview", "sound.mp3"), nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "audio/mpeg") {
		t.Fatalf("audio status=%d type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	// Unsupported types return 415 so the UI offers download only.
	resp, _ = env.request("GET", url("preview", "data.bin"), nil, nil)
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("unsupported preview status=%d, want 415", resp.StatusCode)
	}

	// Thumbnails are downscaled raster images.
	resp, body = env.request("GET", url("thumb", "big.png"), nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("png thumb status=%d type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	thumb, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("decode thumb: %v", err)
	}
	if b := thumb.Bounds(); b.Dx() > 320 || b.Dy() > 320 {
		t.Fatalf("thumbnail size = %dx%d, want <=320", b.Dx(), b.Dy())
	}
	resp, _ = env.request("GET", url("thumb", "photo.jpg"), nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("jpeg thumb status=%d type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp, _ = env.request("GET", url("thumb", "pic.svg"), nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("svg thumb status=%d type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp, _ = env.request("GET", url("thumb", "note.txt"), nil, nil)
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("text thumb status=%d, want 415", resp.StatusCode)
	}

	// Preview endpoints still enforce traversal protection and authentication.
	resp, _ = env.request("GET", "/admin/api/files/preview?sync_set_id=media&path=..%2Fsecret.txt", nil, nil)
	if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("preview traversal status=%d, want 400/403", resp.StatusCode)
	}
	anon := &http.Client{}
	resp, err = anon.Get(env.srv.URL + url("preview", "note.txt"))
	if err != nil {
		t.Fatalf("anon preview: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous preview status=%d, want 401", resp.StatusCode)
	}
}

func TestMarkdownPreviewSanitized(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.st.CreateSyncSet(t.Context(), "docs", "Docs", "docs", store.ModeBidirectional, 20); err != nil {
		t.Fatalf("create sync set: %v", err)
	}
	root := filepath.Join(env.dataDir, "files", "docs")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	markdown := `# 标题

- 列表项一
- 列表项二

| 列 A | 列 B |
| --- | --- |
| 1 | 2 |

` + "```go\nfmt.Println(\"hi\")\n```" + `

> 引用内容

**强调文本**

[正常链接](https://example.com/docs)

![图片](https://example.com/pic.png)

<script>alert('xss')</script>

[危险链接](javascript:alert(1))

<img src="x" onerror="alert(1)">

<b onclick="alert(1)">粗体</b>
`
	if err := os.WriteFile(filepath.Join(root, "readme.md"), []byte(markdown), 0o600); err != nil {
		t.Fatalf("write markdown: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "other.markdown"), []byte("# Second"), 0o600); err != nil {
		t.Fatalf("write markdown: %v", err)
	}
	env.login()

	resp, body := env.request("GET", "/admin/api/files/preview?sync_set_id=docs&path=readme.md", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("markdown status = %d, body = %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("markdown content-type = %q", ct)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("markdown CSP = %q, want sandbox", csp)
	}
	html := string(body)
	for _, want := range []string{
		"<h1>", "<ul>", "<li>", "<table>", "<th>", "<td>", "<pre>", "<code", "<blockquote>",
		`href="https://example.com/docs"`, `src="https://example.com/pic.png"`, "<strong>",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered markdown missing %q:\n%s", want, html)
		}
	}
	for _, bad := range []string{"<script", "onerror", "onclick", "javascript:"} {
		if strings.Contains(strings.ToLower(html), strings.ToLower(bad)) {
			t.Fatalf("rendered markdown still contains %q:\n%s", bad, html)
		}
	}

	resp, body = env.request("GET", "/admin/api/files/preview?sync_set_id=docs&path=other.markdown", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("<h1>Second</h1>")) {
		t.Fatalf(".markdown status = %d, body = %s", resp.StatusCode, body)
	}
}

func TestTrashEndpoints(t *testing.T) {
	env := newTestEnv(t, true)
	env.login()

	resp, body := env.request("GET", "/admin/api/trash", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"items"`)) {
		t.Fatalf("trash list status = %d, body = %s", resp.StatusCode, body)
	}
	resp, _ = env.request("POST", "/admin/api/trash/does-not-exist/restore", map[string]string{}, env.withCSRF())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("restore missing trash status = %d, want 404", resp.StatusCode)
	}
	resp, _ = env.request("DELETE", "/admin/api/trash/does-not-exist", nil, env.withCSRF())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("purge without confirm status = %d, want 400", resp.StatusCode)
	}
	resp, _ = env.request("DELETE", "/admin/api/trash/does-not-exist?confirm=true", nil, env.withCSRF())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("purge missing trash status = %d, want 404", resp.StatusCode)
	}
}

func TestOverviewCounts(t *testing.T) {
	env := newTestEnv(t, true)
	env.login()
	if _, _, err := env.st.CreateDevice(t.Context(), "laptop"); err != nil {
		t.Fatalf("create device: %v", err)
	}
	if _, err := env.st.CreateSyncSet(t.Context(), "docs", "Docs", "docs", store.ModeReadOnly, 20); err != nil {
		t.Fatalf("create sync set: %v", err)
	}
	resp, body := env.request("GET", "/admin/api/overview", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview status = %d, body = %s", resp.StatusCode, body)
	}
	var overview struct {
		Devices struct {
			Total int `json:"total"`
		} `json:"devices"`
		SyncSets int `json:"sync_sets"`
	}
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if overview.Devices.Total != 1 || overview.SyncSets != 1 {
		t.Fatalf("unexpected overview counts: %s", body)
	}
}
