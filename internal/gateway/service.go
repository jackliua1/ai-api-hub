// service.go: the /v1 request pipeline of design sections 3.1 and 3.4, in
// the mandated order:
//
//	解析 body → 鉴权 → 限速/并发 → 倍率 → 路由 → 预检+冻结 → 转发
//	→ 非流式先结算后交付 / 流式 [DONE] 后结算 → 释放冻结
//
// The service writes the OpenAI-domain response itself (it owns the stream),
// so the error surface is an injected writer instead of gin — the HTTP
// handler stays a thin adapter.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/webhook"
)

// MaxBodyBytes caps /v1 bodies (nginx allows 10m; be no stricter than the
// edge but no looser either).
const MaxBodyBytes = 10 << 20

// Inbound is the transport-independent view of one /v1 request.
type Inbound struct {
	BearerKey string
	ClientIP  string
	RequestID string
	Protocol  string // empty preserves the Chat Completions entry point
	Body      []byte
}

// ErrorWriter renders a business failure in the OpenAI envelope; the handler
// binds it to httpx.OpenAIError.
type ErrorWriter func(status int, err error)

// AlertRecorder raises operational alerts (design 4.13); *repo.AlertRepository
// is the production implementation.
type AlertRecorder interface {
	UpsertOpen(ctx context.Context, sourceType string, sourceID int64, level, message string) error
}

// Service is the assembled /v1 pipeline.
type Service struct {
	authn     *KeyAuthn
	limiter   *Limiter
	routes    *RouteSelector
	picker    *Picker
	forwarder *Forwarder
	rules     *billing.RuleCache
	freezer   *billing.Freezer
	settler   *billing.Settler
	daily     *billing.DailySpendRecorder
	alerts    AlertRecorder
	push      *webhook.AlertPusher // nil-safe: mirrors alerts to ALERT_WEBHOOK_URL

	// now is injectable for deterministic multiplier behavior.
	now func() time.Time
}

// NewService wires the pipeline. freezer/settler/authn/… are all required
// for chat; alerts may be nil (recording degrades to logs).
func NewService(authn *KeyAuthn, limiter *Limiter, routes *RouteSelector, picker *Picker,
	forwarder *Forwarder, rules *billing.RuleCache, freezer *billing.Freezer,
	settler *billing.Settler, alerts AlertRecorder) *Service {
	return &Service{
		authn: authn, limiter: limiter, routes: routes, picker: picker,
		forwarder: forwarder, rules: rules, freezer: freezer,
		settler: settler, daily: billing.NewDailySpendRecorder(freezer.Client()),
		alerts: alerts, now: time.Now,
	}
}

// WithAlertPusher attaches the design-4.13 webhook mirror (chainable, same
// shape as KeyAuthn.WithArrearsSwitch). The pusher type lives in
// internal/webhook so gateway and scheduler share one instance built in
// main; nil (every test assembly that skips it) keeps alerts row-only.
func (s *Service) WithAlertPusher(p *webhook.AlertPusher) *Service {
	s.push = p
	return s
}

