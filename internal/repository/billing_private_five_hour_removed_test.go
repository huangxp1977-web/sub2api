//go:build unit

package repository

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestBillingSubscriptionSQLWithoutPrivateFiveHour(t *testing.T) {
	matcher := sqlmock.QueryMatcherFunc(func(expected, actual string) error {
		if strings.Contains(actual, "five_hour") {
			return fmt.Errorf("private subscription column in billing SQL: %s", actual)
		}
		for _, field := range []string{"daily_usage_usd", "weekly_usage_usd", "monthly_usage_usd"} {
			if !strings.Contains(actual, field+" = us."+field+" + $1") {
				return fmt.Errorf("missing %s increment", field)
			}
		}
		return nil
	})
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
	require.NoError(t, err)
	defer db.Close()
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	mock.ExpectExec("subscription increment").WithArgs(2.5, int64(7)).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, incrementUsageBillingSubscription(context.Background(), tx, 7, 2.5))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}
