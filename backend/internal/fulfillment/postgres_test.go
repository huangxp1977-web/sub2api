//go:build integration

package fulfillment

import (
	"context"
	"database/sql"
	"errors"
	_ "github.com/lib/pq"
	"os"
	"testing"
	"time"
)

func TestPostgresDB325Contract(t *testing.T) {
	dsn := os.Getenv("FULFILLMENT_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated FULFILLMENT_TEST_DSN required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err = db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	id := Identity{1, 2, 3}
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	p := Period{SQLPeriodID(id, start), start, start.Add(7 * 24 * time.Hour)}
	t.Run("LockValidatesGroupAndMissingEntitlement", func(t *testing.T) {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		s := sqlTx{tx: tx, runID: "probe"}
		if e = s.Lock(ctx, Identity{1, 2, 4}); !errors.Is(e, ErrInvalid) {
			t.Fatal(e)
		}
		if e = s.Lock(ctx, Identity{99, 2, 3}); !errors.Is(e, ErrUnknown) {
			t.Fatal(e)
		}
		if e = s.Lock(ctx, id); e != nil {
			t.Fatal(e)
		}
	})
	t.Run("PersistentFindAndExactAmounts", func(t *testing.T) {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		s := sqlTx{tx: tx, runID: "probe"}
		if e = s.Lock(ctx, id); e != nil {
			t.Fatal(e)
		}
		a, e := s.Find(ctx, 1)
		if e != nil || a == nil || a.CardAccountID != 32 || a.Receipt.ActualCost != "1.12345678901" || a.Receipt.Period.ID != p.ID {
			t.Fatal(a, e)
		}
		s.locked = &Identity{2, 6, 3}
		if _, e = s.Find(ctx, 1); !errors.Is(e, ErrConflict) {
			t.Fatal(e)
		}
	})
	t.Run("UnfrozenEvidenceCannotEnableCoverage", func(t *testing.T) {
		tx, e := db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		s := sqlTx{tx: tx, runID: "probe"}
		if e = s.Lock(ctx, id); e != nil {
			t.Fatal(e)
		}
		cards, e := s.Cards(ctx, id, p)
		if e != nil || len(cards) != 2 {
			t.Fatal(cards, e)
		}
		if cards[0].EvidenceComplete || cards[0].Used != "1.12345678901" || cards[1].Used != "0" {
			t.Fatal(cards)
		}
		q := p
		q.End = q.End.Add(time.Second)
		if _, e = s.Cards(ctx, id, q); !errors.Is(e, ErrConflict) {
			t.Fatal(e)
		}
	})
	t.Run("PrepareAndReceiptFailureRollbackTogether", func(t *testing.T) {
		sentinel := errors.New("injected failure")
		store := SQLStore{DB: db, RunID: "probe", Prepare: func(ctx context.Context, tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, `INSERT INTO usage_logs VALUES(999,1,3,2,10,'rollback',99,'2026-11-03Z',1,1)`)
			return e
		}}
		e := store.WithinSettlement(ctx, func(tx Tx) error {
			if e := tx.Lock(ctx, id); e != nil {
				return e
			}
			return sentinel
		})
		if !errors.Is(e, sentinel) {
			t.Fatal(e)
		}
		var n int
		if e = db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE id=999").Scan(&n); e != nil || n != 0 {
			t.Fatal(n, e)
		}
	})
	t.Run("PendingSettleRollsBackPrepareNotProductionReady", func(t *testing.T) {
		store := SQLStore{DB: db, RunID: "probe", Prepare: func(ctx context.Context, tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, `INSERT INTO usage_logs VALUES(998,1,3,2,10,'pending',99,'2026-11-03Z',1,1)`)
			return e
		}}
		_, e := Settle(ctx, &store, Receipt{Identity: id, UsageLogID: 998, APIKeyID: 10, ExecutedAccountID: 99, RequestID: "pending", Period: p, BusinessAt: start.Add(48 * time.Hour), SettledAt: time.Now(), ActualCost: "1", TotalCost: "1"})
		if !errors.Is(e, ErrUnknown) {
			t.Fatal(e)
		}
		var n int
		if e = db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE id=998").Scan(&n); e != nil || n != 0 {
			t.Fatal(n, e)
		}
	})
}
