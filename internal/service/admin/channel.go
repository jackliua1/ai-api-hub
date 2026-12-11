// Package admin holds the admin-side services: the channel lifecycle wraps
// the repository with the AES sealing of design section 6 (the plaintext key
// exists only inside Create/Update), the breaker reset of channel enable,
// and the audit trail of design section 4.10.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
)

// BreakerReset clears a channel's breaker state (design 5.3: enable 手动解除
// auto_disabled 并关闭熔断); *gateway.Breaker implements it via RecordSuccess.
type BreakerReset interface {
	RecordSuccess(ctx context.Context, channelID int64)
}

// SealKey is the AES-256-GCM sealing function; crypto.Seal bound to the
// master key in production.
type SealKey func(plaintext string) (string, error)

// ChannelInput is the create/update payload; APIKey is write-only plaintext.
type ChannelInput struct {
	Name         string
	ProviderID   int64
	Protocol     string // empty inherits the provider's default
	BaseURL      string
	APIKey       string // plaintext; empty on update = keep the stored key
	Weight       int
	Priority     int
	TimeoutMs    int
	RateLimitRPM *int
	ExtraHeaders map[string]string
	Status       string
}

// normalize applies the design 4.4 column defaults to zero values, so an
// omitted field lands on the documented default instead of a CHECK
// violation (weight/priority 100, timeout 30s).
func (in ChannelInput) normalize() ChannelInput {
	if in.Weight <= 0 {
		in.Weight = 100
	}
	if in.Priority <= 0 {
		in.Priority = 100
	}
	if in.TimeoutMs <= 0 {
		in.TimeoutMs = 30000
	}
	return in
}

// ChannelService executes the admin channel lifecycle.
type ChannelService struct {
	channels  *repo.ChannelRepository
	providers *repo.ProviderRepository
	audit     *repo.AuditRepository
	breaker   BreakerReset
	seal      SealKey
}

// NewChannelService wires the service. seal must not be nil (a channel
// without an encryptable key is unusable).
func NewChannelService(channels *repo.ChannelRepository, providers *repo.ProviderRepository,
	audit *repo.AuditRepository, breaker BreakerReset, seal SealKey) *ChannelService {
	return &ChannelService{channels: channels, providers: providers, audit: audit, breaker: breaker, seal: seal}
}

// Create seals the plaintext key and inserts the channel.
func (s *ChannelService) Create(ctx context.Context, adminID int64, in ChannelInput) (repo.Channel, error) {
	if err := validateChannelProtocol(in.Protocol); err != nil {
		return repo.Channel{}, err
	}
	if strings.TrimSpace(in.APIKey) == "" {
		return repo.Channel{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：api_key").WithCause(errors.New("api_key is required"))
	}
	if in.ProviderID <= 0 {
		return repo.Channel{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：provider_id").WithCause(errors.New("provider_id is required"))
	}
	if _, err := s.providers.GetByID(ctx, in.ProviderID); err != nil {
		return repo.Channel{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("所属供应商不存在").WithCause(err)
	}
	sealed, err := s.seal(in.APIKey)
	if err != nil {
		return repo.Channel{}, fmt.Errorf("admin: seal channel key: %w", err)
	}

	in = in.normalize()
	created, err := s.channels.Create(ctx, repo.CreateChannelInput{
		Name:            in.Name,
		ProviderID:      in.ProviderID,
		Protocol:        in.Protocol,
		BaseURL:         in.BaseURL,
		APIKeyEncrypted: sealed,
		Weight:          in.Weight,
		Priority:        in.Priority,
		TimeoutMs:       in.TimeoutMs,
		RateLimitRPM:    in.RateLimitRPM,
		ExtraHeaders:    in.ExtraHeaders,
	})
	if err != nil {
		return repo.Channel{}, err
	}
	s.trail(ctx, adminID, "channel.create", created.ID, map[string]any{"name": created.Name, "provider_id": created.ProviderID, "protocol": created.Protocol})
	return created, nil
}

// Update rewrites the editable columns; an empty APIKey keeps the stored
// ciphertext (design 5.3: update without key rotation).
func (s *ChannelService) Update(ctx context.Context, adminID, channelID int64, in ChannelInput) (repo.Channel, error) {
	if err := validateChannelProtocol(in.Protocol); err != nil {
		return repo.Channel{}, err
	}
	sealed := ""
	if strings.TrimSpace(in.APIKey) != "" {
		var err error
		if sealed, err = s.seal(in.APIKey); err != nil {
			return repo.Channel{}, fmt.Errorf("admin: seal channel key: %w", err)
		}
	}
	in = in.normalize()
	updated, err := s.channels.Update(ctx, channelID, repo.UpdateChannelInput{
		Name:            in.Name,
		Protocol:        in.Protocol,
		BaseURL:         in.BaseURL,
		APIKeyEncrypted: sealed,
		Weight:          in.Weight,
		Priority:        in.Priority,
		TimeoutMs:       in.TimeoutMs,
		RateLimitRPM:    in.RateLimitRPM,
		ExtraHeaders:    in.ExtraHeaders,
		Status:          in.Status,
	})
	if err != nil {
		return repo.Channel{}, err
	}
	s.trail(ctx, adminID, "channel.update", channelID, map[string]any{"name": updated.Name, "status": updated.Status, "protocol": updated.Protocol, "key_rotated": sealed != ""})
	return updated, nil
}

// Delete removes a channel with no usage history; referenced channels can
// only be disabled (design 5.3).
func (s *ChannelService) Delete(ctx context.Context, adminID, channelID int64) error {
	err := s.channels.Delete(ctx, channelID)
	if err != nil {
		return err
	}
	s.trail(ctx, adminID, "channel.delete", channelID, nil)
	return nil
}

// Enable flips the channel back to enabled and clears its breaker state
// (design 5.3: 手动解除 auto_disabled 并关闭熔断).
func (s *ChannelService) Enable(ctx context.Context, adminID, channelID int64) (repo.Channel, error) {
	enabled, err := s.channels.UpdateStatus(ctx, channelID, repo.ChannelStatusEnabled)
	if err != nil {
		return repo.Channel{}, err
	}
	if s.breaker != nil {
		s.breaker.RecordSuccess(ctx, channelID)
	}
	s.trail(ctx, adminID, "channel.enable", channelID, nil)
	return enabled, nil
}

// List returns every channel (the admin list is small in M2; pagination and
// health aggregates arrive with M3).
func (s *ChannelService) List(ctx context.Context) ([]repo.Channel, error) {
	return s.channels.List(ctx)
}

// GetByID reads one channel.
func (s *ChannelService) GetByID(ctx context.Context, id int64) (repo.Channel, error) {
	return s.channels.GetByID(ctx, id)
}

func validateChannelProtocol(p string) error {
	if p != "" && !protocol.Valid(p) {
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：protocol").WithCause(errors.New("unsupported channel protocol"))
	}
	return nil
}

// trail writes the audit row; a failed trail never fails the operation
// (design 4.10: 留痕，但业务事务是权威).
func (s *ChannelService) trail(ctx context.Context, adminID int64, action string, targetID int64, detail any) {
	if s.audit == nil {
		return
	}
	var raw []byte
	if detail != nil {
		raw, _ = json.Marshal(detail)
	}
	if err := s.audit.Write(ctx, repo.AuditInput{AdminID: adminID, Action: action, TargetType: "channels", TargetID: targetID, Detail: raw}); err != nil {
		slog.Warn("admin: audit write failed", "action", action, "error", err)
	}
}
