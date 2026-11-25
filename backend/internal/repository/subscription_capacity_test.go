package repository

import (
	"context"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestSubscriptionCapacityPreservesStoredTotals(t *testing.T) {
	for _, platform := range []string{service.PlatformAnthropic, service.PlatformAntigravity} {
		t.Run(platform, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			five, week := 40.0, 280.0
			group := &service.Group{ID: 2, Platform: platform, FiveHourLimitEnabled: true, FiveHourLimitUSD: &five, WeeklyLimitUSD: &week}
			sub := &service.UserSubscription{GroupID: 2, Group: group}
			// There are no query expectations: capacity must not depend on any bindings.
			for i := 0; i < 3; i++ {
				require.NoError(t, hydrateSubscriptionCapacity(context.Background(), client, sub))
			}
			require.Same(t, group, sub.Group)
			require.Equal(t, 40.0, *sub.Group.FiveHourLimitUSD)
			require.Equal(t, 280.0, *sub.Group.WeeklyLimitUSD)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
	require.NoError(t, hydrateSubscriptionCapacity(context.Background(), nil, nil))
	require.NoError(t, hydrateSubscriptionCapacity(context.Background(), nil, &service.UserSubscription{}))
}
