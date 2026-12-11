package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	adminhandler "ai-api-hub/internal/handler/admin"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
	adminsvc "ai-api-hub/internal/service/admin"
)

type configurationRow struct {
	ID       int64              `json:"id"`
	Name     string             `json:"name"`
	Protocol *string            `json:"protocol"`
	Adapter  string             `json:"adapter"`
	Items    []configurationRow `json:"items"`
}

func configurationData(t *testing.T, w *httptest.ResponseRecorder) configurationRow {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var response struct {
		Data configurationRow `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode configuration response: %v", err)
	}
	return response.Data
}

func assertConfigurationProtocol(t *testing.T, row configurationRow, want string) {
	t.Helper()
	if row.Protocol == nil || *row.Protocol != want {
		t.Fatalf("protocol = %v, want JSON string %q", row.Protocol, want)
	}
}

func TestProviderProtocolConfiguration(t *testing.T) {
	h := newHarness(t)
	created := configurationData(t, adminCall(t, h, http.MethodPost, "/api/admin/providers",
		`{"code":"legacy","name":"Legacy Provider"}`))
	assertConfigurationProtocol(t, created, protocol.ChatCompletions)
	if created.Adapter != "openaicompat" {
		t.Fatalf("legacy adapter = %q, want openaicompat", created.Adapter)
	}

	path := "/api/admin/providers/" + strconv.FormatInt(created.ID, 10)
	for _, value := range []string{protocol.AnthropicMessages, protocol.Responses, protocol.ChatCompletions, ""} {
		want := value
		if want == "" {
			want = protocol.ChatCompletions
		}
		body := fmt.Sprintf(`{"name":"Updated Provider","adapter":"openaicompat","protocol":%q}`, value)
		updated := configurationData(t, adminCall(t, h, http.MethodPut, path, body))
		assertConfigurationProtocol(t, updated, want)
		if updated.Adapter != "openaicompat" {
			t.Errorf("updated adapter = %q, want openaicompat", updated.Adapter)
		}
		// An older client updating the name must preserve even a non-default protocol.
		legacyUpdate := configurationData(t, adminCall(t, h, http.MethodPut, path,
			`{"name":"Legacy Update"}`))
		assertConfigurationProtocol(t, legacyUpdate, want)
		if legacyUpdate.Name != "Legacy Update" {
			t.Errorf("updated name = %q, want Legacy Update", legacyUpdate.Name)
		}
		assertConfigurationProtocol(t, configurationData(t, adminCall(t, h, http.MethodGet, path, "")), want)
		listed := configurationData(t, adminCall(t, h, http.MethodGet, "/api/admin/providers", ""))
		if len(listed.Items) != 1 {
			t.Fatalf("listed providers = %d, want 1", len(listed.Items))
		}
		assertConfigurationProtocol(t, listed.Items[0], want)
	}
	// Older clients can omit the field on updates as well as creates.
	assertConfigurationProtocol(t, configurationData(t, adminCall(t, h, http.MethodPut, path,
		`{"name":"Legacy Update"}`)), protocol.ChatCompletions)

	for _, value := range []string{protocol.ChatCompletions, protocol.AnthropicMessages, protocol.Responses} {
		body := fmt.Sprintf(`{"code":%q,"name":%q,"protocol":%q}`, value, value, value)
		assertConfigurationProtocol(t, configurationData(t, adminCall(t, h, http.MethodPost, "/api/admin/providers", body)), value)
	}
}

func TestChannelProtocolConfiguration(t *testing.T) {
	h := newHarness(t)
	p := configurationData(t, adminCall(t, h, http.MethodPost, "/api/admin/providers",
		`{"code":"protocol-provider","name":"Provider","protocol":"anthropic_messages"}`))
	createBody := fmt.Sprintf(`{"name":"Legacy Channel","provider_id":%d,"base_url":"http://127.0.0.1/v1","api_key":"test-only-key"}`, p.ID)
	created := configurationData(t, adminCall(t, h, http.MethodPost, "/api/admin/channels", createBody))
	assertConfigurationProtocol(t, created, "")
	path := "/api/admin/channels/" + strconv.FormatInt(created.ID, 10)

	for _, value := range []string{protocol.Responses, protocol.ChatCompletions, protocol.AnthropicMessages, ""} {
		body := fmt.Sprintf(`{"name":"Updated Channel","base_url":"http://127.0.0.1/v1","protocol":%q}`, value)
		w := adminCall(t, h, http.MethodPut, path, body)
		assertConfigurationProtocol(t, configurationData(t, w), value)
		if strings.Contains(w.Body.String(), "test-only-key") || strings.Contains(w.Body.String(), "sealed:") {
			t.Fatalf("channel response contains key material: %s", w.Body.String())
		}
		legacyUpdate := configurationData(t, adminCall(t, h, http.MethodPut, path,
			`{"name":"Legacy Update","base_url":"http://127.0.0.1/v1"}`))
		assertConfigurationProtocol(t, legacyUpdate, value)
		if legacyUpdate.Name != "Legacy Update" {
			t.Errorf("updated name = %q, want Legacy Update", legacyUpdate.Name)
		}
		assertConfigurationProtocol(t, configurationData(t, adminCall(t, h, http.MethodGet, path, "")), value)
		listed := configurationData(t, adminCall(t, h, http.MethodGet, "/api/admin/channels", ""))
		if len(listed.Items) != 1 {
			t.Fatalf("listed channels = %d, want 1", len(listed.Items))
		}
		assertConfigurationProtocol(t, listed.Items[0], value)
		resolved, err := repo.NewChannelRepository(h.pool).ProtocolFor(context.Background(), created.ID)
		wantResolved := value
		if wantResolved == "" {
			wantResolved = protocol.AnthropicMessages
		}
		if err != nil || resolved != wantResolved {
			t.Errorf("resolved protocol = %q, error = %v, want %q", resolved, err, wantResolved)
		}
	}
	assertConfigurationProtocol(t, configurationData(t, adminCall(t, h, http.MethodPut, path,
		`{"name":"Legacy Update","base_url":"http://127.0.0.1/v1"}`)), "")
	var sealed string
	if err := h.pool.QueryRow(context.Background(), `SELECT api_key_encrypted FROM channels WHERE id = $1`, created.ID).Scan(&sealed); err != nil {
		t.Fatalf("read stored key: %v", err)
	}
	if sealed != "sealed:test-only-key" {
		t.Errorf("stored key changed during protocol updates: %q", sealed)
	}

	for _, value := range []string{protocol.ChatCompletions, protocol.AnthropicMessages, protocol.Responses} {
		body := fmt.Sprintf(`{"name":%q,"provider_id":%d,"base_url":"http://127.0.0.1/v1","api_key":"test-key","protocol":%q}`, value, p.ID, value)
		assertConfigurationProtocol(t, configurationData(t, adminCall(t, h, http.MethodPost, "/api/admin/channels", body)), value)
	}
}

type protocolProviderRecorder struct {
	stubProviders
	writes int
}

func (r *protocolProviderRecorder) Create(context.Context, repo.CreateProviderInput) (repo.Provider, error) {
	r.writes++
	return repo.Provider{}, nil
}

func (r *protocolProviderRecorder) Update(context.Context, int64, repo.UpdateProviderInput) (repo.Provider, error) {
	r.writes++
	return repo.Provider{}, nil
}

type protocolChannelRecorder struct {
	adminhandler.ChannelService
	writes int
}

func (r *protocolChannelRecorder) Create(context.Context, int64, adminsvc.ChannelInput) (repo.Channel, error) {
	r.writes++
	return repo.Channel{}, nil
}

func (r *protocolChannelRecorder) Update(context.Context, int64, int64, adminsvc.ChannelInput) (repo.Channel, error) {
	r.writes++
	return repo.Channel{}, nil
}

func TestConfigurationRejectsInvalidProtocolsBeforeWriting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	providers := &protocolProviderRecorder{}
	channels := &protocolChannelRecorder{}
	r := gin.New()
	r.POST("/providers", adminhandler.CreateProvider(providers, adminhandler.Auditor{}))
	r.PUT("/providers/:id", adminhandler.UpdateProvider(providers, adminhandler.Auditor{}))
	r.POST("/channels", adminhandler.CreateChannel(channels, adminhandler.Auditor{}))
	r.PUT("/channels/:id", adminhandler.UpdateChannel(channels, adminhandler.Auditor{}))

	for _, value := range []string{`"unknown"`, `"openaicompat"`, `"inherit"`, `"CHAT_COMPLETIONS"`, `" responses "`, `" "`, `123`, `true`, `{}`, `[]`} {
		for _, tc := range []struct {
			method, path, body string
		}{
			{http.MethodPost, "/providers", `{"code":"p","name":"P","protocol":` + value + `}`},
			{http.MethodPut, "/providers/1", `{"name":"P","protocol":` + value + `}`},
			{http.MethodPost, "/channels", `{"name":"C","provider_id":1,"base_url":"http://127.0.0.1","api_key":"test-key","protocol":` + value + `}`},
			{http.MethodPut, "/channels/1", `{"name":"C","base_url":"http://127.0.0.1","protocol":` + value + `}`},
		} {
			t.Run(tc.method+tc.path+value, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":40001`) {
					t.Errorf("status = %d, body = %s, want 400/40001", w.Code, w.Body.String())
				}
			})
		}
	}
	if providers.writes != 0 || channels.writes != 0 {
		t.Errorf("invalid protocols reached storage: provider writes = %d, channel writes = %d", providers.writes, channels.writes)
	}
}
