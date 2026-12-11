package contract

import (
	"encoding/json"
	"time"

	"ai-api-hub/internal/repo"
)

// This file holds the M3 entity DTOs of design section 5.6: recharge orders,
// balance transactions, call-detail rows and usage aggregates. The rule is
// the same as UserProfile's: one serializer per entity, 管理端字段集 = 用户端
// 同名超集 (only additions, never renames), and tests pin the field sets.

// TotalTokens derives the wire value of design 5.6: DB has no total column,
// serialization always computes prompt + completion, both ends same value.
func TotalTokens(prompt, completion int) int {
	return prompt + completion
}

// Order is the user-side recharge order (5.6 共有字段).
type Order struct {
	ID            int64      `json:"id"`
	OrderNo       string     `json:"order_no"`
	Amount        float64    `json:"amount"`
	PaymentMethod string     `json:"payment_method"`
	Status        string     `json:"status"`
	ProofImageURL *string    `json:"proof_image_url"`
	ContactRemark *string    `json:"contact_remark"`
	RejectReason  *string    `json:"reject_reason"`
	ConfirmedAt   *time.Time `json:"confirmed_at"`
	CreatedAt     time.Time  `json:"created_at"`
}

// AdminOrder is the management superset: ownership + who confirmed.
type AdminOrder struct {
	Order
	UserID          int64   `json:"user_id"`
	Username        string  `json:"username"`
	ConfirmedBy     *int64  `json:"confirmed_by"`
	ConfirmedByName *string `json:"confirmed_by_name"`
}

// OrderOf projects a repo order row onto the user-side DTO.
func OrderOf(o repo.Order) Order {
	return Order{
		ID: o.ID, OrderNo: o.OrderNo, Amount: o.Amount,
		PaymentMethod: o.PaymentMethod, Status: o.Status,
		ProofImageURL: o.ProofImageURL, ContactRemark: o.ContactRemark,
		RejectReason: o.RejectReason, ConfirmedAt: o.ConfirmedAt,
		CreatedAt: o.CreatedAt,
	}
}

// AdminOrderOf projects a joined order row onto the admin DTO.
func AdminOrderOf(o repo.Order, username string, confirmedByName *string) AdminOrder {
	return AdminOrder{
		Order:           OrderOf(o),
		UserID:          o.UserID,
		Username:        username,
		ConfirmedBy:     o.ConfirmedBy,
		ConfirmedByName: confirmedByName,
	}
}

// Transaction is one balance-ledger row (5.6 共有字段). OrderNo and
// RequestID are join columns: 充值行带订单号、消费行带 req_…、人工调整为空
// (追缴行例外,见 3.4).
type Transaction struct {
	ID           int64     `json:"id"`
	Type         string    `json:"type"`
	Amount       float64   `json:"amount"`
	BalanceAfter float64   `json:"balance_after"`
	Remark       *string   `json:"remark"`
	OrderID      *int64    `json:"order_id"`
	OrderNo      *string   `json:"order_no"`
	UsageLogID   *int64    `json:"usage_log_id"`
	RequestID    *string   `json:"request_id"`
	CreatedAt    time.Time `json:"created_at"`
}

// RequestRow is one call detail on the user side (5.6 共有字段). retry_count
// is derived from the attempts trail (1 = 首渠道直接成功).
type RequestRow struct {
	RequestID        string    `json:"request_id"`
	CreatedAt        time.Time `json:"created_at"`
	Model            string    `json:"model"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	PriceMultiplier  float64   `json:"price_multiplier"`
	RuleLabel        *string   `json:"rule_label"`
	Cost             float64   `json:"cost"`
	Status           string    `json:"status"`
	Settlement       *string   `json:"settlement"`
	RetryCount       int       `json:"retry_count"`
	APIKeyID         *int64    `json:"api_key_id"`
	KeyPrefix        *string   `json:"key_prefix"`
	KeyName          *string   `json:"key_name"`
	LatencyMs        int       `json:"latency_ms"`
}

// AdminRequestRow is the search-page superset (5.6 管理端独有): attribution,
// the platform↔upstream mapping, the attempt trail and the billing snapshot.
type AdminRequestRow struct {
	RequestRow
	UserID        int64           `json:"user_id"`
	Username      string          `json:"username"`
	ProviderID    *int64          `json:"provider_id"`
	ProviderName  *string         `json:"provider_name"`
	ChannelID     *int64          `json:"channel_id"`
	ChannelName   *string         `json:"channel_name"`
	UpstreamModel *string         `json:"upstream_model"`
	Attempts      json.RawMessage `json:"attempts"`
	PriceSnapshot json.RawMessage `json:"price_snapshot"`
	UpstreamCost  float64         `json:"upstream_cost"`
	Profit        float64         `json:"profit"`
	UsageSource   string          `json:"usage_source"`
	Stream        bool            `json:"stream"`
	FinishReason  *string         `json:"finish_reason"`
	ClientIP      *string         `json:"client_ip"`
	ErrorMsg      *string         `json:"error_msg"`
}

// PublicPriceRule is the read-only sale-side rule exposed by GET /api/prices.
// Purchase-side multipliers and all administrative data are intentionally absent.
type PublicPriceRule struct {
	ID             int64   `json:"id"`
	Model          string  `json:"model"`
	Label          string  `json:"label"`
	StartTime      string  `json:"start_time"`
	EndTime        string  `json:"end_time"`
	Weekdays       []int16 `json:"weekdays"`
	SaleMultiplier float64 `json:"sale_multiplier"`
	EffectiveFrom  *string `json:"effective_from"`
	EffectiveTo    *string `json:"effective_to"`
	Status         string  `json:"status"`
}

// UsageRow is one aggregate row of the stats/usage endpoints. Exactly one
// dimension group is set (date | model | api_key trio | user pair | channel
// pair | provider pair); the metric set is fixed by 5.6. Admin rows add
// upstream_cost/profit; user rows leave them nil.
type UsageRow struct {
	Date         *string `json:"date,omitempty"`
	Model        *string `json:"model,omitempty"`
	APIKeyID     *int64  `json:"api_key_id,omitempty"`
	KeyPrefix    *string `json:"key_prefix,omitempty"`
	KeyName      *string `json:"key_name,omitempty"`
	UserID       *int64  `json:"user_id,omitempty"`
	Username     *string `json:"username,omitempty"`
	ChannelID    *int64  `json:"channel_id,omitempty"`
	ChannelName  *string `json:"channel_name,omitempty"`
	ProviderID   *int64  `json:"provider_id,omitempty"`
	ProviderName *string `json:"provider_name,omitempty"`

	Calls            int64    `json:"calls"`
	FailedCalls      int64    `json:"failed_calls"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	TotalTokens      int64    `json:"total_tokens"`
	Cost             float64  `json:"cost"`
	UpstreamCost     *float64 `json:"upstream_cost"`
	Profit           *float64 `json:"profit"`
}

