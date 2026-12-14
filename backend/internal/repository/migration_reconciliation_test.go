package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	_ "github.com/lib/pq"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// This catches loss or accidental renumbering of the production cache migration:
// existing production databases record the file under 254, while upstream 0.2.21
// had the same SQL under 250. The four custom 250-253 files have independent checksums.
func TestCacheWriteMigrationRetainsProductionFilenameAndChecksums(t *testing.T) {
	production, err := fs.ReadFile(migrations.FS, "254_openai_cache_write_ttl.sql")
	require.NoError(t, err, "existing production migration filename must remain present")
	upstream, err := fs.ReadFile(migrations.FS, "250_openai_cache_write_ttl.sql")
	require.NoError(t, err, "upstream migration remains available for existing upstream-ledger upgrades")
	require.Equal(t, upstream, production, "renumbered production migration must retain the exact reviewed SQL")

	productionHash := sha256.Sum256(production)
	require.Equal(t, "c470116c49042425f5663c421f0aea2a6aa6eae75b7e489dc95c12fc303562b2", hex.EncodeToString(productionHash[:]))
	wantCustom := map[string]string{
		"250_subscription_five_hour.sql":      "cab1e4fad538cce2ae842081bb8369be2531fbb5fc9cc1d100b2f4b3b3ec171c",
		"251_service_card_ledger.sql":         "f2a5a50736186258903a714d47df3f92e47ed477aabee0487edf44c0593d8374",
		"252_service_card_snapshots.sql":      "124338a3c9b8444093ed25397bc4eb2d306d5eb30cd118315788bd0f36047cc7",
		"253_service_term_initialization.sql": "f8479c2b9d3c5c6347c7e5793e01180d4881c5da32ba81bb7d46ac36f2b52b7c",
	}
	for name, want := range wantCustom {
		content, err := fs.ReadFile(migrations.FS, name)
		require.NoError(t, err, name)
		sum := sha256.Sum256(content)
		require.Equal(t, want, hex.EncodeToString(sum[:]), name)
	}
}

