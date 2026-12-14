//go:build unit

package repository

import (
	"database/sql"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpsInsertErrorLogArgsBindsRetryAfterSeconds(t *testing.T) {
	retryAfter := 354
	args := opsInsertErrorLogArgs(&service.OpsInsertErrorLogInput{RetryAfterSeconds: &retryAfter})
	require.Len(t, args, 39)
	require.EqualValues(t, 354, args[28].(sql.NullInt64).Int64)
	require.True(t, args[28].(sql.NullInt64).Valid)

	args = opsInsertErrorLogArgs(&service.OpsInsertErrorLogInput{})
	require.Len(t, args, 39)
	require.IsType(t, sql.NullInt64{}, args[28])
	require.False(t, args[28].(sql.NullInt64).Valid)
}

func TestOpsInsertErrorLogArgsPreservesExplicitZeroUpstreamStatus(t *testing.T) {
	zero := 0
	args := opsInsertErrorLogArgs(&service.OpsInsertErrorLogInput{UpstreamStatusCode: &zero})

	require.Len(t, args, 39)
	encoded, ok := args[27].(sql.NullInt64)
	require.True(t, ok)
	require.True(t, encoded.Valid)
	require.Zero(t, encoded.Int64)
}

func TestOpsNullableIntPointerDistinguishesNilZeroAndStatus(t *testing.T) {
	missing := opsNullableIntPointer(nil).(sql.NullInt64)
	require.False(t, missing.Valid)

	zeroValue := 0
	zero := opsNullableIntPointer(&zeroValue).(sql.NullInt64)
	require.True(t, zero.Valid)
	require.Zero(t, zero.Int64)

	statusValue := 503
	status := opsNullableIntPointer(&statusValue).(sql.NullInt64)
	require.True(t, status.Valid)
	require.EqualValues(t, 503, status.Int64)
}
