//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestClaudeSupplyRebindCASChecksAccountAndExpectedValue(t *testing.T) {
	const key = "claude_supply_account:4242"
	now := time.Unix(1200, 0).UTC()
	for _, tc := range []struct {
		name   string
		age    time.Duration
		needed int64
		want   bool
	}{
		{"stale_account", -time.Second, -1, false},
		{"stale_setting", 0, 0, false},
		{"exact_match", 0, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			repo := NewSettingRepository(client).(*settingRepository)
			mock.ExpectBegin()
			mock.ExpectQuery(`SELECT .*FROM "accounts" .*FOR UPDATE`).
				WillReturnRows(sqlmock.NewRows([]string{"id", "updated_at", "proxy_id"}).AddRow(4242, now.Add(tc.age), nil))
			if tc.needed >= 0 {
				mock.ExpectExec(`UPDATE "settings" SET .*WHERE .*"key" = \$[0-9]+.*"value" = \$[0-9]+`).
					WithArgs("next", sqlmock.AnyArg(), key, "before").WillReturnResult(sqlmock.NewResult(0, tc.needed))
			}
			if tc.want {
				mock.ExpectCommit()
			} else {
				mock.ExpectRollback()
			}
			ok, err := repo.CompareAndSetClaudeSupply(context.Background(), &service.Account{ID: 4242, UpdatedAt: now}, key, "before", "next")
			require.NoError(t, err)
			require.Equal(t, tc.want, ok)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestClaudeSupplyCreateChecksAccountAndInsert(t *testing.T) {
	const key = "claude_supply_account:4242"
	now := time.Unix(1200, 0).UTC()
	for _, tc := range []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"stale_account", -time.Second, false},
		{"exact_match", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			repo := NewSettingRepository(client).(*settingRepository)
			mock.ExpectBegin()
			mock.ExpectQuery(`SELECT .*FROM "accounts" .*FOR UPDATE`).
				WillReturnRows(sqlmock.NewRows([]string{"id", "updated_at", "proxy_id"}).AddRow(4242, now.Add(tc.age), nil))
			if tc.want {
				mock.ExpectQuery(`INSERT INTO "settings"`).
					WithArgs(key, "next", sqlmock.AnyArg()).
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
				mock.ExpectCommit()
			} else {
				mock.ExpectRollback()
			}
			ok, err := repo.CreateClaudeSupply(context.Background(), &service.Account{ID: 4242, UpdatedAt: now}, key, "next")
			require.NoError(t, err)
			require.Equal(t, tc.want, ok)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
