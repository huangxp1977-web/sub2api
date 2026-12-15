//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Opt-in, independently started disposable Postgres; no production DSN is accepted.
func TestClaudeSupplyStateDisposablePostgres(t *testing.T) {
	if os.Getenv("SUB2API_DISPOSABLE_SUPPLY_DB") != "1" {
		t.Skip("requires disposable PostgreSQL on /supply-pg/.s.PGSQL.5432")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", "host=/supply-pg port=5432 dbname=supply_fixture user=postgres sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	var fixture string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT marker FROM disposable_supply_fixture`).Scan(&fixture))
	require.Equal(t, "synthetic-only", fixture)
	require.NoError(t, ApplyMigrations(ctx, db))
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := NewSettingRepository(client)
	cfg := &config.Config{}
	cfg.JWT.Secret = "synthetic supply PostgreSQL fixture"
	settings := service.NewSettingService(repo, cfg)
	accountRepo := NewAccountRepository(client, db, nil)
	a := &service.Account{Name: "supply-postgres-fixture", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "synthetic-no-network"}}
	require.NoError(t, accountRepo.Create(ctx, a))
	a, err = accountRepo.GetByID(ctx, a.ID)
	require.NoError(t, err)
	st, err := settings.ClaudeSupplyStatus(ctx, a)
	require.NoError(t, err)
	require.Equal(t, "absent", st.State)
	require.NotEmpty(t, st.ReviewVersion)

	tryConcurrently := func(rev int64, operations ...bool) []error {
		start := make(chan struct{})
		out := make(chan error, len(operations))
		for _, enable := range operations {
			go func() {
				<-start
				out <- settings.SetClaudeSupplyEnabled(ctx, a, rev, enable, st.ReviewVersion, 10)
			}()
		}
		close(start)
		var errors []error
		for range operations {
			errors = append(errors, <-out)
		}
		return errors
	}
	for _, pair := range [][]error{tryConcurrently(0, true, true), tryConcurrently(1, false, false)} {
		success, conflicts := 0, 0
		for _, e := range pair {
			if e == nil {
				success++
			} else {
				require.Equal(t, "CLAUDE_SUPPLY_STATE_CONFLICT", infraerrors.Reason(e), "%v", e)
				conflicts++
			}
		}
		require.Equal(t, 1, success)
		require.Equal(t, 1, conflicts)
	}
	st, err = settings.ClaudeSupplyStatus(ctx, a)
	require.NoError(t, err)
	require.Equal(t, "disabled", st.State)
	require.EqualValues(t, 2, st.Revision)
	fresh, err := accountRepo.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.True(t, fresh.Schedulable, "supply disable must not stop ordinary scheduling")
	key := fmt.Sprintf("claude_supply_account:%d", a.ID)
	raw, err := repo.GetValue(ctx, key)
	require.NoError(t, err)
	require.NotContains(t, raw, `"expires_at"`)
	require.NotContains(t, raw, `"purpose"`)
	require.ErrorContains(t, settings.SetClaudeSupplyEnabled(ctx, a, 1, true, st.ReviewVersion, 10), "CLAUDE_SUPPLY_STATE_CONFLICT")
	require.NoError(t, settings.SetClaudeSupplyEnabled(ctx, a, 2, false, "", 10))
	unchanged, err := repo.GetValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, raw, unchanged)
	require.NoError(t, settings.SetClaudeSupplyEnabled(ctx, a, 2, true, st.ReviewVersion, 10))
	raw, err = repo.GetValue(ctx, key)
	require.NoError(t, err)
	var legacy map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &legacy))
	legacy["expires_at"] = time.Now().UTC().Add(time.Hour)
	legacy["purpose"] = "historical"
	legacyRaw, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, repo.Set(ctx, key, string(legacyRaw)))
	require.NoError(t, settings.SetClaudeSupplyEnabled(ctx, a, 3, true, st.ReviewVersion, 10))
	unchanged, err = repo.GetValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, string(legacyRaw), unchanged, "do not silently migrate an active legacy grant")
	legacy["expires_at"] = time.Now().UTC().Add(-time.Hour)
	legacyRaw, err = json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, repo.Set(ctx, key, string(legacyRaw)))
	require.ErrorContains(t, settings.SetClaudeSupplyEnabled(ctx, a, 3, true, st.ReviewVersion, 10), "CLAUDE_SUPPLY_STATE_CONFLICT")
	unchanged, err = repo.GetValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, string(legacyRaw), unchanged)
}
