package storage_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ai-api-hub/internal/storage"
)

func proofImage(t *testing.T, ext string) []byte {
	t.Helper()
	if ext == ".webp" {
		data, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.White)
	var buf bytes.Buffer
	var err error
	if ext == ".png" {
		err = png.Encode(&buf, img)
	} else {
		err = jpeg.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReadProofAllowedImages(t *testing.T) {
	for _, tt := range []struct {
		ext, contentType string
	}{
		{".png", "image/png"},
		{".jpg", "image/jpeg"},
		{".jpeg", "image/jpeg"},
		{".webp", "image/webp"},
	} {
		t.Run(tt.ext, func(t *testing.T) {
			root := t.TempDir()
			want := proofImage(t, tt.ext)
			rel, err := storage.SaveProof(root, "receipt"+tt.ext, bytes.NewReader(want))
			if err != nil {
				t.Fatal(err)
			}
			got, contentType, err := storage.ReadProof(root, rel)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) || contentType != tt.contentType {
				t.Fatalf("ReadProof = %q, %d bytes; want %q, %d bytes", contentType, len(got), tt.contentType, len(want))
			}
		})
	}
}

func TestReadProofRejectsUnsafePathsAndFiles(t *testing.T) {
	root := t.TempDir()
	pngData := proofImage(t, ".png")
	for path, data := range map[string][]byte{
		"proofs/receipt.png":  pngData,
		"proofs/html.png":     []byte("<!DOCTYPE html><script>alert(1)</script>"),
		"proofs/mismatch.jpg": pngData,
		"proofs/empty.png":    nil,
		"proofs/large.png":    bytes.Repeat([]byte{0}, storage.MaxProofBytes+1),
		"proofs/receipt.svg":  []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>"),
	} {
		writeProofFile(t, root, path, data)
	}
	if err := os.Mkdir(filepath.Join(root, "proofs", "directory.png"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, rel := range []string{
		"", "../outside.png", "proofs/../../outside.png", "proofs/../receipt.png",
		"proofs//receipt.png", "proofs/./receipt.png", "proofs\\receipt.png",
		"/proofs/receipt.png", filepath.Join(root, "proofs", "receipt.png"),
		"C:/proofs/receipt.png", "proofs/receipt.png:secret", "proofs/nul\x00.png",
		"https://example.com/receipt.png", "other/receipt.png",
		"proofs/html.png", "proofs/mismatch.jpg", "proofs/empty.png", "proofs/large.png",
		"proofs/receipt.svg", "proofs/directory.png",
	} {
		t.Run(strings.ReplaceAll(rel, "\x00", "NUL"), func(t *testing.T) {
			data, contentType, err := storage.ReadProof(root, rel)
			if !errors.Is(err, storage.ErrInvalidProof) {
				t.Fatalf("ReadProof(%q) error = %v; want ErrInvalidProof", rel, err)
			}
			if data != nil || contentType != "" {
				t.Fatalf("rejected file returned data or type: %d bytes, %q", len(data), contentType)
			}
		})
	}
}

func TestReadProofMissingFile(t *testing.T) {
	root := t.TempDir()
	if _, _, err := storage.ReadProof(root, "proofs/missing.png"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v; want fs.ErrNotExist", err)
	}
}

func TestReadProofRejectsSymlinks(t *testing.T) {
	for _, kind := range []string{"file", "directory", "root", "internal-file"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			outside := t.TempDir()
			data := proofImage(t, ".png")
			writeProofFile(t, outside, "receipt.png", data)
			writeProofFile(t, root, "proofs/safe.png", data)

			rel := "proofs/receipt.png"
			var target, link string
			switch kind {
			case "file":
				target, link = filepath.Join(outside, "receipt.png"), filepath.Join(root, "proofs", "receipt.png")
			case "internal-file":
				target, link = filepath.Join(root, "proofs", "safe.png"), filepath.Join(root, "proofs", "receipt.png")
			case "directory":
				target, link = outside, filepath.Join(root, "proofs", "linked")
				rel = "proofs/linked/receipt.png"
			case "root":
				target, link = root, filepath.Join(t.TempDir(), "uploads")
				root = link
				rel = "proofs/safe.png"
			}
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symbolic links are unavailable: %v", err)
			}
			if _, _, err := storage.ReadProof(root, rel); !errors.Is(err, storage.ErrInvalidProof) {
				t.Fatalf("error = %v; want ErrInvalidProof for %s symlink", err, kind)
			}
		})
	}
}

func TestSaveProofRejectsFakeImageAndOversize(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":      nil,
		"fake image": []byte("not an image"),
		"oversize":   append(proofImage(t, ".png"), bytes.Repeat([]byte{0}, storage.MaxProofBytes)...),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := storage.SaveProof(t.TempDir(), "receipt.png", bytes.NewReader(data)); !errors.Is(err, storage.ErrUploadRejected) {
				t.Fatalf("SaveProof error = %v, want ErrUploadRejected", err)
			}
		})
	}
}

func writeProofFile(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
