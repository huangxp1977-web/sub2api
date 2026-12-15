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
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestClaudeSupplyRollbackFixtureWrite(t *testing.T) {
	if os.Getenv("SUB2API_DISPOSABLE_SUPPLY_DB") != "1" {
		t.Skip("requires dedicated synthetic supply socket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := sql.Open("postgres", "host=/supply-pg port=5432 dbname=supply_fixture user=postgres sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	var marker string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT marker FROM disposable_supply_fixture`).Scan(&marker))
	require.Equal(t, "synthetic-only", marker)
	require.NoError(t, ApplyMigrations(ctx, db))
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := NewSettingRepository(client)
	cfg := &config.Config{}
	cfg.JWT.Secret = "synthetic release gates only"
	svc := service.NewSettingService(repo, cfg)
	accounts := NewAccountRepository(client, db, nil)
	_, err = db.ExecContext(ctx, `CREATE TABLE rollback_state_witness (kind text primary key, account bigint, value text)`)
	require.NoError(t, err)
	for _, kind := range []string{"enabled", "disabled", "revoked", "expired"} {
		t.Run(kind, func(t *testing.T) {
			a := &service.Account{Name: "synthetic-rollback-" + kind, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "synthetic-offline"}}
			require.NoError(t, accounts.Create(ctx, a))
			a, err = accounts.GetByID(ctx, a.ID)
			require.NoError(t, err)
			st, err := svc.ClaudeSupplyStatus(ctx, a)
			require.NoError(t, err)
			require.NoError(t, svc.SetClaudeSupplyEnabled(ctx, a, 0, true, st.ReviewVersion, 10))
			if kind == "disabled" {
				require.NoError(t, svc.SetClaudeSupplyEnabled(ctx, a, 1, false, st.ReviewVersion, 10))
			}
			key := fmt.Sprintf("claude_supply_account:%d", a.ID)
			raw, err := repo.GetValue(ctx, key)
			require.NoError(t, err)
			if kind == "revoked" || kind == "expired" {
				// Seed the pre-existing record shapes only in the throwaway DB.
				var row map[string]json.RawMessage
				require.NoError(t, json.Unmarshal([]byte(raw), &row))
				if kind == "revoked" {
					row["state"] = json.RawMessage(`"revoked"`)
				} else {
					row["expires_at"] = json.RawMessage(`"2000-01-01T00:00:00Z"`)
				}
				b, err := json.Marshal(row)
				require.NoError(t, err)
				raw = string(b)
				require.NoError(t, repo.Set(ctx, key, raw))
			}
			_, err = db.ExecContext(ctx, `INSERT INTO rollback_state_witness VALUES ($1,$2,$3)`, kind, a.ID, raw)
			require.NoError(t, err)
		})
	}
}