// ChatCompletion runs the common pipeline for all three /v1 protocols.
// It never returns an error: every outcome is written to out or through
// writeError (once the stream is partially delivered no envelope is possible
// anymore — only settlement remains).
func (s *Service) ChatCompletion(ctx context.Context, out http.ResponseWriter, writeError ErrorWriter, in Inbound) {
	fail := func(err error) {
		e := apperr.From(err)
		if e.HTTPStatus >= 429 {
			setRetryAfter(out, 60)
		}
		writeError(e.HTTPStatus, e)
	}

	// 1. Parse the request body (design 3.1 point 1).
	if len(in.Body) == 0 || len(in.Body) > MaxBodyBytes {
		fail(apperr.New(apperr.CodeMissingParam).WithOpenAICode("invalid_request").
			WithCause(fmt.Errorf("body size %d", len(in.Body))))
		return
	}
	parsed, err := parseRequest(in.Body, in.Protocol)
	if err != nil {
		e := apperr.New(apperr.CodeMissingParam).WithOpenAICode("invalid_request")
		var unsupported *protocol.UnsupportedError
		if errors.As(err, &unsupported) {
			e = e.WithOpenAICode("unsupported_protocol_feature").WithMessage("当前入口不支持此请求的协议特性")
		}
		fail(e.WithCause(fmt.Errorf("decode request body: %w", err)))
		return
	}

	// 2. The key authentication chain (design 3.1 point 2).
	key, err := s.authn.Authenticate(ctx, in.BearerKey, in.ClientIP, parsed.Model)
	if err != nil {
		fail(err)
		return
	}

	// 3a. RPM (429 rate_limit_exceeded with Retry-After).
	ok, retryAfter, err := s.limiter.AllowKey(ctx, key)
	if err != nil {
		fail(err)
		return
	}
	if !ok {
		setRetryAfter(out, retryAfter)
		fail(apperr.New(apperr.CodeRateLimited).WithCause(fmt.Errorf("key %d over its RPM limit", key.KeyID)))
		return
	}

	// 3b. Concurrency, released on every path out of this function.
	release, ok, err := s.limiter.AcquireConcurrency(ctx, key)
	if err != nil {
		fail(err)
		return
	}
	if !ok {
		setRetryAfter(out, 1)
		fail(apperr.New(apperr.CodeRateLimited).WithCause(fmt.Errorf("key %d over its concurrency limit", key.KeyID)))
		return
	}
	defer release()

	// 4. Time-window multiplier at arrival (design 3.4: 请求到达时点).
	rules, err := s.rules.ActiveRules(ctx)
	if err != nil {
		fail(apperr.New(apperr.CodeInternal).WithCause(err))
		return
	}
	hit := billing.HitMultiplier(s.now(), rules)

	// 5. Routing (design 3.2 steps 0-1; 404 handled inside Plan).
	plan, err := s.routes.Plan(ctx, parsed.Model)
	if err != nil {
		fail(err)
		return
	}
	if len(plan.Candidates) == 0 {
		fail(apperr.New(apperr.CodeNoAvailableChannel).
			WithCause(fmt.Errorf("model %q has no eligible channel", parsed.Model)))
		return
	}
	// Check each distinct upstream protocol before freezing funds. Unsupported
	// request semantics do not consume a retry or a channel's rate allowance.
	compatible := make([]repo.ChannelCandidate, 0, len(plan.Candidates))
	checked := map[string]error{}
	var conversionErr error
	for _, candidate := range plan.Candidates {
		target := protocol.Normalize(candidate.Protocol)
		err, seen := checked[target]
		if !seen {
			_, err = protocol.ConvertRequest(parsed.raw, parsed.Protocol, target)
			checked[target] = err
		}
		if err != nil {
			conversionErr = err
			continue
		}
		compatible = append(compatible, candidate)
	}
	if len(compatible) == 0 {
		fail(apperr.New(apperr.CodeMissingParam).
			WithMessage("当前模型的上游协议无法转换此请求，请移除不兼容的协议特性").
			WithOpenAICode("unsupported_protocol_feature").WithCause(conversionErr))
		return
	}
	plan.Candidates = compatible

	// 6. Estimate + precheck + freeze (design 3.1 point 2 / 3.4 step 1).
	promptEst := billing.EstimateTextTokens(parsed.promptText()) + billing.EstimateImageTokens(parsed.imageCount())
	estimate := billing.EstimateCost(promptEst, parsed.maxTokens, plan.Price.InputSale, plan.Price.OutputSale, hit.Multiplier)
	if err := billing.Precheck(ctx, s.freezer, key.UserID, key.KeyID, key.Balance, estimate, key.DailySpendLimit); err != nil {
		fail(err) // 40200 / 42901 already carry the right code
		return
	}
	if err := s.freezer.Freeze(ctx, key.UserID, key.KeyID, estimate); err != nil {
		fail(apperr.New(apperr.CodeInternal).WithCause(err))
		return
	}

	// Shared settlement pieces; channel attribution is filled by whichever
	// attempt actually served the request.
	settle := billing.SettleInput{
		UserID:         key.UserID,
		KeyID:          key.KeyID,
		RequestID:      in.RequestID,
		ClientIP:       in.ClientIP,
		Model:          parsed.Model,
		Stream:         parsed.Stream,
		PromptTokens:   int(promptEst),
		InputSale:      plan.Price.InputSale,
		OutputSale:     plan.Price.OutputSale,
		SaleMultiplier: hit.Multiplier,
		CostMultiplier: hit.CostMultiplier(),
		RuleLabel:      ruleLabelOf(hit.Rule),
		UsageSource:    repo.UsageSourcePrecise,
		Estimate:       estimate, // released by Settler strictly after the commit
	}

	iter := s.picker.Iterate(ctx, plan, nil)
	// lastCandidate tracks the attempt the forwarder is on: the winner of a
	// buffered call is by construction the last handed-out candidate.
	var served repo.ChannelCandidate
	trackingIter := func() (repo.ChannelCandidate, bool) {
		c, ok := iter()
		if ok {
			served = c
		}
		return c, ok
	}

	// 7-9. Forward, capture, settle.
	if !parsed.Stream {
		s.runBuffered(ctx, out, writeError, settle, parsed, promptEst, trackingIter, &served, estimate)
		return
	}
	s.runStream(ctx, out, writeError, settle, parsed, promptEst, trackingIter, &served, estimate)
}

