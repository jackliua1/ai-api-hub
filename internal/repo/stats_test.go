package repo

import (
	"reflect"
	"testing"
)

func TestDateClauseUsesOneParameterForBothBounds(t *testing.T) {
	for _, tt := range []struct {
		name, date, want string
		args, wantArgs   []any
	}{
		{name: "empty", args: []any{42}, wantArgs: []any{42}},
		{
			name: "first parameter", date: "2026-10-06",
			want:     " AND u.created_at >= $1::date AND u.created_at < $1::date + interval '1 day'",
			wantArgs: []any{"2026-10-06"},
		},
		{
			name: "existing parameters", date: "2026-10-06", args: []any{42},
			want:     " AND u.created_at >= $2::date AND u.created_at < $2::date + interval '1 day'",
			wantArgs: []any{42, "2026-10-06"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := dateClause(tt.date, &tt.args)
			if got != tt.want || !reflect.DeepEqual(tt.args, tt.wantArgs) {
				t.Fatalf("dateClause = %q, %v; want %q, %v", got, tt.args, tt.want, tt.wantArgs)
			}
		})
	}
}

func TestRangeClauseUsesRequestedTimestamp(t *testing.T) {
	for _, tt := range []struct {
		column, range_, want, interval string
	}{
		{"u.created_at", "7d", " AND u.created_at >= now() - $2::interval", "7 days"},
		{"t.created_at", "7d", " AND t.created_at >= now() - $2::interval", "7 days"},
		{"t.created_at", "30d", " AND t.created_at >= now() - $2::interval", "30 days"},
		{"t.created_at", "", "", ""},
		{"t.created_at", "invalid", "", ""},
	} {
		t.Run(tt.column+"/"+tt.range_, func(t *testing.T) {
			args := []any{42}
			wantArgs := []any{42}
			if tt.interval != "" {
				wantArgs = append(wantArgs, tt.interval)
			}
			got := rangeClause(tt.column, tt.range_, &args)
			if got != tt.want || !reflect.DeepEqual(args, wantArgs) {
				t.Fatalf("rangeClause = %q, %v; want %q, %v", got, args, tt.want, wantArgs)
			}
		})
	}
}
