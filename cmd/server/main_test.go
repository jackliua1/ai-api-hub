package main

import (
	"context"
	"testing"

	"ai-api-hub/internal/config"
	"ai-api-hub/internal/scheduler"
)

func TestBuildEngineRegistersAdminQueryAndStatsRoutes(t *testing.T) {
	previousStartScheduler := startScheduler
	startScheduler = func(context.Context, scheduler.Deps) {}
	t.Cleanup(func() { startScheduler = previousStartScheduler })

	engine, err := buildEngine(context.Background(), config.Config{
		JWTSecret:  "route-test-jwt-secret",
		EncryptKey: "01234567890123456789012345678901",
	}, nil, nil)
	if err != nil {
		t.Fatalf("buildEngine() error = %v", err)
	}

	routes := make(map[string]struct{}, len(engine.Routes()))
	for _, route := range engine.Routes() {
		routes[route.Method+" "+route.Path] = struct{}{}
	}

	want := []string{
		"GET /api/admin/audit-logs",
		"GET /api/admin/requests",
		"GET /api/admin/stats/overview",
		"GET /api/admin/stats/trend",
		"GET /api/admin/stats/by-model",
		"GET /api/admin/stats/by-user",
		"GET /api/admin/stats/by-channel",
		"GET /api/admin/stats/by-provider",
		"GET /api/admin/stats/by-key",
		"GET /api/admin/stats/export",
		"POST /api/admin/channels/:id/test",
	}
	for _, route := range want {
		if _, ok := routes[route]; !ok {
			t.Errorf("buildEngine() missing route %q", route)
		}
	}
}
