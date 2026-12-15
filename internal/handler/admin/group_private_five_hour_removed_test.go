//go:build unit

package admin

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGroupRequestPrivateFiveHourRemoved(t *testing.T) {
	for _, value := range []any{CreateGroupRequest{}, UpdateGroupRequest{}, service.CreateGroupInput{}, service.UpdateGroupInput{}} {
		typ := reflect.TypeOf(value)
		for _, name := range []string{"FiveHourLimitEnabled", "FiveHourLimitUSD"} {
			_, exists := typ.FieldByName(name)
			require.False(t, exists, "%s.%s", typ.Name(), name)
		}
	}
	var req CreateGroupRequest
	require.NoError(t, json.Unmarshal([]byte(`{"name":"subscription","daily_limit_usd":10,"weekly_limit_usd":20,"monthly_limit_usd":30}`), &req))
	require.Equal(t, 10.0, *req.DailyLimitUSD.ToServiceInput())
	require.Equal(t, 20.0, *req.WeeklyLimitUSD.ToServiceInput())
	require.Equal(t, 30.0, *req.MonthlyLimitUSD.ToServiceInput())
}