// UserUsageRow is the safe user-side aggregate projection. Purchase cost and
// profit are omitted entirely rather than serialized as null fields.
type UserUsageRow struct {
	Date             *string `json:"date,omitempty"`
	Model            *string `json:"model,omitempty"`
	APIKeyID         *int64  `json:"api_key_id,omitempty"`
	KeyPrefix        *string `json:"key_prefix,omitempty"`
	KeyName          *string `json:"key_name,omitempty"`
	Calls            int64   `json:"calls"`
	FailedCalls      int64   `json:"failed_calls"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	Cost             float64 `json:"cost"`
}

// AdminUser is the management user row: the shared UserProfile field set
// plus the 5.6 admin-only columns.
type AdminUser struct {
	ID          int64      `json:"id"`
	Username    string     `json:"username"`
	Role        string     `json:"role"`
	Status      string     `json:"status"`
	Balance     float64    `json:"balance"`
	Email       *string    `json:"email"`
	LastLoginAt *time.Time `json:"last_login_at"`
	CreatedAt   time.Time  `json:"created_at"`

	InvitedBy     *int64  `json:"invited_by"`
	InvitedByName *string `json:"invited_by_name"`
	Remark        *string `json:"remark"`
	TotalSpent    float64 `json:"total_spent"`
	TodaySpend    float64 `json:"today_spend"`
	KeyCount      int     `json:"key_count"`
	SignupSource  string  `json:"signup_source"`
}

// Invite is one invite-code row (5.3).
type Invite struct {
	ID            int64     `json:"id"`
	Code          string    `json:"code"`
	MaxUses       int       `json:"max_uses"`
	UsedCount     int       `json:"used_count"`
	Status        string    `json:"status"`
	CreatedByName *string   `json:"created_by_name"`
	CreatedAt     time.Time `json:"created_at"`
}

// Announcement is one announcement row (5.6 共有字段).
type Announcement struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Content     string     `json:"content"`
	Level       string     `json:"level"`
	Status      string     `json:"status"`
	PublishedAt *time.Time `json:"published_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

// SettlementRow is one 欠费列表 row (5.3; `:id` = usage_logs.id).
type SettlementRow struct {
	ID                  int64     `json:"id"`
	CreatedAt           time.Time `json:"created_at"`
	RequestID           string    `json:"request_id"`
	UserID              int64     `json:"user_id"`
	Username            string    `json:"username"`
	Model               string    `json:"model"`
	Cost                float64   `json:"cost"`
	BalanceAtSettlement *float64  `json:"balance_at_settlement"`
	ErrorMsg            *string   `json:"error_msg"`
}

// Alert is one 告警列表 row (5.3/4.13). source_id is generic (provider/
// channel/settlement/system objects all alert), so it serializes as the
// nullable object id; the level set is info/warning/critical and status is
// open/resolved. 首次 = created_at、最近 = last_seen_at（去重键刷新路径，
// 4.13）; resolved_at is null while the alert is open.
type Alert struct {
	ID         int64      `json:"id"`
	Level      string     `json:"level"`
	SourceType string     `json:"source_type"`
	SourceID   *int64     `json:"source_id"`
	Message    string     `json:"message"`
	Status     string     `json:"status"`
	LastSeenAt time.Time  `json:"last_seen_at"`
	CreatedAt  time.Time  `json:"created_at"`
	ResolvedAt *time.Time `json:"resolved_at"`
}
