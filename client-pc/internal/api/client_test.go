package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"testing"

	"hsync/client-pc/internal/devicekey"
)

func TestValidateServerURL(t *testing.T) {
	allowed := map[string]string{
		"http://127.0.0.1:8443":      "http://127.0.0.1:8443",
		"http://127.0.0.1:8443/":     "http://127.0.0.1:8443",
		"http://localhost:8443":      "http://localhost:8443",
		"http://[::1]:8443":          "http://[::1]:8443",
		"https://sync.example.com":   "https://sync.example.com",
		"https://sync.example.com/":  "https://sync.example.com",
		" https://sync.example.com ": "https://sync.example.com",
	}
	for in, want := range allowed {
		got, err := ValidateServerURL(in)
		if err != nil {
			t.Errorf("ValidateServerURL(%q) error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ValidateServerURL(%q) = %q, want %q", in, got, want)
		}
	}

	rejected := []string{
		"",
		"http://example.com",
		"http://192.168.1.10:8443",
		"http://0.0.0.0:8443",
		"http://[::]:8443",
		"ws://127.0.0.1:8443",
		"ftp://127.0.0.1",
		"http://user:pass@127.0.0.1:8443",
		"127.0.0.1:8443",
	}
	for _, in := range rejected {
		if _, err := ValidateServerURL(in); err == nil {
			t.Errorf("ValidateServerURL(%q) succeeded, want error", in)
		}
	}
}

func TestWSURLUsesSecureSchemeForHTTPS(t *testing.T) {
	key, err := devicekey.Generate()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	c, err := New("https://sync.example.com", "device-1", key)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := c.WSURL()
	if err != nil {
		t.Fatalf("WSURL: %v", err)
	}
	if got != "wss://sync.example.com/api/v1/ws" {
		t.Fatalf("WSURL = %q, want wss://...", got)
	}

	c2, err := New("http://127.0.0.1:8443", "device-1", key)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err = c2.WSURL()
	if err != nil {
		t.Fatalf("WSURL: %v", err)
	}
	if got != "ws://127.0.0.1:8443/api/v1/ws" {
		t.Fatalf("WSURL = %q, want ws://...", got)
	}
}

func TestRequestSignatureVerifies(t *testing.T) {
	key, err := devicekey.Generate()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	c, err := New("https://sync.example.com", "device-1", key)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	req, err := c.newRequest(context.Background(), "GET", "/api/v1/me", nil)
	if err != nil {
		t.Fatalf("newRequest: %v", err)
	}
	if got := req.Header.Get("X-Hsync-Device"); got != "device-1" {
		t.Fatalf("device header = %q", got)
	}
	timestamp := req.Header.Get("X-Hsync-Timestamp")
	nonce := req.Header.Get("X-Hsync-Nonce")
	if _, err := strconv.ParseInt(timestamp, 10, 64); err != nil {
		t.Fatalf("timestamp = %q", timestamp)
	}
	if nonce == "" {
		t.Fatal("nonce is empty")
	}
	sig, err := base64.StdEncoding.DecodeString(req.Header.Get("X-Hsync-Signature"))
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	sum := sha256.Sum256(signingPayload("GET", "/api/v1/me", timestamp, nonce))
	if !ecdsa.VerifyASN1(&key.PublicKey, sum[:], sig) {
		t.Fatal("signature does not verify")
	}
}

func TestPrivateKeyRoundTrip(t *testing.T) {
	key, err := devicekey.Generate()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	path := t.TempDir() + "/device.key"
	if err := devicekey.Save(path, key); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := devicekey.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !loaded.PublicKey.Equal(&key.PublicKey) {
		t.Fatal("loaded key differs from the generated one")
	}
}
