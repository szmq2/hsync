// Package admin implements the embedded web management console mounted at
// /admin. It authenticates a single administrator with a password stored in
// the hsync database and a session cookie, independent of device tokens.
package admin

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hsync/server/internal/apierr"
	"hsync/server/internal/store"
)

const (
	cookieName     = "hsync_admin"
	loginMaxFails  = 5
	loginFailWin   = 15 * time.Minute
	defaultTimeout = 12 * time.Hour
)

//go:embed static
var staticFiles embed.FS

// Options configures the admin console.
type Options struct {
	Version    string
	SessionTTL time.Duration
	// Notify is called after an admin restore so subscribed clients refresh.
	Notify func(syncSetID string, seq int64)
}

// Handler serves the admin console and its JSON API.
type Handler struct {
	store    *store.Store
	opts     Options
	sessions *sessionStore
	limiter  *loginLimiter
	static   http.Handler
	mux      http.Handler
}

// NewHandler builds the admin console handler for the /admin subtree.
func NewHandler(st *store.Store, opts Options) *Handler {
	if opts.SessionTTL <= 0 {
		opts.SessionTTL = defaultTimeout
	}
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic("admin: embedded static assets missing: " + err.Error())
	}
	fileServer := http.StripPrefix("/admin", http.FileServerFS(sub))
	h := &Handler{
		store:    st,
		opts:     opts,
		sessions: newSessionStore(opts.SessionTTL),
		limiter:  newLoginLimiter(loginMaxFails, loginFailWin),
		static:   noCache(fileServer),
	}
	h.mux = h.routes()
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if v := recover(); v != nil {
			log.Printf("panic serving admin %s %s: %v", r.Method, r.URL.Path, v)
			writeError(w, apierr.New(500, "internal", "internal server error"))
		}
	}()
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/", http.StatusFound)
	})
	mux.Handle("GET /admin/", h.static)
	mux.HandleFunc("GET /admin/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, apierr.NotFound("api endpoint not found"))
	})

	mux.HandleFunc("POST /admin/api/login", h.login)
	mux.HandleFunc("GET /admin/api/session", h.sessionStatus)
	mux.Handle("POST /admin/api/logout", h.require(http.HandlerFunc(h.logout)))

	mux.Handle("GET /admin/api/overview", h.require(http.HandlerFunc(h.overview)))
	mux.Handle("GET /admin/api/devices", h.require(http.HandlerFunc(h.listDevices)))
	mux.Handle("POST /admin/api/devices", h.require(http.HandlerFunc(h.createDevice)))
	mux.Handle("POST /admin/api/devices/{device_id}/revoke", h.require(http.HandlerFunc(h.revokeDevice)))
	mux.Handle("DELETE /admin/api/devices/{device_id}", h.require(http.HandlerFunc(h.deleteDevice)))
	mux.Handle("GET /admin/api/sync-sets", h.require(http.HandlerFunc(h.listSyncSets)))
	mux.Handle("POST /admin/api/sync-sets", h.require(http.HandlerFunc(h.createSyncSet)))
	mux.Handle("POST /admin/api/sync-sets/{sync_set_id}/mode", h.require(http.HandlerFunc(h.updateSyncSetMode)))
	mux.Handle("GET /admin/api/sync-sets/{sync_set_id}/grants", h.require(http.HandlerFunc(h.listGrants)))
	mux.Handle("POST /admin/api/sync-sets/{sync_set_id}/grants", h.require(http.HandlerFunc(h.updateGrants)))
	mux.Handle("GET /admin/api/trash", h.require(http.HandlerFunc(h.listTrash)))
	mux.Handle("POST /admin/api/trash/{trash_id}/restore", h.require(http.HandlerFunc(h.restoreTrash)))
	mux.Handle("DELETE /admin/api/trash/{trash_id}", h.require(http.HandlerFunc(h.purgeTrash)))
	mux.Handle("GET /admin/api/files", h.require(http.HandlerFunc(h.listFiles)))
	mux.Handle("DELETE /admin/api/files", h.require(http.HandlerFunc(h.deleteFile)))
	mux.Handle("GET /admin/api/files/preview", h.require(http.HandlerFunc(h.previewFile)))
	mux.Handle("GET /admin/api/files/thumb", h.require(http.HandlerFunc(h.thumbFile)))
	mux.Handle("GET /admin/api/files/download", h.require(http.HandlerFunc(h.downloadFile)))
	mux.Handle("GET /admin/api/changes", h.require(http.HandlerFunc(h.listChanges)))

	return h.securityHeaders(h.gate(mux))
}

