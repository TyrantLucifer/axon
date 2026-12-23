package main

import (
	"strings"
	"testing"
)

func TestValidateJoinToken(t *testing.T) {
	valid := []string{
		"axn_0123456789abcdef0123456789abcdef0123456789abcdef",
		"custom_plaintext_secret_token",
	}
	for _, tok := range valid {
		if err := validateJoinToken(tok); err != nil {
			t.Fatalf("validateJoinToken(%q) unexpected error: %v", tok, err)
		}
	}

	if err := validateJoinToken("   "); err == nil || !strings.Contains(err.Error(), "requires --token") {
		t.Fatalf("expected missing token error, got: %v", err)
	}

	maskedCases := []string{
		"sha256:29a7...af8a",
		"SHA256:29a7...af8a",
		"sha256:0123456789abcdef",
		"axn_01...cdef",
		"sha256:29a7.••••af8a",
		"****",
	}
	for _, tok := range maskedCases {
		err := validateJoinToken(tok)
		if err == nil {
			t.Fatalf("validateJoinToken(%q) expected masked-token error, got nil", tok)
		}
		if !strings.Contains(err.Error(), "masked token fingerprint") {
			t.Fatalf("validateJoinToken(%q) unexpected error message: %v", tok, err)
		}
	}
}
