// Package config loads and validates the service configuration from
// 12-factor environment variables (design section 2.1).
package config

import (
	"fmt"
	"os"
	"strings"
)

// DefaultPort is used when PORT is empty or unset.
const DefaultPort = "8080"

// minJWTSecretBytes is the floor for JWT_SECRET: HS256 brute-forcing cost
// scales with key length, and 32 raw bytes matches the guidance for HMAC
// keys. `openssl rand -hex 32` produces 64 hex chars and passes.
const minJWTSecretBytes = 32

// Config holds every environment variable the M1 services read.
type Config struct {
	DatabaseURL   string
	RedisAddr     string
	JWTSecret     string
	EncryptKey    string
	Port          string
	AdminUsername string
	AdminPassword string
}

// Load reads the configuration from the process environment and fails when a
// required variable is missing or blank. PORT defaults to 8080;
// ADMIN_USERNAME/ADMIN_PASSWORD are read here but only required by
// `cmd/migrate --seed-admin` (see ValidateAdminSeed).
func Load() (Config, error) {
	cfg := Config{
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		RedisAddr:     os.Getenv("REDIS_ADDR"),
		JWTSecret:     os.Getenv("JWT_SECRET"),
		EncryptKey:    os.Getenv("ENCRYPT_KEY"),
		Port:          os.Getenv("PORT"),
		AdminUsername: os.Getenv("ADMIN_USERNAME"),
		AdminPassword: os.Getenv("ADMIN_PASSWORD"),
	}

	if strings.TrimSpace(cfg.Port) == "" {
		cfg.Port = DefaultPort
	}

	required := []struct{ name, value string }{
		{"DATABASE_URL", cfg.DatabaseURL},
		{"REDIS_ADDR", cfg.RedisAddr},
		{"JWT_SECRET", cfg.JWTSecret},
		{"ENCRYPT_KEY", cfg.EncryptKey},
	}

	var missing []string
	for _, r := range required {
		if strings.TrimSpace(r.value) == "" {
			missing = append(missing, r.name)
		}
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("config: missing required environment variables: %s", strings.Join(missing, ", "))
	}

	// A short JWT secret makes HS256 brute-forceable; fail fast at boot
	// instead of running with a guessable signing key.
	if len(strings.TrimSpace(cfg.JWTSecret)) < minJWTSecretBytes {
		return Config{}, fmt.Errorf("config: JWT_SECRET must be at least %d bytes (e.g. `openssl rand -hex 32`)", minJWTSecretBytes)
	}

	return cfg, nil
}

// ValidateAdminSeed reports the missing ADMIN_* variables when
// `cmd/migrate --seed-admin` is requested. There is intentionally no default
// password (design section 7).
func (c Config) ValidateAdminSeed() error {
	var missing []string
	if strings.TrimSpace(c.AdminUsername) == "" {
		missing = append(missing, "ADMIN_USERNAME")
	}
	if strings.TrimSpace(c.AdminPassword) == "" {
		missing = append(missing, "ADMIN_PASSWORD")
	}
	if len(missing) > 0 {
		return fmt.Errorf("config: --seed-admin requires environment variables: %s", strings.Join(missing, ", "))
	}
	return nil
}