// gate disables the whole console until an administrator password is set.
func (h *Handler) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hash, err := h.store.AdminPasswordHash(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		if hash == "" {
			if strings.HasPrefix(r.URL.Path, "/admin/api/") {
				writeError(w, apierr.New(503, "admin_not_configured",
					"管理员密码未设置，请在服务器上运行: hs admin set-password"))
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8">
<title>hsync 管理后台</title>
<h1>管理后台未启用</h1>
<p>尚未设置管理员密码。请在服务器上执行：</p>
<pre>hs admin set-password --data &lt;数据目录&gt;</pre>
<p>设置完成后刷新本页。</p>
</html>`)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
				"connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

type sessionContextKey struct{}

type sessionInfo struct {
	id   string
	csrf string
}

func sessionFrom(r *http.Request) *sessionInfo {
	info, _ := r.Context().Value(sessionContextKey{}).(*sessionInfo)
	return info
}

func (h *Handler) require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(cookieName)
		if err != nil || cookie.Value == "" {
			writeError(w, apierr.Unauthorized("unauthorized", "请先登录"))
			return
		}
		sess, ok := h.sessions.get(cookie.Value)
		if !ok {
			clearCookie(w, r)
			writeError(w, apierr.Unauthorized("unauthorized", "会话已过期，请重新登录"))
			return
		}
		hash, err := h.store.AdminPasswordHash(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		if hash == "" || hashFingerprint(hash) != sess.fingerprint {
			h.sessions.delete(cookie.Value)
			clearCookie(w, r)
			writeError(w, apierr.Unauthorized("unauthorized", "管理员密码已变更，请重新登录"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			token := r.Header.Get("X-CSRF-Token")
			if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(sess.csrf)) != 1 {
				writeError(w, apierr.Forbidden("csrf_failed", "CSRF 校验失败，请刷新页面后重试"))
				return
			}
		}
		ctx := context.WithValue(r.Context(), sessionContextKey{}, &sessionInfo{id: cookie.Value, csrf: sess.csrf})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (h *Handler) sessionStatus(w http.ResponseWriter, r *http.Request) {
	resp := struct {
		Authenticated bool   `json:"authenticated"`
		CSRFToken     string `json:"csrf_token,omitempty"`
		Version       string `json:"version"`
	}{Version: h.opts.Version}

	cookie, err := r.Cookie(cookieName)
	if err == nil && cookie.Value != "" {
		if sess, ok := h.sessions.get(cookie.Value); ok {
			if hash, err := h.store.AdminPasswordHash(r.Context()); err == nil &&
				hash != "" && hashFingerprint(hash) == sess.fingerprint {
				resp.Authenticated = true
				resp.CSRFToken = sess.csrf
			} else {
				h.sessions.delete(cookie.Value)
				clearCookie(w, r)
			}
		} else {
			clearCookie(w, r)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	if info := sessionFrom(r); info != nil {
		h.sessions.delete(info.id)
	}
	clearCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

type loginRequest struct {
	Password string `json:"password"`
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	client := clientAddr(r)
	if ok, retry := h.limiter.allow(client); !ok {
		seconds := int(retry.Seconds() + 0.999)
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeError(w, apierr.New(429, "too_many_attempts",
			"登录失败次数过多，请在 "+strconv.Itoa(seconds)+" 秒后重试"))
		return
	}
	var req loginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Password == "" || len(req.Password) > 1024 {
		writeError(w, apierr.BadRequest("请输入密码"))
		return
	}
	hash, err := h.store.AdminPasswordHash(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	if hash == "" || !verifyPassword(hash, req.Password) {
		h.limiter.fail(client)
		writeError(w, apierr.Unauthorized("invalid_credentials", "密码错误"))
		return
	}
	h.limiter.reset(client)
	id, csrf, err := h.sessions.create(hashFingerprint(hash))
	if err != nil {
		writeError(w, err)
		return
	}
	setCookie(w, r, id, h.opts.SessionTTL)
	writeJSON(w, http.StatusOK, struct {
		Authenticated bool   `json:"authenticated"`
		CSRFToken     string `json:"csrf_token"`
		Version       string `json:"version"`
	}{Authenticated: true, CSRFToken: csrf, Version: h.opts.Version})
}

func setCookie(w http.ResponseWriter, r *http.Request, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    value,
		Path:     "/admin",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

func clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/admin",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func noCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

type errorEnvelope struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, err error) {
	var ae *apierr.Error
	if errors.As(err, &ae) {
		writeJSON(w, ae.Status, errorEnvelope{Error: errorPayload{Code: ae.Code, Message: ae.Message}})
		return
	}
	log.Printf("admin internal error: %v", err)
	writeJSON(w, http.StatusInternalServerError,
		errorEnvelope{Error: errorPayload{Code: "internal", Message: "internal server error"}})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return apierr.BadRequest("请求体不能为空")
		}
		return apierr.BadRequest("请求体不是合法 JSON")
	}
	return nil
}

// decodeOptionalJSON parses a JSON body when one is present and reports whether
// a body was supplied.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) (bool, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return false, apierr.BadRequest("读取请求体失败")
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return false, apierr.BadRequest("请求体不是合法 JSON")
	}
	return true, nil
}
