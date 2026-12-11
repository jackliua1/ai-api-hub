package storage

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// ErrInvalidProof reports an unsafe path or a file that is not a proof image.
var ErrInvalidProof = errors.New("storage: invalid proof")

// ReadProof reads only relative proof paths produced by SaveProof. It rejects
// links, directories, oversized files and content that does not match the image
// extension. The bounded read finishes before the handler writes any response.
func ReadProof(root, rel string) ([]byte, string, error) {
	if !fs.ValidPath(rel) || !strings.HasPrefix(rel, "proofs/") ||
		strings.ContainsAny(rel, "\\:\x00") || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return nil, "", fmt.Errorf("%w: non-local proof path", ErrInvalidProof)
	}
	ext := strings.ToLower(filepath.Ext(rel))
	if !allowedExts[ext] {
		return nil, "", fmt.Errorf("%w: unsupported extension", ErrInvalidProof)
	}

	rootPath, err := filepath.Abs(root)
	if err != nil {
		return nil, "", fmt.Errorf("storage: resolve upload root: %w", err)
	}
	rootInfo, err := os.Lstat(rootPath)
	if err != nil {
		return nil, "", fmt.Errorf("storage: stat upload root: %w", err)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, "", fmt.Errorf("%w: upload root is not a regular directory", ErrInvalidProof)
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		return nil, "", fmt.Errorf("storage: resolve upload root: %w", err)
	}

	path := rootPath
	var info os.FileInfo
	for _, part := range strings.Split(rel, "/") {
		path = filepath.Join(path, part)
		info, err = os.Lstat(path)
		if err != nil {
			return nil, "", fmt.Errorf("storage: stat proof: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, "", fmt.Errorf("%w: symbolic links are not allowed", ErrInvalidProof)
		}
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > MaxProofBytes {
		return nil, "", fmt.Errorf("%w: invalid image file or size", ErrInvalidProof)
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, "", fmt.Errorf("storage: resolve proof: %w", err)
	}
	inside, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || !filepath.IsLocal(inside) {
		return nil, "", fmt.Errorf("%w: proof escapes upload root", ErrInvalidProof)
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, "", fmt.Errorf("storage: open proof: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, "", fmt.Errorf("storage: stat opened proof: %w", err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, "", fmt.Errorf("%w: proof changed while opening", ErrInvalidProof)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxProofBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("storage: read proof: %w", err)
	}
	if len(data) == 0 || len(data) > MaxProofBytes {
		return nil, "", fmt.Errorf("%w: invalid image size", ErrInvalidProof)
	}

	contentType := http.DetectContentType(data)
	if !proofContentMatches(ext, data) {
		return nil, "", fmt.Errorf("%w: image type does not match extension", ErrInvalidProof)
	}
	return data, contentType, nil
}

// proofContentMatches keeps upload-time and read-time MIME validation aligned.
func proofContentMatches(ext string, data []byte) bool {
	contentType := http.DetectContentType(data)
	wantType := "image/" + strings.TrimPrefix(ext, ".")
	if ext == ".jpg" || ext == ".jpeg" {
		wantType = "image/jpeg"
	}
	return contentType == wantType
}
