package repository

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/hex"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/Wei-Shaw/sub2api/migrations"
	sqlmock "github.com/DATA-DOG/go-sqlmock"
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
		"250_subscription_five_hour.sql": "cab1e4fad538cce2ae842081bb8369be2531fbb5fc9cc1d100b2f4b3b3ec171c",
		"251_service_card_ledger.sql":     "f2a5a50736186258903a714d47df3f92e47ed477aabee0487edf44c0593d8374",
		"252_service_card_snapshots.sql": "124338a3c9b8444093ed25397bc4eb2d306d5eb30cd118315788bd0f36047cc7",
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
		"250_openai_cache_write_ttl.sql":  &fstest.MapFile{Data: []byte(cacheSQL)},
		"254_openai_cache_write_ttl.sql":  &fstest.MapFile{Data: []byte(cacheSQL)},
		"255_unrelated.sql":               &fstest.MapFile{Data: []byte("ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS later_column INTEGER;")},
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