// This catches a fresh-install regression: with the same SQL shipped under both
// the upstream filename (250) and the production filename (254), a database that
// has already recorded 250 must not re-apply the identical 254 file, and a
// database that recorded 254 keeps its ledger row unchanged.
func TestApplyMigrationsFS_DuplicateCacheWriteFilenamesStayIndependent(t *testing.T) {
	cacheSQL := "ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS cache_creation_12h_tokens INTEGER NOT NULL DEFAULT 0;"
	checksum := migrationChecksum(cacheSQL)
	fsys := fstest.MapFS{
		"250_openai_cache_write_ttl.sql": &fstest.MapFile{Data: []byte(cacheSQL)},
		"254_openai_cache_write_ttl.sql": &fstest.MapFile{Data: []byte(cacheSQL)},
		"255_unrelated.sql":              &fstest.MapFile{Data: []byte("ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS later_column INTEGER;")},
	}

	t.Run("upstream ledger with 250 applied skips both renumbered file and applies only later migrations", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		prepareMigrationsBootstrapExpectations(mock)
		for _, name := range []string{"250_openai_cache_write_ttl.sql", "254_openai_cache_write_ttl.sql"} {
			mock.ExpectQuery("SELECT checksum FROM schema_migrations WHERE filename = \\$1").
				WithArgs(name).
				WillReturnRows(sqlmock.NewRows([]string{"checksum"}).AddRow(checksum))
		}
		mock.ExpectQuery("SELECT checksum FROM schema_migrations WHERE filename = \\$1").
			WithArgs("255_unrelated.sql").
			WillReturnRows(sqlmock.NewRows([]string{"checksum"}))
		mock.ExpectBegin()
		mock.ExpectExec("ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS later_column INTEGER;").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("INSERT INTO schema_migrations").
			WithArgs("255_unrelated.sql", migrationChecksum("ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS later_column INTEGER;")).
			WillReturnResult(driver.RowsAffected(1))
		mock.ExpectCommit()
		mock.ExpectExec("SELECT pg_advisory_unlock\\(\\$1\\)").
			WithArgs(migrationsAdvisoryLockID).
			WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, applyMigrationsFS(context.Background(), db, fsys))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("checksum mismatch on the renumbered filename is still rejected", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		prepareMigrationsBootstrapExpectations(mock)
		mock.ExpectQuery("SELECT checksum FROM schema_migrations WHERE filename = \\$1").
			WithArgs("250_openai_cache_write_ttl.sql").
			WillReturnRows(sqlmock.NewRows([]string{"checksum"}).AddRow(checksum))
		mock.ExpectQuery("SELECT checksum FROM schema_migrations WHERE filename = \\$1").
			WithArgs("254_openai_cache_write_ttl.sql").
			WillReturnRows(sqlmock.NewRows([]string{"checksum"}).AddRow("tampered"))
		mock.ExpectExec("SELECT pg_advisory_unlock\\(\\$1\\)").
			WithArgs(migrationsAdvisoryLockID).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err = applyMigrationsFS(context.Background(), db, fsys)
		require.Error(t, err)
		require.Contains(t, err.Error(), "254_openai_cache_write_ttl.sql checksum mismatch")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestApplyMigrationsFS_PreflightChecksumMismatchBeforeNewDDL(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	prepareMigrationsBootstrapExpectations(mock)
	mock.ExpectQuery("SELECT checksum FROM schema_migrations WHERE filename = \\$1").
		WithArgs("001_new.sql").
		WillReturnRows(sqlmock.NewRows([]string{"checksum"}))
	mock.ExpectQuery("SELECT checksum FROM schema_migrations WHERE filename = \\$1").
		WithArgs("254_openai_cache_write_ttl.sql").
		WillReturnRows(sqlmock.NewRows([]string{"checksum"}).AddRow("tampered"))
	mock.ExpectExec("SELECT pg_advisory_unlock\\(\\$1\\)").
		WithArgs(migrationsAdvisoryLockID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	fsys := fstest.MapFS{
		"001_new.sql":                    &fstest.MapFile{Data: []byte("CREATE TABLE side_effect(id integer);")},
		"254_openai_cache_write_ttl.sql": &fstest.MapFile{Data: []byte("SELECT 254;")},
	}
	err = applyMigrationsFS(context.Background(), db, fsys)
	require.Error(t, err)
	require.Contains(t, err.Error(), "254_openai_cache_write_ttl.sql checksum mismatch")
	require.NoError(t, mock.ExpectationsWereMet())
}

// migrationReconciliationDSN names an isolated PostgreSQL instance for the
// four ledger scenarios (fresh, custom-history, production-history, upstream-
// history). It is opt-in: without SUB2API_MIGRATION_RECONCILIATION_DSN the
// test skips, and CI can point it at a disposable container.
func migrationReconciliationDSN(t *testing.T) string {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("SUB2API_MIGRATION_RECONCILIATION_DSN"))
	if dsn == "" {
		t.Skip("set SUB2API_MIGRATION_RECONCILIATION_DSN to run the isolated PostgreSQL migration scenarios")
	}
	return dsn
}

func openReconciliationDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestApplyMigrations_ReconciliationLedgerScenarios covers the four upgrade
// paths on real PostgreSQL: a fresh schema, custom history through 253,
// production history recorded under 254, and upstream history recorded under
// 250. The fixture uses the real migration runner against only the numbered
// reconciliation migrations, not a mocked runner or a synthetic SQL parser.
func TestApplyMigrations_ReconciliationLedgerScenarios(t *testing.T) {
	dsn := migrationReconciliationDSN(t)
	full := reconciliationMigrationFS(t, reconciliationMigrationNames...)

	t.Run("fresh install applies everything once", func(t *testing.T) {
		db := openReconciliationDB(t, dsn)
		require.NoError(t, execReconciliationReset(db))
		require.NoError(t, applyMigrationsFS(context.Background(), db, full))
		requireReconciliationColumns(t, db)
		require.NoError(t, applyMigrationsFS(context.Background(), db, full), "second run must be a no-op")
		var rows int
		require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&rows))
		require.Equal(t, len(reconciliationMigrationNames), rows, "each reconciliation migration file should have exactly one ledger row")
		var dupes int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM (SELECT filename FROM schema_migrations GROUP BY filename HAVING COUNT(*) > 1) d`).Scan(&dupes))
		require.Zero(t, dupes)
	})

	for _, scenario := range []struct {
		name    string
		applied []string
	}{
		{name: "custom history through 253 upgrades", applied: []string{
			"250_subscription_five_hour.sql", "251_service_card_ledger.sql", "252_service_card_snapshots.sql", "253_service_term_initialization.sql"}},
		{name: "existing production 254 ledger row remains unchanged", applied: []string{"254_openai_cache_write_ttl.sql"}},
		{name: "upstream history with cache migration recorded under 250 upgrades", applied: []string{"250_openai_cache_write_ttl.sql"}},
	} {
		scenario := scenario
		t.Run(scenario.name, func(t *testing.T) {
			db := openReconciliationDB(t, dsn)
			require.NoError(t, execReconciliationReset(db))
			require.NoError(t, applyMigrationsFS(context.Background(), db, reconciliationMigrationFS(t, scenario.applied...)))
			before := reconciliationLedger(t, db)

			require.NoError(t, applyMigrationsFS(context.Background(), db, full))
			requireReconciliationColumns(t, db)
			require.NoError(t, applyMigrationsFS(context.Background(), db, full), "second run must be a no-op")
			after := reconciliationLedger(t, db)
			require.Len(t, after, len(reconciliationMigrationNames))
			for name, checksum := range before {
				require.Equal(t, checksum, after[name], "recorded row %s must not be rewritten", name)
			}
		})
	}

	t.Run("corrupt production checksum prevents all new SQL", func(t *testing.T) {
		db := openReconciliationDB(t, dsn)
		require.NoError(t, execReconciliationReset(db))
		_, err := db.Exec(schemaMigrationsTableDDL)
		require.NoError(t, err)
		_, err = db.Exec(atlasSchemaRevisionsTableDDL)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO atlas_schema_revisions (version, description, type, hash) VALUES ('253', '253', 1, '')`)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO schema_migrations (filename, checksum) VALUES ('254_openai_cache_write_ttl.sql', 'tampered')`)
		require.NoError(t, err)

		err = applyMigrationsFS(context.Background(), db, full)
		require.Error(t, err)
		require.Contains(t, err.Error(), "254_openai_cache_write_ttl.sql checksum mismatch")
		var newLedgerRows int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE filename <> '254_openai_cache_write_ttl.sql'`).Scan(&newLedgerRows))
		require.Zero(t, newLedgerRows, "no migration may be applied before checksum preflight succeeds")
		var cacheColumn bool
		require.NoError(t, db.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='usage_logs' AND column_name='cache_creation_30m_tokens')`).Scan(&cacheColumn))
		require.False(t, cacheColumn, "cache-write SQL must not run before checksum preflight")
	})
}

var reconciliationMigrationNames = []string{
	"250_openai_cache_write_ttl.sql",
	"250_subscription_five_hour.sql",
	"251_service_card_ledger.sql",
	"252_service_card_snapshots.sql",
	"253_service_term_initialization.sql",
	"254_openai_cache_write_ttl.sql",
}

func reconciliationMigrationFS(t *testing.T, names ...string) fs.FS {
	t.Helper()
	files := make(fstest.MapFS, len(names))
	for _, name := range names {
		content, err := fs.ReadFile(migrations.FS, name)
		require.NoError(t, err, name)
		files[name] = &fstest.MapFile{Data: content}
	}
	return files
}

func reconciliationLedger(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query("SELECT filename, checksum FROM schema_migrations")
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, checksum string
		require.NoError(t, rows.Scan(&name, &checksum))
		out[name] = checksum
	}
	require.NoError(t, rows.Err())
	return out
}

func execReconciliationReset(db *sql.DB) error {
	for _, statement := range []string{
		"DROP SCHEMA public CASCADE",
		"CREATE SCHEMA public",
		"CREATE TABLE groups (id bigint PRIMARY KEY)",
		"CREATE TABLE user_subscriptions (id bigint PRIMARY KEY)",
		"CREATE TABLE accounts (id bigint PRIMARY KEY)",
		"CREATE TABLE api_keys (id bigint PRIMARY KEY)",
		"CREATE TABLE usage_logs (id bigint PRIMARY KEY)",
		"CREATE TABLE channel_model_pricing (id bigint PRIMARY KEY)",
		"CREATE TABLE channel_pricing_intervals (id bigint PRIMARY KEY)",
		"CREATE TABLE channel_account_stats_model_pricing (id bigint PRIMARY KEY)",
		"CREATE TABLE channel_account_stats_pricing_intervals (id bigint PRIMARY KEY)",
	} {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

func requireReconciliationColumns(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, column := range []struct{ table, name string }{
		{"groups", "five_hour_limit_usd"},
		{"user_subscriptions", "five_hour_window_start"},
		{"user_subscriptions", "service_term_initialized_at"},
		{"usage_logs", "cache_creation_30m_tokens"},
		{"usage_logs", "cache_creation_12h_tokens"},
		{"channel_model_pricing", "cache_write_12h_price"},
	} {
		var exists bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name=$1 AND column_name=$2)`, column.table, column.name).Scan(&exists), column)
		require.True(t, exists, "missing %s.%s after reconciliation migrations", column.table, column.name)
	}
	var cardsTable bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema='public' AND table_name='subscription_service_card_usage')`).Scan(&cardsTable))
	require.True(t, cardsTable, "service card ledger table missing")
}
