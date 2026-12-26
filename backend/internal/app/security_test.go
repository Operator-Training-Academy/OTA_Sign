package app

import (
	"net/url"
	"testing"
)

func TestCatalogScopeForFolder(t *testing.T) {
	if catalogScopeForFolder("4", "4", "5") != "core" {
		t.Fatal("expected core")
	}
	if catalogScopeForFolder("5", "4", "5") != "local" {
		t.Fatal("expected local")
	}
	if catalogScopeForFolder("9", "4", "5") != "unmanaged" || catalogScopeForFolder("", "4", "5") != "unmanaged" {
		t.Fatal("expected unmanaged")
	}
}

func TestServiceURLValidation(t *testing.T) {
	if err := validateServiceURL("https://sign.example.com", false); err != nil {
		t.Fatal(err)
	}
	if err := validateServiceURL("http://docuseal:3000", true); err != nil {
		t.Fatal(err)
	}
	if err := validateServiceURL("http://sign.example.com", true); err == nil {
		t.Fatal("public http should be rejected")
	}
	if err := validateServiceURL("http://10.0.0.8:3000", true); err != nil {
		t.Fatal(err)
	}
}

func TestDocumentOriginAllowlist(t *testing.T) {
	allowed, err := url.Parse("https://sign.example.com/files/1")
	if err != nil {
		t.Fatal(err)
	}
	if !sameOrigin(allowed, "https://sign.example.com") {
		t.Fatal("expected configured origin")
	}
	rejected, err := url.Parse("https://attacker.example/files/1")
	if err != nil {
		t.Fatal(err)
	}
	if sameOrigin(rejected, "https://sign.example.com") {
		t.Fatal("expected foreign origin to be rejected")
	}
}

func TestCSRFToken(t *testing.T) {
	key := []byte("test-key")
	token := csrfToken(key, "session")
	if !validCSRFToken(key, "session", token) || validCSRFToken(key, "other", token) {
		t.Fatal("csrf token validation failed")
	}
}
