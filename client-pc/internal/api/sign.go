package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Signed requests carry the device id plus a timestamp, a single-use nonce and
// an ECDSA P-256 signature. The server verifies them; the enrollment token is
// only used once, to bind the public key to the device.
const (
	headerDevice    = "X-Hsync-Device"
	headerTimestamp = "X-Hsync-Timestamp"
	headerNonce     = "X-Hsync-Nonce"
	headerSignature = "X-Hsync-Signature"

	signatureScheme = "hsync-v1"
)

// signingPayload builds the canonical bytes both sides sign. Content-Length is
// intentionally excluded: reverse proxies may re-frame bodies as chunked and
// drop the header, which would make client and server diverge. Body integrity
// is covered by TLS plus the protocol's X-Chunk-SHA256 / content_hash fields.
func signingPayload(method, requestURI, timestamp, nonce string) []byte {
	return []byte(signatureScheme + "\n" +
		method + "\n" +
		requestURI + "\n" +
		timestamp + "\n" +
		nonce)
}

func signHeaders(method, requestURI, deviceID string, key *ecdsa.PrivateKey) (http.Header, error) {
	if deviceID == "" {
		return nil, errors.New("device id is empty")
	}
	if key == nil {
		return nil, errors.New("private key is missing")
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	nonce := hex.EncodeToString(raw)
	sum := sha256.Sum256(signingPayload(method, requestURI, timestamp, nonce))
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set(headerDevice, deviceID)
	h.Set(headerTimestamp, timestamp)
	h.Set(headerNonce, nonce)
	h.Set(headerSignature, base64.StdEncoding.EncodeToString(sig))
	return h, nil
}

// signRequest adds the signature headers for one HTTP request.
func signRequest(req *http.Request, deviceID string, key *ecdsa.PrivateKey) error {
	h, err := signHeaders(req.Method, req.URL.RequestURI(), deviceID, key)
	if err != nil {
		return err
	}
	for k, values := range h {
		req.Header[k] = values
	}
	if os.Getenv("HSYNC_DEBUG_SIGN") == "1" {
		log.Printf("sign: device=%s method=%s uri=%q content_length=%d",
			deviceID, req.Method, req.URL.RequestURI(), req.ContentLength)
	}
	return nil
}

// websocketHeaders signs the GET upgrade request.
func websocketHeaders(wsURL, deviceID string, key *ecdsa.PrivateKey) (http.Header, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, err
	}
	return signHeaders(http.MethodGet, u.RequestURI(), deviceID, key)
}

// EnrollResponse is returned by the one-time enrollment call.
type EnrollResponse struct {
	Device     Device `json:"device"`
	Enrolled   bool   `json:"enrolled"`
	ServerTime int64  `json:"server_time"`
}

// Enroll binds publicKeyB64 to the device identified by the enrollment token.
func Enroll(ctx context.Context, baseURL, token, publicKeyB64 string) (*EnrollResponse, error) {
	normalized, err := ValidateServerURL(baseURL)
	if err != nil {
		return nil, err
	}
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Bearer "))
	if token == "" {
		return nil, errors.New("注册令牌不能为空")
	}
	body, err := json.Marshal(map[string]string{"public_key": publicKeyB64})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, normalized+"/api/v1/devices/enroll", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readError(resp)
	}
	var out EnrollResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}
