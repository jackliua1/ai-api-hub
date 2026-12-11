package contract_test

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"ai-api-hub/internal/contract"
)

// fieldNames marshals any DTO and returns its JSON field set sorted.
func fieldNames(t *testing.T, v any) []string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func assertSame(t *testing.T, got, want []string, what string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s fields = %v, want %v", what, got, want)
	}
}

// TestOrderFieldSets5_6 pins design 5.6's order contract: the admin side is
// the user side plus exactly {user_id, username, confirmed_by,
// confirmed_by_name}.
func TestOrderFieldSets5_6(t *testing.T) {
	user := fieldNames(t, contract.Order{})
	wantUser := []string{
		"amount", "confirmed_at", "contact_remark", "created_at", "id",
		"order_no", "payment_method", "proof_image_url", "reject_reason", "status",
	}
	assertSame(t, user, wantUser, "order")

	admin := fieldNames(t, contract.AdminOrder{})
	extra := setDiff(admin, user)
	wantExtra := []string{"confirmed_by", "confirmed_by_name", "user_id", "username"} // already sorted
	assertSame(t, extra, wantExtra, "admin order extra")
}

// TestRequestRowFieldSets5_6 pins the call-detail contract: the admin row is
// the user row plus the operations-only columns of design 5.6.
func TestRequestRowFieldSets5_6(t *testing.T) {
	user := fieldNames(t, contract.RequestRow{})
	wantUser := []string{
		"api_key_id", "completion_tokens", "cost", "created_at", "key_name",
		"key_prefix", "latency_ms", "model", "price_multiplier", "prompt_tokens",
		"request_id", "retry_count", "rule_label", "settlement", "status", "total_tokens",
	}
	assertSame(t, user, wantUser, "request row")

	admin := fieldNames(t, contract.AdminRequestRow{})
	extra := setDiff(admin, user)
	wantExtra := []string{
		"attempts", "channel_id", "channel_name", "client_ip", "error_msg",
		"finish_reason", "price_snapshot", "profit", "provider_id", "provider_name",
		"stream", "upstream_cost", "upstream_model", "usage_source", "user_id", "username",
	}
	assertSame(t, extra, wantExtra, "admin request extra")
}

// TestTransactionFieldSet pins 5.6's ledger contract (order_no/request_id as
// join columns).
func TestTransactionFieldSet(t *testing.T) {
	got := fieldNames(t, contract.Transaction{})
	want := []string{
		"amount", "balance_after", "created_at", "id", "order_id",
		"order_no", "remark", "request_id", "type", "usage_log_id",
	}
	assertSame(t, got, want, "transaction")
}

// TestAlertFieldSet pins the 4.13 告警行 wire fields: the dedup pair
// created_at/last_seen_at, the generic source columns, and the nullable
// resolution timestamp.
func TestAlertFieldSet(t *testing.T) {
	got := fieldNames(t, contract.Alert{})
	want := []string{
		"created_at", "id", "last_seen_at", "level", "message",
		"resolved_at", "source_id", "source_type", "status",
	}
	assertSame(t, got, want, "alert")
}

func TestTotalTokensDerivation(t *testing.T) {
	if got := contract.TotalTokens(120, 45); got != 165 {
		t.Errorf("total = %d, want 165 (prompt + completion, design 5.6)", got)
	}
}

// setDiff returns the elements of superset not present in subset, sorted.
func setDiff(superset, subset []string) []string {
	sub := map[string]bool{}
	for _, s := range subset {
		sub[s] = true
	}
	var out []string
	for _, s := range superset {
		if !sub[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
