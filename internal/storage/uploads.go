// Package storage saves user uploads (design section 6 上传): transfer
// proof images land in uploads/ under random names and are read through
// the authenticated admin order-proof handler.
package storage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
)

// MaxProofBytes is the design cap (§6: ≤5MB).
const MaxProofBytes = 5 << 20

// allowedExts is the image allow-list; anything else is rejected before a
// byte is read.
var allowedExts = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true}

// ErrUploadRejected reports an upload that violates the caps; the message is
// client-safe.
var ErrUploadRejected = errors.New("storage: upload rejected")

// SaveProof reads one proof image and stores it as
// <root>/proofs/<yyyymm>/<random><ext>, returning the relative path for
// orders.proof_image_url. Reading is capped: an oversized body fails before
// it can fill the disk.
func SaveProof(root string, filename string, r io.Reader) (string, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	if !allowedExts[ext] {
		return "", fmt.Errorf("%w: only jpg/jpeg/png/webp are accepted", ErrUploadRejected)
	}
	buf := make([]byte, MaxProofBytes+1)
	n, err := io.ReadFull(r, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", fmt.Errorf("storage: read upload: %w", err)
	}
	if n > MaxProofBytes {
		return "", fmt.Errorf("%w: file exceeds 5 MiB", ErrUploadRejected)
	}
	if n == 0 || !proofContentMatches(ext, buf[:n]) {
		return "", fmt.Errorf("%w: image content does not match extension", ErrUploadRejected)
	}

	dir := filepath.Join(root, "proofs", time.Now().UTC().Format("200601"))
	if err := mkdirAll(dir); err != nil {
		return "", fmt.Errorf("storage: create upload dir: %w", err)
	}

	name := randomName() + ext
	if err := writeFile(filepath.Join(dir, name), buf[:n]); err != nil {
		return "", fmt.Errorf("storage: write upload: %w", err)
	}
	// Relative, slash-separated for the URL/column regardless of platform.
	rel := "proofs/" + time.Now().UTC().Format("200601") + "/" + name
	return rel, nil
}

// randomName mints a 16-byte hex filename component.
func randomName() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Crypto failure is not recoverable here; fall back to the clock.
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
