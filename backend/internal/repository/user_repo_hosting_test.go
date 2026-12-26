package repository

import (
	"context"
	"regexp"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func newUserRepoSQLMock(t *testing.T) (*userRepository, *dbent.Client, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	return &userRepository{client: client, sql: db}, client, mock
}

const (
	expectGroupLockSQL = `SELECT subscription_type, status FROM groups WHERE id = $1 AND deleted_at IS NULL FOR SHARE`
	expectUserLockSQL  = `SELECT id FROM users WHERE id = $1 FOR UPDATE`
	expectExistsSQL    = `(?s)SELECT EXISTS \(\s*SELECT 1 FROM user_allowed_groups uag\s+JOIN groups g ON g\.id = uag\.group_id\s+WHERE uag\.user_id = \$1\s+AND uag\.group_id <> \$2\s+AND g\.deleted_at IS NULL\s+AND g\.status = \$3\s+AND g\.subscription_type = \$4\s*\)`
	expectInsertUAGSQL = `(?s)INSERT INTO "user_allowed_groups".*ON CONFLICT \("user_id", "group_id"\) DO NOTHING`
)

func TestAddGroupToAllowedGroups_StandaloneActiveHosting_CommitsOnFirstGroup(t *testing.T) {
	repo, _, mock := newUserRepoSQLMock(t)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(expectGroupLockSQL)).
		WithArgs(int64(101)).
		WillReturnRows(sqlmock.NewRows([]string{"subscription_type", "status"}).
			AddRow(service.SubscriptionTypeHosting, service.StatusActive))
	mock.ExpectQuery(regexp.QuoteMeta(expectUserLockSQL)).
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
	mock.ExpectQuery(expectExistsSQL).
		WithArgs(int64(7), int64(101), service.StatusActive, service.SubscriptionTypeHosting).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec(expectInsertUAGSQL).
		WithArgs(sqlmock.AnyArg(), int64(7), int64(101)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err := repo.AddGroupToAllowedGroups(context.Background(), 7, 101)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddGroupToAllowedGroups_StandaloneActiveHosting_RollsBackOnSecondGroup(t *testing.T) {
	repo, _, mock := newUserRepoSQLMock(t)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(expectGroupLockSQL)).
		WithArgs(int64(102)).
		WillReturnRows(sqlmock.NewRows([]string{"subscription_type", "status"}).
			AddRow(service.SubscriptionTypeHosting, service.StatusActive))
	mock.ExpectQuery(regexp.QuoteMeta(expectUserLockSQL)).
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
	mock.ExpectQuery(expectExistsSQL).
		WithArgs(int64(7), int64(102), service.StatusActive, service.SubscriptionTypeHosting).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectRollback()

	err := repo.AddGroupToAllowedGroups(context.Background(), 7, 102)
	require.ErrorIs(t, err, service.ErrUserHostingGroupLimitExceeded)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddGroupToAllowedGroups_CallerTxReused_RejectsSecondActiveHosting(t *testing.T) {
	repo, client, mock := newUserRepoSQLMock(t)

	// Only one ExpectBegin: AddGroupToAllowedGroups must reuse caller tx without opening a nested tx.
	mock.ExpectBegin()
	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	txCtx := dbent.NewTxContext(context.Background(), tx)

	mock.ExpectQuery(regexp.QuoteMeta(expectGroupLockSQL)).
		WithArgs(int64(102)).
		WillReturnRows(sqlmock.NewRows([]string{"subscription_type", "status"}).
			AddRow(service.SubscriptionTypeHosting, service.StatusActive))
	mock.ExpectQuery(regexp.QuoteMeta(expectUserLockSQL)).
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
	mock.ExpectQuery(expectExistsSQL).
		WithArgs(int64(7), int64(102), service.StatusActive, service.SubscriptionTypeHosting).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	err = repo.AddGroupToAllowedGroups(txCtx, 7, 102)
	require.ErrorIs(t, err, service.ErrUserHostingGroupLimitExceeded)

	mock.ExpectRollback()
	require.NoError(t, tx.Rollback())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddGroupToAllowedGroups_NonHostingOrInactive_GrantsInsideLockedTx(t *testing.T) {
	cases := []struct {
		name             string
		subscriptionType string
		status           string
		groupID          int64
	}{
		{name: "standard active", subscriptionType: service.SubscriptionTypeStandard, status: service.StatusActive, groupID: 201},
		{name: "subscription active", subscriptionType: service.SubscriptionTypeSubscription, status: service.StatusActive, groupID: 202},
		{name: "hosting disabled", subscriptionType: service.SubscriptionTypeHosting, status: service.StatusDisabled, groupID: 203},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, _, mock := newUserRepoSQLMock(t)

			mock.ExpectBegin()
			mock.ExpectQuery(regexp.QuoteMeta(expectGroupLockSQL)).
				WithArgs(tc.groupID).
				WillReturnRows(sqlmock.NewRows([]string{"subscription_type", "status"}).
					AddRow(tc.subscriptionType, tc.status))
			mock.ExpectExec(expectInsertUAGSQL).
				WithArgs(sqlmock.AnyArg(), int64(7), tc.groupID).
				WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()

			err := repo.AddGroupToAllowedGroups(context.Background(), 7, tc.groupID)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestSyncUserAllowedGroups_LocksGroupsBeforeUserAndRejectsMultipleActiveHosting(t *testing.T) {
	const expectGroupsLockSQL = `SELECT subscription_type, status FROM groups WHERE id = ANY($1) AND deleted_at IS NULL ORDER BY id FOR SHARE`

	t.Run("rejects two active hosting groups after locking groups then user", func(t *testing.T) {
		repo, client, mock := newUserRepoSQLMock(t)

		mock.ExpectBegin()
		tx, err := client.Tx(context.Background())
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(context.Background(), tx)

		// Lock order must be groups (ORDER BY id FOR SHARE) -> users (FOR UPDATE).
		mock.ExpectQuery(regexp.QuoteMeta(expectGroupsLockSQL)).
			WithArgs(pq.Array([]int64{101, 102})).
			WillReturnRows(sqlmock.NewRows([]string{"subscription_type", "status"}).
				AddRow(service.SubscriptionTypeHosting, service.StatusActive).
				AddRow(service.SubscriptionTypeHosting, service.StatusActive))
		mock.ExpectQuery(regexp.QuoteMeta(expectUserLockSQL)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))

		err = repo.syncUserAllowedGroupsWithClient(txCtx, tx.Client(), 7, []int64{102, 101, 101})
		require.ErrorIs(t, err, service.ErrUserHostingGroupLimitExceeded)

		mock.ExpectRollback()
		require.NoError(t, tx.Rollback())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("allows single active hosting plus disabled hosting and syncs rows", func(t *testing.T) {
		repo, client, mock := newUserRepoSQLMock(t)

		mock.ExpectBegin()
		tx, err := client.Tx(context.Background())
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(context.Background(), tx)

		mock.ExpectQuery(regexp.QuoteMeta(expectGroupsLockSQL)).
			WithArgs(pq.Array([]int64{101, 103})).
			WillReturnRows(sqlmock.NewRows([]string{"subscription_type", "status"}).
				AddRow(service.SubscriptionTypeHosting, service.StatusActive).
				AddRow(service.SubscriptionTypeHosting, service.StatusDisabled))
		mock.ExpectQuery(regexp.QuoteMeta(expectUserLockSQL)).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))
		mock.ExpectQuery(`SELECT "user_allowed_groups"\."user_id", "user_allowed_groups"\."group_id", "user_allowed_groups"\."created_at" FROM "user_allowed_groups"`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "group_id", "created_at"}))
		mock.ExpectExec(`(?s)INSERT INTO "user_allowed_groups".*ON CONFLICT \("user_id", "group_id"\) DO NOTHING`).
			WillReturnResult(sqlmock.NewResult(0, 2))

		err = repo.syncUserAllowedGroupsWithClient(txCtx, tx.Client(), 7, []int64{103, 101})
		require.NoError(t, err)

		mock.ExpectCommit()
		require.NoError(t, tx.Commit())
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
