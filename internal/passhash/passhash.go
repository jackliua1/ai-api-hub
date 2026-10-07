// Package passhash is the single argon2id implementation of the platform
// (design section 6: memory 64 MB, threads 4, time 3). The `cmd/migrate
// --seed-admin` path (plan Task 2) hashes with it and the registration/login
// service (plan Task 4) verifies with it, so one set of parameters and one
// PHC format cannot drift apart.
package passhash

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters from design section 6. Exported through the PHC string
// every hash starts with, so stored hashes stay verifiable even if these
// defaults ever change.
const (
	time    uint32 = 3
	memory  uint32 = 64 * 1024 // KiB (64 MB)
	threads uint8  = 4
	keyLen  uint32 = 32
	saltLen        = 16
)

// Bounds for parameters read back out of a stored hash. They exist so a
// corrupted or tampered hash can never make verification allocate an
// unbounded amount of memory (argon2id hashes are attacker-influenced input
// in any database-compromise scenario).
const (
	maxMemoryKiB uint32 = 1 << 20 // 1 GiB
	maxTime             = 16
	maxThreads          = 16
)

// Hash returns a PHC-formatted `$argon2id$v=19$m=65536,t=3,p=4$<salt>$<digest>`
// string with a fresh 16-byte salt, ready for users.password_hash.
func Hash(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("passhash: generate salt: %w", err)
	}
	sum := argon2.IDKey([]byte(password), salt, time, memory, threads, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		memory,
		time,
		threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(sum),
	), nil
}

// Verify reports whether password matches the stored PHC hash using a
// constant-time comparison. Malformed, foreign-algorithm, or out-of-bounds
// hashes return false instead of erroring, so a bad row can never become an
// authentication bypass or a memory bomb.
func Verify(stored, password string) bool {
	if stored == "" || password == "" {
		return false
	}

	parts := strings.Split(stored, "$")
	// "", algorithm, version, parameters, salt, digest
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false
	}
	if parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return false
	}

	var mem, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &t, &p); err != nil {
		return false
	}
	if mem < 8*uint32(p) || mem > maxMemoryKiB || t == 0 || t > maxTime || p == 0 || p > maxThreads {
		return false
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false
	}

	got := argon2.IDKey([]byte(password), salt, t, mem, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// ErrEmptyPassword documents the package-level policy: hashing an empty
// password is never useful and callers must validate their input first.
var ErrEmptyPassword = errors.New("passhash: empty password")