// runBuffered: forward → settle → deliver (design 3.4 非流式先结算后交付).
func (s *Service) runBuffered(ctx context.Context, out http.ResponseWriter, writeError ErrorWriter,
	settle billing.SettleInput, parsed chatRequest, promptEst int64,
	iter func() (repo.ChannelCandidate, bool), served *repo.ChannelCandidate, estimate float64) {

	var attempts []repo.Attempt
	result, err := s.forwarder.BufferedProtocol(ctx, iter, parsed.raw, parsed.Protocol, func(a repo.Attempt) {
		attempts = append(attempts, a)
	})
	// Settlement and freeze release must survive a client cancellation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err != nil {
		// All channels failed: usage_logs error row, alert, freeze released,
		// no money moved (design 3.2 错误请求的计费口径).
		s.recordFailure(ctx, settle, attempts, estimate, err)
		status := http.StatusBadGateway
		if len(attempts) == 0 {
			status = http.StatusServiceUnavailable // nothing even tried → 503
		}
		writeError(status, apperr.New(apperr.CodeUpstreamError).
			WithCause(fmt.Errorf("all channels failed for %q: %v", settle.Model, err)))
		return
	}

	settle.UpstreamModel = served.UpstreamModel
	settle.ChannelID = served.ChannelID
	settle.ProviderID = served.ProviderID
	settle.InputCost = served.InputCost // 渠道级成本 (design 3.4): the winner's prices
	settle.OutputCost = served.OutputCost
	settle.Attempts = attempts
	if result.Precise {
		settle.PromptTokens = int(result.Usage.PromptTokens)
	}
	settle.CompletionTokens = int(result.Usage.CompletionTokens)
	if !result.Precise {
		// Estimation fallback (design 3.1 point 6): price the received
		// completion text when the vendor stayed silent about usage.
		settle.UsageSource = repo.UsageSourceEstimated
		settle.CompletionTokens = int(billing.EstimateTextTokens(result.Content))
	}
	settle.FinishReason = result.FinishReason

	res, err := s.settler.SettleChat(ctx, settle)
	if err != nil {
		// Infrastructure failure: the response is NOT delivered (先结算后交付
		// protects the money at the cost of this one request).
		writeError(http.StatusInternalServerError, apperr.New(apperr.CodeInternal).WithCause(err))
		return
	}
	s.recordDailySpend(ctx, settle.KeyID, res.Cost)

	switch res.Status {
	case billing.Settled:
		out.Header().Set("Content-Type", "application/json")
		out.WriteHeader(result.StatusCode)
		_, _ = out.Write(result.Body)
	default: // billing.Failed: the deduct lost the race before delivery
		writeError(http.StatusPaymentRequired, apperr.New(apperr.CodeInsufficientBalance).
			WithCause(fmt.Errorf("settlement lost the freeze race: cost %.6f", res.Cost)))
	}
}

