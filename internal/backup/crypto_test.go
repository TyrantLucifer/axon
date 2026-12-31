package backup

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

func TestPBKDF2HMACSHA256Vector(t *testing.T) {
	// Standard PBKDF2-HMAC-SHA256 test vector: password="password", salt="salt", c=2, dkLen=32.
	dk := pbkdf2HMACSHA256([]byte("password"), []byte("salt"), 2, 32)
	got := hex.EncodeToString(dk)
	const want = "ae4d0c95af6b46d32d0adff928f06dd02a303f8ef3c251dfd6e2d85a95474c43"
	if got != want {
		t.Fatalf("pbkdf2 mismatch:\n got %s\nwant %s", got, want)
	}
}

func TestSealAndOpenObject(t *testing.T) {
	km, err := DeriveKeyMaterial("super-secret-pass", KDFParams{
		Algorithm:  "pbkdf2-hmac-sha256",
		Iterations: 10_000,
		Salt:       []byte("0123456789abcdef0123456789abcdef"),
	})
	if err != nil {
		t.Fatalf("DeriveKeyMaterial: %v", err)
	}

	plain := []byte("hello axon encrypted payload")
	aad := []byte("object:abc123")
	sealed, err := SealObject(km.Key, plain, aad)
	if err != nil {
		t.Fatalf("SealObject: %v", err)
	}

	got, err := OpenObject(km.Key, sealed, aad)
	if err != nil {
		t.Fatalf("OpenObject: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("decrypted mismatch: got %q want %q", got, plain)
	}

	// Swapping AAD must fail authentication.
	if _, err := OpenObject(km.Key, sealed, []byte("object:other")); !errors.Is(err, ErrInvalidPassphrase) {
		t.Fatalf("expected ErrInvalidPassphrase on wrong AAD, got %v", err)
	}

	// Wrong key must fail authentication.
	wrongKM, _ := DeriveKeyMaterial("wrong-pass", km.KDF)
	if wrongKM.VerifyCheck(km.Check) {
		t.Fatal("VerifyCheck unexpectedly succeeded for wrong passphrase")
	}
	if _, err := OpenObject(wrongKM.Key, sealed, aad); !errors.Is(err, ErrInvalidPassphrase) {
		t.Fatalf("expected ErrInvalidPassphrase on wrong key, got %v", err)
	}
}

func TestEncryptedStreamMultiChunkAndTamper(t *testing.T) {
	km, err := DeriveKeyMaterial("stream-passphrase", KDFParams{
		Algorithm:  "pbkdf2-hmac-sha256",
		Iterations: 10_000,
		Salt:       []byte("fedcba9876543210fedcba9876543210"),
	})
	if err != nil {
		t.Fatalf("DeriveKeyMaterial: %v", err)
	}

	// Use a small 64-byte block size to exercise multi-frame streaming.
	plain := bytes.Repeat([]byte("axon-stream-data-0123456789-"), 15)
	var wire bytes.Buffer
	ew, err := newEncryptedStreamWriterWithKM(&wire, km, 64)
	if err != nil {
		t.Fatalf("newEncryptedStreamWriterWithKM: %v", err)
	}
	if _, err := ew.Write(plain); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := ew.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if !IsEncryptedStreamHeader(wire.Bytes()) {
		t.Fatal("expected IsEncryptedStreamHeader to return true")
	}

	// 1. Happy path decrypt.
	er, err := NewEncryptedStreamReader(bytes.NewReader(wire.Bytes()), "stream-passphrase")
	if err != nil {
		t.Fatalf("NewEncryptedStreamReader: %v", err)
	}
	got, err := io.ReadAll(er)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("stream decrypt mismatch: len %d vs %d", len(got), len(plain))
	}

	// 2. Wrong passphrase fails.
	erWrong, err := NewEncryptedStreamReader(bytes.NewReader(wire.Bytes()), "wrong-pass")
	if err != nil {
		t.Fatalf("NewEncryptedStreamReader(wrong): %v", err)
	}
	if _, err := io.ReadAll(erWrong); !errors.Is(err, ErrInvalidPassphrase) {
		t.Fatalf("expected ErrInvalidPassphrase, got %v", err)
	}

	// 3. Truncation before final frame fails.
	truncated := wire.Bytes()[:len(wire.Bytes())-30]
	erTrunc, err := NewEncryptedStreamReader(bytes.NewReader(truncated), "stream-passphrase")
	if err != nil {
		t.Fatalf("NewEncryptedStreamReader(trunc): %v", err)
	}
	if _, err := io.ReadAll(erTrunc); err == nil {
		t.Fatal("expected error for truncated encrypted stream")
	}

	// 4. Trailing garbage after final frame fails.
	withTrailing := append(append([]byte(nil), wire.Bytes()...), 0xde, 0xad)
	erTrail, err := NewEncryptedStreamReader(bytes.NewReader(withTrailing), "stream-passphrase")
	if err != nil {
		t.Fatalf("NewEncryptedStreamReader(trailing): %v", err)
	}
	if _, err := io.ReadAll(erTrail); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("expected ErrInvalidEnvelope for trailing bytes, got %v", err)
	}
}
