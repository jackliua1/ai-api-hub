package passhash_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"ai-api-hub/internal/passhash"
)

// TestHashUsesDesignSection6Parameters pins the PHC string layout that the
// Task 2 seed writes (`--seed-admin`) and that the Task 4 auth service must
// verify: `$argon2id$v=19$m=65536,t=3,p=4$<salt>$<digest>` (design section 6:
// memory 64 MB, threads 4, time 3).
func TestHashUsesDesignSection6Parameters(t *testing.T) {
	hash, err := passhash.Hash("correct horse battery staple")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	const prefix = "$argon2id$v=19$m=65536,t=3,p=4$"
	if !strings.HasPrefix(hash, prefix) {
		t.Errorf("Hash = %q, want prefix %q", hash, prefix)
	}

	parts := strings.Split(strings.TrimPrefix(hash, prefix), "$")
	if len(parts) != 2 {
		t.Fatalf("Hash = %q, want <salt>$<digest> after the parameter block", hash)
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[0])
	if err != nil {
		t.Errorf("salt is not raw standard base64: %v", err)
	}
	if len(salt) != 16 {
		t.Errorf("salt length = %d, want 16 bytes", len(salt))
	}
	digest, err := base64.RawStdEncoding.DecodeString(parts[1])
	if err != nil {
		t.Errorf("digest is not raw standard base64: %v", err)
	}
	if len(digest) != 32 {
		t.Errorf("digest length = %d, want 32 bytes", len(digest))
	}
}

// TestHashUsesFreshSalt proves two hashes of the same password differ, so a
// stolen hash cannot be replayed against another account.
func TestHashUsesFreshSalt(t *testing.T) {
	a, err := passhash.Hash("same-password")
	if err != nil {
		t.Fatalf("Hash(a): %v", err)
	}
	b, err := passhash.Hash("same-password")
	if err != nil {
		t.Fatalf("Hash(b): %v", err)
	}
	if a == b {
		t.Errorf("two hashes of one password are identical: %q", a)
	}
}

func TestVerify(t *testing.T) {
	hash, err := passhash.Hash("s3cret-passphrase")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}

	tests := []struct {
		name             string
		stored, password string
		want             bool
	}{
		{"correct password", hash, "s3cret-passphrase", true},
		{"wrong password", hash, "S3cret-passphrase", false},
		{"empty password", hash, "", false},
		{"empty hash", "", "s3cret-passphrase", false},
		{"garbage hash", "$argon2id$v=19$m=65536,t=3,p=4$not-base64!$", "s3cret-passphrase", false},
		{"truncated hash", "$argon2id$v=19$m=65536,t=3,p=4$AAAA", "s3cret-passphrase", false},
		{"other algorithm", "$argon2i$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "s3cret-passphrase", false},
		{"absurd parameters", "$argon2id$v=19$m=999999999,t=1,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "s3cret-passphrase", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := passhash.Verify(tt.stored, tt.password); got != tt.want {
				t.Errorf("Verify() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestVerifyRejectsTamperedDigest proves the comparison covers the derived
// key: flipping one base64 character must fail verification.
func TestVerifyRejectsTamperedDigest(t *testing.T) {
	hash, err := passhash.Hash("s3cret-passphrase")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 6 {
		t.Fatalf("Hash = %q, want 6 empty/field parts", hash)
	}
	digest := []byte(parts[5])
	if digest[0] == 'A' {
		digest[0] = 'B'
	} else {
		digest[0] = 'A'
	}
	parts[5] = string(digest)
	if passhash.Verify(strings.Join(parts, "$"), "s3cret-passphrase") {
		t.Error("Verify accepted a tampered digest")
	}
}