// runStream: forward (chunks go out live) → settle after [DONE] (design 3.4:
// 流式在 [DONE] 后完成；中途断开按已收内容估算结算).
func (s *Service) runStream(ctx context.Context, out http.ResponseWriter, writeError ErrorWriter,
	settle billing.SettleInput, parsed chatRequest, promptEst int64,
	iter func() (repo.ChannelCandidate, bool), served *repo.ChannelCandidate, estimate float64) {

	var attempts []repo.Attempt
	result, err := s.forwarder.StreamProtocol(ctx, out, iter, parsed.raw, parsed.Protocol, func(a repo.Attempt) {
		attempts = append(attempts, a)
	})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err != nil && errors.Is(err, ErrNoChannel) {
		// Nothing was delivered: normal failure path.
		s.recordFailure(ctx, settle, attempts, estimate, err)
		writeError(http.StatusBadGateway, apperr.New(apperr.CodeUpstreamError).
			WithCause(fmt.Errorf("all channels failed for %q: %v", settle.Model, err)))
		return
	}

	// Bytes went out (or the client vanished). Settle what arrived.
	settle.UpstreamModel = served.UpstreamModel
	settle.ChannelID = served.ChannelID
	settle.ProviderID = served.ProviderID
	settle.InputCost = served.InputCost // 渠道级成本 (design 3.4): the winner's prices
	settle.OutputCost = served.OutputCost
	settle.Attempts = attempts
	if result.Precise {
		settle.PromptTokens = int(result.Usage.PromptTokens)
		settle.CompletionTokens = int(result.Usage.CompletionTokens)
	} else {
		settle.UsageSource = repo.UsageSourceEstimated
		settle.PromptTokens = int(promptEst)
		settle.CompletionTokens = int(billing.EstimateTextTokens(result.Content))
	}
	settle.FinishReason = result.FinishReason

	res, serr := s.settler.SettleChat(ctx, settle)
	if serr != nil {
		// The data is already delivered; the arrears path inside Settler has
		// the failure row — alert loudly, respond nothing to a gone client.
		s.alert(ctx, "settlement", 0, "critical",
			fmt.Sprintf("stream settlement error uid=%d req=%s: %v", settle.UserID, settle.RequestID, serr))
		return
	}
	s.recordDailySpend(ctx, settle.KeyID, res.Cost)
	if res.Status == billing.Failed {
		s.alert(ctx, "settlement", res.UsageLogID, "warning",
			fmt.Sprintf("stream settlement failed uid=%d req=%s cost=%.6f", settle.UserID, settle.RequestID, res.Cost))
	}
	if errors.Is(err, ErrClientDisconnected) {
		// The broken write already ended the response; nothing more to send.
		return
	}
}

// recordDailySpend records the day's spend counter; a silent miss would
// let heavy keys overshoot their daily limit until the next write succeeds,
// so failures are logged instead of dropped.
func (s *Service) recordDailySpend(ctx context.Context, keyID int64, cost float64) {
	if err := s.daily.Add(ctx, keyID, cost); err != nil {
		slog.Warn("gateway: daily spend record failed", "key_id", keyID, "error", err)
	}
}

// recordFailure writes the all-channels-failed row and releases the freeze
// (design 3.2: 错误请求照记 usage_logs，不产生 transactions；冻结在此分支释放).
func (s *Service) recordFailure(ctx context.Context, settle billing.SettleInput,
	attempts []repo.Attempt, estimate float64, cause error) {

	failure := settle
	failure.Attempts = attempts
	failure.UsageSource = repo.UsageSourcePrecise
	logID, err := s.settler.RecordError(ctx, failure, truncate(cause.Error(), 512))
	if err != nil {
		// The usage row failed too — nothing more we can do but alert.
		s.alert(ctx, "system", 0, "critical", fmt.Sprintf("record failure row error req=%s: %v", settle.RequestID, err))
	}
	if s.freezer != nil && estimate > 0 {
		_ = s.freezer.Release(ctx, settle.UserID, settle.KeyID, estimate)
	}
	s.alert(ctx, "channel", lastChannelID(attempts), "warning",
		fmt.Sprintf("all channels failed req=%s model=%s usage_log=%d: %v", settle.RequestID, settle.Model, logID, cause))
}

// alert records the alert row (nil-safe recorder) and mirrors it to the
// configured webhook after the row landed (design 4.13: 落库后推送, same
// semantics as the scheduler tick). A failed UpsertOpen is logged and skips
// the push — the row is the source of truth; Push itself swallows every
// failure with a WARN, so neither side can fail the /v1 request path.
func (s *Service) alert(ctx context.Context, sourceType string, sourceID int64, level, message string) {
	if s.alerts == nil {
		return
	}
	msg := truncate(message, 512)
	if err := s.alerts.UpsertOpen(ctx, sourceType, sourceID, level, msg); err != nil {
		slog.Warn("gateway: record alert", "source_type", sourceType, "error", err)
		return
	}
	s.push.Push(ctx, level, msg)
}

// lastChannelID: the attribution of a failed call is the last channel that
// was actually tried (usage_logs.channel_id stays NULL when none was).
func lastChannelID(attempts []repo.Attempt) int64 {
	if len(attempts) == 0 {
		return 0
	}
	return attempts[len(attempts)-1].ChannelID
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ruleLabelOf copies the rule label pointer for the snapshot.
func ruleLabelOf(r *billing.PriceRule) *string {
	if r == nil {
		return nil
	}
	label := r.RuleLabel()
	return &label
}

// setRetryAfter writes the header once; a caller-supplied value wins.
func setRetryAfter(w http.ResponseWriter, seconds int) {
	if w.Header().Get("Retry-After") == "" && seconds > 0 {
		w.Header().Set("Retry-After", fmt.Sprint(seconds))
	}
}
