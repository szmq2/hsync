package api

import "testing"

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
	c, err := New("https://sync.example.com", "token")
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

	c2, err := New("http://127.0.0.1:8443", "token")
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
