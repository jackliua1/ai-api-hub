package contract_test

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/repo"
)

// TestUserProfileOfSerializesTheDesign56Contract pins the user-side profile
// wire format (design section 5.6): the shared field set verbatim, the four
// profile-only derived indicators present as explicit null in M1, and none of
// the internal or admin-only columns anywhere in the output.
func TestUserProfileOfSerializesTheDesign56Contract(t *testing.T) {
	lastLogin := time.Date(2026, 10, 16, 8, 0, 0, 0, time.UTC)
	created := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	email := "alice@example.com"

	u := repo.User{
		ID:           7,
		Username:     "alice",
		PasswordHash: "argon2id$must-not-leak",
		Role:         repo.RoleUser,
		Status:       repo.StatusActive,
		Balance:      12.5,
		InvitedBy:    new(int64),
		SignupSource: repo.SourceInvite,
		Email:        &email,
		AgreedAt:     &created,
		Remark:       new(string),
		LastLoginAt:  &lastLogin,
		CreatedAt:    created,
		UpdatedAt:    created,
	}

	body, err := json.Marshal(contract.UserProfileOf(u))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	want := []string{
		"id", "username", "role", "status", "balance", "email",
		"last_login_at", "created_at",
		"low_balance", "available_tokens", "frozen", "arrears",
	}
	names := make([]string, 0, len(got))
	for k := range got {
		names = append(names, k)
	}
	sort.Strings(names)
	sortedWant := append([]string{}, want...)
	sort.Strings(sortedWant)
	if strings.Join(names, ",") != strings.Join(sortedWant, ",") {
		t.Errorf("fields = %v, want %v", names, sortedWant)
	}

	for _, forbidden := range []string{"password_hash", "invited_by", "signup_source", "agreed_at", "remark", "updated_at"} {
		if _, ok := got[forbidden]; ok {
			t.Errorf("profile exposes the internal/admin-only field %q", forbidden)
		}
	}

	// Shared fields carry their exact values.
	if string(got["id"]) != "7" || string(got["username"]) != `"alice"` ||
		string(got["role"]) != `"user"` || string(got["status"]) != `"active"` ||
		string(got["balance"]) != "12.5" {
		t.Errorf("shared field values drifted: %v", got)
	}

	// M1 derived indicators are explicit nulls, never absent and never guessed.
	for _, derived := range []string{"low_balance", "available_tokens", "frozen", "arrears"} {
		if string(got[derived]) != "null" {
			t.Errorf("derived field %s = %s, want explicit null in M1", derived, got[derived])
		}
	}
}
