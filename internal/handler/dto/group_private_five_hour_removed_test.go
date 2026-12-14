//go:build unit

package dto

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGroupPrivateFiveHourRemoved(t *testing.T) {
	limit := 100.0
	g := &service.Group{ID: 1, DailyLimitUSD: &limit, WeeklyLimitUSD: &limit, MonthlyLimitUSD: &limit}
	for _, mapped := range []any{GroupFromService(g), GroupFromServiceShallow(g), GroupFromServiceAdmin(g)} {
		raw, err := json.Marshal(mapped)
		require.NoError(t, err)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &fields))
		require.NotContains(t, fields, "five_hour_limit_enabled")
		require.NotContains(t, fields, "five_hour_limit_usd")
		for _, field := range []string{"daily_limit_usd", "weekly_limit_usd", "monthly_limit_usd"} {
			require.JSONEq(t, "100", string(fields[field]))
		}
	}
}
