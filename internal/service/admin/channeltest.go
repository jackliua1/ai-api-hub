// channeltest.go: the channel connectivity probe of design section 5.3 —
// one real 1-token request through the channel's adapter and decrypted key;
// 测试调用不写 usage_logs、不产生流水、不喂熔断 (成本由平台承担).
package admin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/crypto"
	"ai-api-hub/internal/gateway"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/provider"
	"ai-api-hub/internal/repo"
)

// ChannelTestResult is the probe outcome (success/failure + latency only).
type ChannelTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// ChannelTester runs the connectivity probe.
type ChannelTester struct {
	channels *repo.ChannelRepository
	proxy    *gateway.Proxy
	decrypt  gateway.Decrypt
}

// NewChannelTester wires the probe over the shared proxy and master key.
func NewChannelTester(pool *pgxpool.Pool, masterKey []byte) *ChannelTester {
	return &ChannelTester{
		channels: repo.NewChannelRepository(pool),
		proxy:    gateway.NewProxy(),
		decrypt: func(sealed string) (string, error) {
			return crypto.Open(masterKey, sealed)
		},
	}
}

// Test sends a 1-token chat request through the channel; any failure (build,
// dial, non-2xx) is a reported error — never a breaker input, never a log.
func (t *ChannelTester) Test(ctx context.Context, channelID int64) (ChannelTestResult, error) {
	channel, err := t.channels.GetByID(ctx, channelID)
	if err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return ChannelTestResult{}, apperr.New(apperr.CodeNotFound).WithCause(err)
		}
		return ChannelTestResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	key, err := t.decrypt(channel.APIKeyEncrypted)
	if err != nil {
		return ChannelTestResult{OK: false, Error: "渠道密钥解密失败（ENCRYPT_KEY 不匹配？）"},
			apperr.New(apperr.CodeInternal).WithCause(err)
	}

	adapterName, err := t.channels.AdapterFor(ctx, channelID)
	if err != nil {
		return ChannelTestResult{OK: false, Error: "渠道未挂接供应商或供应商不存在"}, nil
	}
	adapter, err := provider.Get(adapterName)
	if err != nil {
		return ChannelTestResult{OK: false, Error: err.Error()}, nil
	}
	resolvedProtocol, err := t.channels.ProtocolFor(ctx, channelID)
	if err != nil {
		return ChannelTestResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	body := []byte(`{"model":"probe","max_tokens":1,"messages":[{"role":"user","content":"ping"}]}`)
	req, err := adapter.BuildRequest(ctx, &provider.UpstreamRequest{
		Model: "probe", Body: body, Protocol: protocol.ChatCompletions,
	}, &provider.Channel{
		BaseURL: channel.BaseURL, APIKey: key, Protocol: resolvedProtocol,
		TimeoutMs: channel.TimeoutMs, ExtraHeaders: channel.ExtraHeaders,
	})
	if err != nil {
		return ChannelTestResult{OK: false, Error: "构建上游请求失败: " + err.Error()}, nil
	}

	start := time.Now()
	resp, err := t.proxy.Client().Do(req)
	if err != nil {
		return ChannelTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}, nil
	}
	defer resp.Body.Close()
	latency := time.Since(start).Milliseconds()

	if resp.StatusCode >= 400 {
		return ChannelTestResult{OK: false, LatencyMs: latency,
			Error: fmt.Sprintf("上游返回 %d", resp.StatusCode)}, nil
	}
	return ChannelTestResult{OK: true, LatencyMs: latency}, nil
}
