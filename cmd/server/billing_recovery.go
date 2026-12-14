package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
)

// Explicit operator invocation only. DSN is an environment variable, never a
// command-line argument or output. Uses the original managed-scope environment.
func recoverUsageBilling() error {
	dsn := os.Getenv("USAGE_BILLING_RECOVERY_DSN")
	if dsn == "" {
		return fmt.Errorf("USAGE_BILLING_RECOVERY_DSN required")
	}
	db, e := sql.Open("postgres", dsn)
	if e != nil {
		return e
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	n, e := service.DefaultBillingJournal().Replay(ctx, repository.NewUsageBillingRepository(nil, db))
	fmt.Printf("billing recovery completed_events=%d\n", n)
	return e
}
