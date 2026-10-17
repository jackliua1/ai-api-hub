package storage

import "os"

// mkdirAll and writeFile are split out so tests can assert against a temp
// root without duplicating the path logic.
func mkdirAll(dir string) error { return os.MkdirAll(dir, 0o755) }

func writeFile(path string, data []byte) error { return os.WriteFile(path, data, 0o644) }
