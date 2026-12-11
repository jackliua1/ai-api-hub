package config_test

import (
	"strings"
	"testing"

	"ai-api-hub/internal/config"
)

// setValidEnv populates every variable config.Load reads with a valid value.
// Optional variables are set to "" so results do not depend on the host
// environment.
func setValidEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://app:secret@postgres:5432/ai_api_hub?sslmode=disable")
	t.Setenv("REDIS_ADDR", "redis:6379")
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("ENCRYPT_KEY", "test-encrypt-key")
	t.Setenv("PORT", "")
	t.Setenv("ADMIN_USERNAME", "")
	t.Setenv("ADMIN_PASSWORD", "")
}

func TestLoadFailsWhenRequiredVarMissing(t *testing.T) {
	tests := []struct {
		name  string
		unset string
	}{
		{"missing DATABASE_URL", "DATABASE_URL"},
		{"missing JWT_SECRET", "JWT_SECRET"},
		{"missing REDIS_ADDR", "REDIS_ADDR"},
		{"missing ENCRYPT_KEY", "ENCRYPT_KEY"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv(tt.unset, "")

			cfg, err := config.Load()
			if err == nil {
				t.Fatalf("Load() with empty %s = %+v, nil error; want error", tt.unset, cfg)
			}
			if !strings.Contains(err.Error(), tt.unset) {
				t.Errorf("Load() error = %q, want it to mention %s", err, tt.unset)
			}
		})
	}
}

func TestLoadFailsWhenJWTSecretTooShort(t *testing.T) {
	setValidEnv(t)
	t.Setenv("JWT_SECRET", "short-secret")

	if _, err := config.Load(); err == nil {
		t.Fatal("Load() with a 12-byte JWT_SECRET = nil error; want error")
	}
}

func TestLoadValidEnvironmentUsesDefaultPort(t *testing.T) {
	setValidEnv(t)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Port != "8080" {
		t.Errorf("Port = %q, want default %q", cfg.Port, "8080")
	}
	if want := "postgres://app:secret@postgres:5432/ai_api_hub?sslmode=disable"; cfg.DatabaseURL != want {
		t.Errorf("DatabaseURL = %q, want %q", cfg.DatabaseURL, want)
	}
	if cfg.RedisAddr != "redis:6379" {
		t.Errorf("RedisAddr = %q, want %q", cfg.RedisAddr, "redis:6379")
	}
	if want := "0123456789abcdef0123456789abcdef0123456789abcdef"; cfg.JWTSecret != want {
		t.Errorf("JWTSecret = %q, want %q", cfg.JWTSecret, want)
	}
	if cfg.EncryptKey != "test-encrypt-key" {
		t.Errorf("EncryptKey = %q, want %q", cfg.EncryptKey, "test-encrypt-key")
	}
	if cfg.AdminUsername != "" || cfg.AdminPassword != "" {
		t.Errorf("AdminUsername/AdminPassword = %q/%q, want empty when unset", cfg.AdminUsername, cfg.AdminPassword)
	}
}

func TestLoadExplicitPortOverridesDefault(t *testing.T) {
	setValidEnv(t)
	t.Setenv("PORT", "9090")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Port != "9090" {
		t.Errorf("Port = %q, want %q", cfg.Port, "9090")
	}
}

func TestLoadReadsAdminSeedCredentials(t *testing.T) {
	setValidEnv(t)
	t.Setenv("ADMIN_USERNAME", "root")
	t.Setenv("ADMIN_PASSWORD", "change-me")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.AdminUsername != "root" {
		t.Errorf("AdminUsername = %q, want %q", cfg.AdminUsername, "root")
	}
	if cfg.AdminPassword != "change-me" {
		t.Errorf("AdminPassword = %q, want %q", cfg.AdminPassword, "change-me")
	}
}
