package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"hsync/server/internal/apierr"
)

func debugSign() bool { return os.Getenv("HSYNC_DEBUG_SIGN") == "1" }

// Signed requests carry the device id plus a timestamp, a single-use nonce and
// an ECDSA P-256 signature over the canonical request line.
const (
	headerDevice    = "X-Hsync-Device"
	headerTimestamp = "X-Hsync-Timestamp"
	headerNonce     = "X-Hsync-Nonce"
	headerSignature = "X-Hsync-Signature"

	signatureScheme = "hsync-v1"
	maxClockSkew    = 5 * time.Minute
	nonceTTL        = 10 * time.Minute
	maxNonceLen     = 128
)

// signingPayload builds the exact bytes both sides sign (SHA-256 of them).
// Content-Length is intentionally NOT signed: reverse proxies commonly re-frame
// bodies as chunked and drop the header, which would make the value diverge
// between client and server. Body integrity is provided by TLS plus the
// protocol's X-Chunk-SHA256 / content_hash fields.
func signingPayload(method, requestURI, timestamp, nonce string) []byte {
	return []byte(signatureScheme + "\n" +
		method + "\n" +
		requestURI + "\n" +
		timestamp + "\n" +
		nonce)
}

// parseDevicePublicKey decodes a Base64 SPKI DER ECDSA P-256 public key.
func parseDevicePublicKey(encoded string) (*ecdsa.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, errors.New("public_key is not valid base64")
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, errors.New("public_key is not a valid DER public key")
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("public_key must be an ECDSA key")
	}
	if pub.Curve.Params().Name != elliptic.P256().Params().Name {
		return nil, errors.New("public_key must use the P-256 curve")
	}
	return pub, nil
}

// replayGuard remembers recently accepted nonces so a captured request cannot
// be replayed inside the timestamp window.
type replayGuard struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newReplayGuard() *replayGuard {
	return &replayGuard{seen: map[string]time.Time{}}
}

func (g *replayGuard) accept(nonce string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if exp, ok := g.seen[nonce]; ok && exp.After(now) {
		return false
	}
	if len(g.seen) > 4096 {
		for n, exp := range g.seen {
			if !exp.After(now) {
				delete(g.seen, n)
			}
		}
	}
	g.seen[nonce] = now.Add(nonceTTL)
	return true
}

// signed authenticates a request by verifying the device signature.
func (a *API) signed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deviceID := strings.TrimSpace(r.Header.Get(headerDevice))
		timestamp := strings.TrimSpace(r.Header.Get(headerTimestamp))
		nonce := strings.TrimSpace(r.Header.Get(headerNonce))
		signature := strings.TrimSpace(r.Header.Get(headerSignature))
		if deviceID == "" || timestamp == "" || nonce == "" || signature == "" {
			writeError(w, apierr.Unauthorized("unauthorized", "missing signature headers"))
			return
		}
		if len(nonce) > maxNonceLen {
			writeError(w, apierr.Unauthorized("bad_nonce", "nonce is too long"))
			return
		}
		device, err := a.store.GetDeviceByID(r.Context(), deviceID)
		if err != nil {
			writeError(w, err)
			return
		}
		if device.RevokedAt != nil {
			writeError(w, apierr.Unauthorized("device_revoked", "device has been revoked"))
			return
		}
		if device.PublicKey == nil {
			writeError(w, apierr.Unauthorized("not_enrolled", "device has no registered public key"))
			return
		}
		unix, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil {
			writeError(w, apierr.Unauthorized("bad_timestamp", "timestamp must be unix seconds"))
			return
		}
		now := time.Now()
		if skew := now.Sub(time.Unix(unix, 0)); skew > maxClockSkew || skew < -maxClockSkew {
			writeError(w, apierr.Unauthorized("stale_timestamp", "clock skew exceeds 5 minutes"))
			return
		}
		pub, err := parseDevicePublicKey(*device.PublicKey)
		if err != nil {
			writeError(w, apierr.New(500, "invalid_device_key", "stored device key is unusable"))
			return
		}
		sig, err := base64.StdEncoding.DecodeString(signature)
		if err != nil {
			writeError(w, apierr.Unauthorized("bad_signature", "signature is not valid base64"))
			return
		}
		sum := sha256.Sum256(signingPayload(r.Method, r.URL.RequestURI(), timestamp, nonce))
		if !ecdsa.VerifyASN1(pub, sum[:], sig) {
			if debugSign() {
				log.Printf("sign verify fail: device=%s method=%s uri=%q content_length=%d ts=%s nonce=%s sig_len=%d",
					device.ID, r.Method, r.URL.RequestURI(), r.ContentLength, timestamp, nonce, len(sig))
			}
			writeError(w, apierr.Unauthorized("bad_signature", "signature verification failed"))
			return
		}
		if !a.replay.accept(nonce, now) {
			writeError(w, apierr.Unauthorized("replay_detected", "nonce already used"))
			return
		}
		a.store.TouchDevice(r.Context(), device.ID)
		ctx := context.WithValue(r.Context(), deviceContextKey{}, device)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// tokenAuth authenticates the one-time enrollment token.
func (a *API) tokenAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			writeError(w, apierr.Unauthorized("unauthorized", "missing bearer token"))
			return
		}
		device, err := a.store.GetDeviceByToken(r.Context(), token)
		if err != nil {
			writeError(w, err)
			return
		}
		ctx := context.WithValue(r.Context(), deviceContextKey{}, device)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
