package crypto_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"

	"ai-api-hub/internal/crypto"
)

// testKey is a fixed 32-byte key (base64 of 0x00..0x1f) so failures are
// reproducible; randomness of the nonce is asserted separately.
var testKey = mustKey32()

func mustKey32() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(i)
	}
	return k
}

func TestSealOpenRoundTrip(t *testing.T) {
	for _, plaintext := range []string{
		"sk-upstream-key-123",
		"", // empty is a valid sealed value
		strings.Repeat("中文密钥内容", 100),        // multi-byte, longer than one block
		"\x00\x01\xfe\xff binary-ish \n\r\t", // control bytes survive
	} {
		sealed, err := crypto.Seal(testKey, plaintext)
		if err != nil {
			t.Fatalf("Seal(%q): %v", plaintext, err)
		}
		opened, err := crypto.Open(testKey, sealed)
		if err != nil {
			t.Fatalf("Open after Seal(%q): %v", plaintext, err)
		}
		if opened != plaintext {
			t.Errorf("roundtrip = %q, want %q", opened, plaintext)
		}
	}
}

func TestSealIsRandomized(t *testing.T) {
	a, err := crypto.Seal(testKey, "same-plaintext")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	b, err := crypto.Seal(testKey, "same-plaintext")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if a == b {
		t.Error("two Seal calls returned identical ciphertext; nonce must be random per call")
	}
}

func TestOpenRejectsTamperedCiphertext(t *testing.T) {
	sealed, err := crypto.Seal(testKey, "sk-upstream-key-123")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	raw, _ := base64.StdEncoding.DecodeString(sealed)

	// Flip one bit in the middle of the ciphertext body (not the nonce).
	raw[len(raw)/2] ^= 0x01
	tampered := base64.StdEncoding.EncodeToString(raw)

	if opened, err := crypto.Open(testKey, tampered); err == nil {
		t.Errorf("Open on tampered ciphertext = %q, want error", opened)
	}
}

func TestOpenRejectsWrongKey(t *testing.T) {
	sealed, err := crypto.Seal(testKey, "sk-upstream-key-123")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	other := make([]byte, 32)
	if _, err := rand.Read(other); err != nil {
		t.Fatalf("rand: %v", err)
	}
	if opened, err := crypto.Open(other, sealed); err == nil {
		t.Errorf("Open with the wrong key = %q, want error", opened)
	}
}

func TestOpenRejectsGarbage(t *testing.T) {
	for _, name := range []string{"not base64 at all!!", "", "YWJj"} { // "YWJj" = "abc", too short for nonce+tag
		if opened, err := crypto.Open(testKey, name); err == nil {
			t.Errorf("Open(%q) = %q, want error", name, opened)
		}
	}
}

func TestSealRejectsShortKeys(t *testing.T) {
	for _, size := range []int{0, 16, 24, 31} {
		if sealed, err := crypto.Seal(make([]byte, size), "x"); err == nil {
			t.Errorf("Seal with %d-byte key = %q, want error", size, sealed)
		}
	}
	// 33 bytes is also wrong: AES-256 is exactly 32.
	if sealed, err := crypto.Seal(make([]byte, 33), "x"); err == nil {
		t.Errorf("Seal with 33-byte key = %q, want error", sealed)
	}
}

func TestKeyFromString(t *testing.T) {
	// base64 of 32 bytes (the ENCRYPT_KEY= style produced by `openssl rand -base64 32`).
	b64 := base64.StdEncoding.EncodeToString(testKey)
	got, err := crypto.KeyFromString(b64)
	if err != nil {
		t.Fatalf("KeyFromString(base64): %v", err)
	}
	if !bytes.Equal(got, testKey) {
		t.Error("base64 key did not decode to the original bytes")
	}

	// Raw 32 bytes also accepted (hex/base64-less deployments).
	got, err = crypto.KeyFromString(string(testKey))
	if err != nil {
		t.Fatalf("KeyFromString(raw): %v", err)
	}
	if !bytes.Equal(got, testKey) {
		t.Error("raw key did not round-trip")
	}

	// Anything else is a configuration error, rejected loudly.
	if _, err := crypto.KeyFromString("short"); err == nil {
		t.Error("KeyFromString accepted a too-short key")
	}
	if _, err := crypto.KeyFromString(base64.StdEncoding.EncodeToString(make([]byte, 16))); err == nil {
		t.Error("KeyFromString accepted a 16-byte key")
	}
}
