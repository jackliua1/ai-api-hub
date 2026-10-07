package auth

import (
	"ai-api-hub/internal/passhash"
)

// Password handling for registration and login.
//
// The argon2id parameters (design section 6: memory 64 MB, threads 4, time 3)
// are implemented once in internal/passhash — the same package `cmd/migrate
// --seed-admin` hashes with — so Task 2 seeds and Task 4 registrations always
// verify through identical code. This file only adds the guards that keep the
// auth service from ever hashing or matching an empty credential.

// hashPassword returns the PHC-formatted argon2id hash stored in
// users.password_hash.
func hashPassword(password string) (string, error) {
	if password == "" {
		return "", passhash.ErrEmptyPassword
	}
	return passhash.Hash(password)
}

// passwordMatches reports whether password matches the stored hash. An empty
// stored hash or password is a definite mismatch, never a match.
func passwordMatches(storedHash, password string) bool {
	if storedHash == "" || password == "" {
		return false
	}
	return passhash.Verify(storedHash, password)
}
