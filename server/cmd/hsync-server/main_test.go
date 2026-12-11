package main

import "testing"

func TestValidateListen(t *testing.T) {
	ok := []string{
		"127.0.0.1:8443",
		"localhost:8443",
		"[::1]:8443",
		"127.0.0.2:8443",
	}
	for _, addr := range ok {
		if err := validateListen(addr, "", ""); err != nil {
			t.Errorf("validateListen(%q) error: %v", addr, err)
		}
	}

	refused := []string{
		":8443",
		"0.0.0.0:8443",
		"[::]:8443",
		"192.168.1.10:8443",
		"example.com:8443",
	}
	for _, addr := range refused {
		if err := validateListen(addr, "", ""); err == nil {
			t.Errorf("validateListen(%q) succeeded, want error", addr)
		}
	}

	if err := validateListen("0.0.0.0:8443", "cert.pem", "key.pem"); err != nil {
		t.Errorf("TLS on non-loopback should be allowed: %v", err)
	}
	if err := validateListen("127.0.0.1:8443", "cert.pem", ""); err == nil {
		t.Error("cert without key should fail")
	}
	if err := validateListen("nope", "", ""); err == nil {
		t.Error("invalid address should fail")
	}
}
