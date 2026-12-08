package fulfillment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// SQLStore is the regression-only storage-independent adapter. Runtime db328-r1
// uses LockRuntime/PersistRuntime in the financial repository's own sql.Tx.
// SQLStore implements only the legacy assigned-receipt test port.
// It is not a gateway entrypoint. Inflight usage without an eligible card must
// use the owner's pending-ledger policy before this adapter can be enabled.
// Original usage insertion, financial dedup and effects belong in Prepare;
// Prepare must use exactly the supplied transaction, never another connection.
type SQLStore struct {
	DB      *sql.DB
	RunID   string
	Prepare func(context.Context, *sql.Tx) error
}
type sqlTx struct {
	tx     *sql.Tx
	runID  string
	locked *Identity
}

func (s *SQLStore) WithinSettlement(ctx context.Context, fn func(Tx) error) error {
	if s == nil || s.DB == nil || s.RunID == "" || s.Prepare == nil {
		return ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(4232001)`); err != nil {
		return err
	}
	// Prepare is intentionally inside the transaction. Integration must claim
	// original dedup before invoking any effects and must never ignore its result.
	if err = s.Prepare(ctx, tx); err != nil {
		return err
	}
	if err = fn(&sqlTx{tx: tx, runID: s.RunID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (t *sqlTx) Lock(ctx context.Context, id Identity) error {
	var group int64
	// Lock the stable entitlement row, including when shared_state is absent.
	// Existing scope is validated against authoritative subscription ownership.
	err := t.tx.QueryRowContext(ctx, `SELECT e.group_id FROM fulfillment_v1.entitlements e
 JOIN public.user_subscriptions s ON s.id=e.subscription_id AND s.user_id=e.user_id AND s.group_id=e.group_id
 WHERE e.user_id=$1 AND e.subscription_id=$2 FOR UPDATE OF e`, id.UserID, id.SubscriptionID).Scan(&group)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnknown
	}
	if err != nil {
		return err
	}
	if group != id.GroupID {
		return ErrInvalid
	}
	t.locked = &id
	return nil
}
func (t *sqlTx) scope(id Identity) error {
	if t.locked == nil || *t.locked != id {
		return ErrInvalid
	}
	return nil
}

func (t *sqlTx) Find(ctx context.Context, usageID int64) (*Assignment, error) {
	if t.locked == nil {
		return nil, ErrInvalid
	}
	a := Assignment{}
	var start, end time.Time
	var settled sql.NullTime
	err := t.tx.QueryRowContext(ctx, `SELECT r.user_id,r.subscription_id,r.group_id,r.usage_log_id,r.api_key_id,r.routed_account_id,r.request_id,c.starts_at,c.ends_at,r.usage_at,r.settled_at,r.actual_cost::text,r.total_cost::text,r.card_account_id
 FROM fulfillment_v1.receipts r JOIN fulfillment_v1.cycles c ON c.user_id=r.user_id AND c.subscription_id=r.subscription_id AND c.starts_at=r.cycle_start WHERE r.usage_log_id=$1`, usageID).Scan(&a.Receipt.Identity.UserID, &a.Receipt.Identity.SubscriptionID, &a.Receipt.Identity.GroupID, &a.Receipt.UsageLogID, &a.Receipt.APIKeyID, &a.Receipt.ExecutedAccountID, &a.Receipt.RequestID, &start, &end, &a.Receipt.BusinessAt, &settled, &a.Receipt.ActualCost, &a.Receipt.TotalCost, &a.CardAccountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if a.Receipt.Identity != *t.locked {
		return nil, ErrConflict
	}
	a.Receipt.Period = Period{ID: SQLPeriodID(a.Receipt.Identity, start), Start: start, End: end}
	a.Receipt.SettledAt = settled.Time
	return &a, nil
}

// SQLPeriodID is a lossless public identifier for the owner's composite cycle PK.
func SQLPeriodID(id Identity, start time.Time) string {
	return fmt.Sprintf("%d:%d:%s", id.UserID, id.SubscriptionID, start.UTC().Format(time.RFC3339Nano))
}

func (t *sqlTx) Cards(ctx context.Context, id Identity, p Period) ([]Card, error) {
	if err := t.scope(id); err != nil {
		return nil, err
	}
	if p.ID != SQLPeriodID(id, p.Start) {
		return nil, ErrInvalid
	}
	var end time.Time
	err := t.tx.QueryRowContext(ctx, `SELECT ends_at FROM fulfillment_v1.cycles WHERE user_id=$1 AND subscription_id=$2 AND group_id=$3 AND starts_at=$4`, id.UserID, id.SubscriptionID, id.GroupID, p.Start).Scan(&end)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnknown
	}
	if err != nil {
		return nil, err
	}
	if !end.Equal(p.End) {
		return nil, ErrConflict
	}
	rows, err := t.tx.QueryContext(ctx, `SELECT c.card_account_id,c.ordinal,c.effective_at,c.service_expires_at,c.capacity::text,COALESCE(sum(r.actual_cost),0)::text,c.evidence
 FROM fulfillment_v1.cards c LEFT JOIN fulfillment_v1.receipts r ON r.user_id=c.user_id AND r.subscription_id=c.subscription_id AND r.card_account_id=c.card_account_id AND r.cycle_start=$4
 WHERE c.user_id=$1 AND c.subscription_id=$2 AND c.group_id=$3
 GROUP BY c.user_id,c.subscription_id,c.card_account_id ORDER BY c.ordinal,c.card_account_id`, id.UserID, id.SubscriptionID, id.GroupID, p.Start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Card{}
	for rows.Next() {
		var c Card
		var expiry sql.NullTime
		var evidence []byte
		if err = rows.Scan(&c.AccountID, &c.Order, &c.EffectiveAt, &expiry, &c.Capacity, &c.Used, &evidence); err != nil {
			return nil, err
		}
		if expiry.Valid {
			v := expiry.Time
			c.ServiceExpiresAt = &v
		}
		// No JSON key in db325-r1 certifies complete historical coverage. Fail closed:
		// this candidate must not derive completeness from evidence presence or state.
		c.EvidenceComplete = false
		if !json.Valid(evidence) {
			return nil, ErrInvalid
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (t *sqlTx) CommitAssignment(ctx context.Context, a Assignment) error {
	r := a.Receipt
	if err := t.scope(r.Identity); err != nil {
		return err
	}
	if err := validate(r); err != nil {
		return err
	}
	if a.CardAccountID <= 0 || r.Period.ID != SQLPeriodID(r.Identity, r.Period.Start) {
		return ErrInvalid
	}
	// Use the adapter's explicit timestamp. No NOW() substitution: db325-r1 does
	// not yet define capture of actual commit completion time.
	_, err := t.tx.ExecContext(ctx, `INSERT INTO fulfillment_v1.receipts(usage_log_id,user_id,subscription_id,group_id,cycle_start,card_account_id,actual_cost,total_cost,api_key_id,request_id,routed_account_id,usage_at,settled_at,evidence,run_id)
 VALUES($1,$2,$3,$4,$5,$6,$7::numeric,$8::numeric,$9,$10,$11,$12,$13,'{"source":"runtime_adapter_candidate"}'::jsonb,$14)`, r.UsageLogID, r.Identity.UserID, r.Identity.SubscriptionID, r.Identity.GroupID, r.Period.Start, a.CardAccountID, r.ActualCost, r.TotalCost, r.APIKeyID, r.RequestID, r.ExecutedAccountID, r.BusinessAt, r.SettledAt, t.runID)
	// shared_state mutation is deliberately withheld until DB owner freezes
	// initialization/coverage/pointer rules. This is not an enabled allocator.
	return err
}
