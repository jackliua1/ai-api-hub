// Package crypto seals and opens the upstream channel API keys at rest
// (design section 6): AES-256-GCM under the ENCRYPT_KEY master key. Ciphertext
// is base64(nonce ‖ ciphertext ‖ tag); the plaintext key exists only
// decrypted in gateway memory at request time.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
)

// keyLen is the AES-256 key size. There is no other supported size.
const keyLen = 32

// nonceLen is the GCM standard nonce size (96 bits).
const nonceLen = 12

// Seal encrypts plaintext under key and returns base64(nonce‖ciphertext‖tag).
// The nonce is fresh and random per call, so encrypting the same key twice
// never reuses (key, nonce) — the property GCM's confidentiality rests on.
func Seal(key []byte, plaintext string) (string, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, nonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("crypto: read nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Open decrypts a value produced by Seal. Tampered ciphertext, a wrong key,
// or malformed input are authentication failures — GCM rejects them before
// any plaintext is released, so the error here is always "reject the value",
// never "partial plaintext".
func Open(key []byte, sealed string) (string, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", fmt.Errorf("crypto: decode sealed key: %w", err)
	}
	if len(raw) < nonceLen+gcm.Overhead() {
		return "", errors.New("crypto: sealed key too short")
	}
	plaintext, err := gcm.Open(nil, raw[:nonceLen], raw[nonceLen:], nil)
	if err != nil {
		return "", fmt.Errorf("crypto: open sealed key: %w", err)
	}
	return string(plaintext), nil
}

// KeyFromString decodes the ENCRYPT_KEY configuration value: base64 of 32
// bytes (the `openssl rand -base64 32` shape) or a raw 32-byte string. Any
// other input is a configuration error — the service must refuse to boot
// rather than guess at a master key.
func KeyFromString(s string) ([]byte, error) {
	if len(s) == keyLen {
		return []byte(s), nil
	}
	decoded, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("crypto: ENCRYPT_KEY is neither 32 raw bytes nor base64: %w", err)
	}
	if len(decoded) != keyLen {
		return nil, fmt.Errorf("crypto: ENCRYPT_KEY decodes to %d bytes, want %d", len(decoded), keyLen)
	}
	return decoded, nil
}

// newGCM builds the AES-256-GCM instance, rejecting any key that is not
// exactly 32 bytes before aes.New can widen it.
func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != keyLen {
		return nil, fmt.Errorf("crypto: key is %d bytes, want %d", len(key), keyLen)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: gcm: %w", err)
	}
	return gcm, nil
}
