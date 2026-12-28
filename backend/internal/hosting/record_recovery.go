package hosting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

const recordIntentReason = "recording_intent_v1"

// ErrRecordIntentMissing means exact-ID replay has no durable recording intent.
// Reconcile the checkpoint gap; do not retry with a newly selected card.
var ErrRecordIntentMissing = errors.New("hosting: recording intent missing; reconcile checkpoint gap")

func validRecordRecoveryScope(scope RequestWindowScope, id int64) bool {
	return id > 0 && scope.valid()
}

func usageLogScopeSQL(alias string, scope RequestWindowScope) (string, []any) {
	if scope.SubscriptionID != nil {
		return alias + `user_id=$2 AND ` + alias + `subscription_id=$3 AND ` + alias + `group_id=$4`,
			[]any{scope.UserID, *scope.SubscriptionID, scope.GroupID}
	}
	return alias + `user_id=$2 AND ` + alias + `group_id=$3 AND ` + alias + `subscription_id IS NULL AND ` + alias + `billing_type=$4`,
		[]any{scope.UserID, scope.GroupID, billingTypeHosting}
}

func recordIntentEvidence(id int64, frozen RequestAdmission) string {
	prefix := fmt.Sprintf("hosting_record_v1/%d/", id)
	if frozen == (RequestAdmission{}) {
		return prefix + "missing"
	}
	return fmt.Sprintf("%s%d/%s", prefix, frozen.CardID(), frozen.AdmittedAt().UTC().Format(time.RFC3339Nano))
}

func parseRecordIntent(scope RequestWindowScope, id int64, evidence string) (RequestAdmission, error) {
	if evidence == recordIntentEvidence(id, RequestAdmission{}) {
		return RequestAdmission{}, nil
	}
	parts := strings.SplitN(evidence, "/", 4)
	if len(parts) == 4 {
		cardID, cardErr := strconv.ParseInt(parts[2], 10, 64)
		at, timeErr := time.Parse(time.RFC3339Nano, parts[3])
		frozen := RequestAdmission{userID: scope.UserID, cardID: cardID, admittedAt: at}
		if cardErr == nil && timeErr == nil && frozen.Valid() && evidence == recordIntentEvidence(id, frozen) {
			return frozen, nil
		}
	}
	return RequestAdmission{}, fmt.Errorf("%w: invalid recording evidence for usage log %d", ErrAttributionConflict, id)
}

// Cross-expiry evidence must be exact at the precision of the DB clock.
// Never round a timestamp across an effective, expiry, or window boundary.
func canSettleAcrossExpiry(card Card, nativeAt time.Time, frozen RequestAdmission) bool {
	admittedAt := frozen.AdmittedAt()
	return frozen.Valid() && frozen.UserID() == card.UserID && frozen.CardID() == card.CardID &&
		admittedAt.Year() >= 1 && admittedAt.Year() <= 9999 && admittedAt.Nanosecond()%1000 == 0 &&
		ValidateCardInterval(card, admittedAt) == nil && card.ExpiresAt != nil && !nativeAt.Before(*card.ExpiresAt)
}

func validRecordCheckpoint(scope RequestWindowScope, id int64, frozen RequestAdmission) bool {
	return validRecordRecoveryScope(scope, id) &&
		(frozen == (RequestAdmission{}) || (frozen.Valid() && frozen.UserID() == scope.UserID))
}

const recordCheckpointTimeouts = `SET LOCAL statement_timeout = '100ms'; SET LOCAL lock_timeout = '25ms'`

// CheckpointCommittedUsage persists intent for an already committed native row.
// A commit error leaves the outcome uncertain; only exact-ID recovery from
// persisted intent is safe after that point.
func CheckpointCommittedUsage(ctx context.Context, db *sql.DB, scope RequestWindowScope, id int64, frozen RequestAdmission) error {
	if ctx == nil || db == nil || !validRecordCheckpoint(scope, id, frozen) {
		return fmt.Errorf("%w: invalid recording checkpoint input", ErrInvalidEvent)
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, recordCheckpointTimeouts+`; SET LOCAL synchronous_commit = on`); err != nil {
		return err
	}
	if err := insertRecordIntent(ctx, tx, scope, id, frozen); err != nil {
		return err
	}
	return tx.Commit()
}

// CheckpointNativeRecordUsage repeats native topology verification on the first
// post-commit write. The same snapshot validates the key and actual provider;
// never substitute a new card after a dispatch or scope change.
func CheckpointNativeRecordUsage(ctx context.Context, db *sql.DB, scope RequestWindowScope, id, keyID, accountID int64, frozen RequestAdmission) (RecordIdentityStatus, error) {
	if ctx == nil || db == nil || !validRecordCheckpoint(scope, id, frozen) {
		return "", fmt.Errorf("%w: invalid native checkpoint input", ErrInvalidEvent)
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, recordCheckpointTimeouts+`; SET LOCAL synchronous_commit = on`); err != nil {
		return "", err
	}
	status, _, err := RecordIdentity(ctx, tx, scope, keyID, accountID)
	if err != nil || status != RecordMatched {
		return status, err
	}
	var exact bool
	where, scopeArgs := usageLogScopeSQL("", scope)
	args := append(append([]any{id}, scopeArgs...), keyID, accountID)
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM public.usage_logs
		WHERE id=$1 AND `+where+` AND api_key_id=$5 AND account_id=$6)`,
		args...).Scan(&exact); err != nil {
		return "", err
	}
	if !exact {
		return RecordIdentityConflict, nil
	}
	if err := insertRecordIntent(ctx, tx, scope, id, frozen); err != nil {
		return "", err
	}
	return RecordMatched, tx.Commit()
}

// CheckpointSettledUsage retains the legacy savepoint behavior for compatibility
// tests. Runtime billing must use CheckpointCommittedUsage after commit instead.
func CheckpointSettledUsage(ctx context.Context, tx *sql.Tx, scope RequestWindowScope, id int64, frozen RequestAdmission) (err error) {
	if ctx == nil || tx == nil || !validRecordCheckpoint(scope, id, frozen) {
		return fmt.Errorf("%w: invalid recording checkpoint input", ErrInvalidEvent)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT hosting_record_intent`); err != nil {
		return fmt.Errorf("hosting: start recording savepoint: %w", err)
	}
	released := false
	defer func() {
		if released {
			return
		}
		if _, cleanupErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT hosting_record_intent`); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("hosting: roll back recording savepoint: %w", cleanupErr))
			return
		}
		if _, cleanupErr := tx.ExecContext(ctx, `RELEASE SAVEPOINT hosting_record_intent`); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("hosting: release rolled back recording savepoint: %w", cleanupErr))
		}
	}()

	var statementTimeout, lockTimeout string
	if err := tx.QueryRowContext(ctx, `SELECT current_setting('statement_timeout'), current_setting('lock_timeout')`).Scan(&statementTimeout, &lockTimeout); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, recordCheckpointTimeouts); err != nil {
		return err
	}
	if err := insertRecordIntent(ctx, tx, scope, id, frozen); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('statement_timeout',$1,true), set_config('lock_timeout',$2,true)`, statementTimeout, lockTimeout); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT hosting_record_intent`); err != nil {
		return err
	}
	released = true
	return nil
}

func insertRecordIntent(ctx context.Context, tx *sql.Tx, scope RequestWindowScope, id int64, frozen RequestAdmission) error {
	evidence := recordIntentEvidence(id, frozen)
	var storedID int64
	where, scopeArgs := usageLogScopeSQL("", scope)
	insertArgs := append(append([]any{id}, scopeArgs...), recordIntentReason, evidence)
	err := tx.QueryRowContext(ctx, `INSERT INTO hosting.usage_attribution (usage_log_id, status, pending_reason, evidence_ref)
		SELECT id, 'pending', $5, $6 FROM public.usage_logs
		WHERE id=$1 AND `+where+`
		ON CONFLICT (usage_log_id) DO NOTHING RETURNING usage_log_id`,
		insertArgs...).Scan(&storedID)
	if errors.Is(err, sql.ErrNoRows) {
		// Only the same authorized intent is an idempotent checkpoint.
		joinWhere, joinScopeArgs := usageLogScopeSQL("u.", scope)
		selectArgs := append(append([]any{id}, joinScopeArgs...), recordIntentReason, evidence)
		err = tx.QueryRowContext(ctx, `SELECT a.usage_log_id FROM hosting.usage_attribution a
			JOIN public.usage_logs u ON u.id=a.usage_log_id
			WHERE u.id=$1 AND `+joinWhere+`
			  AND a.status='pending' AND a.pending_reason=$5 AND a.evidence_ref=$6`,
			selectArgs...).Scan(&storedID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: cannot checkpoint usage log %d in authorized scope", ErrAttributionConflict, id)
		}
	}
	if err != nil {
		return fmt.Errorf("hosting: store recording intent: %w", err)
	}
	return nil
}

// RecoverSettledUsage replays a durable observation by exact native ID and an
// independently authorized tuple. It does not admit, price, select cards, or
// repair financial settlement. A failed attempt rolls back to the stored intent.
func RecoverSettledUsage(ctx context.Context, db *sql.DB, scope RequestWindowScope, id int64) (SettledUsageResult, error) {
	if ctx == nil || db == nil || !validRecordRecoveryScope(scope, id) {
		return SettledUsageResult{}, fmt.Errorf("%w: invalid recording recovery input", ErrInvalidEvent)
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	const maxAttempts = 3
	for attempt := 1; ; attempt++ {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return SettledUsageResult{}, err
		}
		var result SettledUsageResult
		if _, err = tx.ExecContext(ctx, `SET LOCAL statement_timeout = '400ms'; SET LOCAL lock_timeout = '100ms'`); err == nil {
			result, err = recoverSettledUsage(ctx, tx, scope, id)
		}
		if err == nil {
			// A commit error can leave the outcome uncertain; never retry it.
			if err := tx.Commit(); err != nil {
				_ = tx.Rollback()
				return SettledUsageResult{}, err
			}
			return result, nil
		}

		rollbackErr := tx.Rollback()
		var pqErr *pq.Error
		if attempt == maxAttempts || rollbackErr != nil || ctx.Err() != nil ||
			!errors.As(err, &pqErr) || pqErr.Code != "55P03" {
			return SettledUsageResult{}, err
		}
	}
}

func recoverSettledUsage(ctx context.Context, tx *sql.Tx, scope RequestWindowScope, id int64) (SettledUsageResult, error) {
	var nativeAt time.Time
	where, scopeArgs := usageLogScopeSQL("", scope)
	err := tx.QueryRowContext(ctx, `SELECT created_at FROM public.usage_logs
		WHERE id=$1 AND `+where+` FOR NO KEY UPDATE`,
		append([]any{id}, scopeArgs...)...).Scan(&nativeAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SettledUsageResult{}, fmt.Errorf("%w: native usage log not found in authorized scope", ErrInvalidEvent)
	}
	if err != nil {
		return SettledUsageResult{}, err
	}

	var status AttributionStatus
	var reason, evidence sql.NullString
	var cardID sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT status, pending_reason, evidence_ref, card_id
		FROM hosting.usage_attribution WHERE usage_log_id=$1 FOR UPDATE`, id).Scan(&status, &reason, &evidence, &cardID)
	if errors.Is(err, sql.ErrNoRows) {
		return SettledUsageResult{}, fmt.Errorf("%w: usage log %d", ErrRecordIntentMissing, id)
	}
	if err != nil {
		return SettledUsageResult{}, err
	}
	conflict := fmt.Errorf("%w: unrelated or conflicting attribution for usage log %d", ErrAttributionConflict, id)
	if !evidence.Valid || !strings.HasPrefix(evidence.String, "hosting_record_v1/") {
		return SettledUsageResult{}, conflict
	}
	frozen, err := parseRecordIntent(scope, id, evidence.String)
	if err != nil {
		return SettledUsageResult{}, err
	}
	if status == AttrAssigned {
		if !frozen.Valid() || !cardID.Valid || cardID.Int64 != frozen.CardID() || reason.Valid {
			return SettledUsageResult{}, conflict
		}
		return RecordSettledUsage(ctx, tx, scope, id, frozen)
	}
	if status != AttrPending || cardID.Valid || !reason.Valid || reason.String != recordIntentReason {
		return SettledUsageResult{}, conflict
	}

	if !frozen.Valid() {
		return SettledUsageResult{Status: AttrPending, PendingReason: "missing_frozen_admission"}, nil
	}
	card, err := lockSettledUsageCard(ctx, tx, scope.UserID, frozen.CardID())
	if err != nil {
		return SettledUsageResult{}, err
	}
	if err := ValidateCardInterval(card, frozen.AdmittedAt()); err != nil {
		return SettledUsageResult{}, fmt.Errorf("hosting: stored admission outside confirmed card term: %w", err)
	}
	if ValidateCardInterval(card, nativeAt) != nil && !canSettleAcrossExpiry(card, nativeAt, frozen) {
		return SettledUsageResult{Status: AttrPending, PendingReason: "native_usage_outside_frozen_card_term"}, nil
	}

	// Promote only the locked, exact checkpoint. This needs no DELETE grant
	// and never overwrites a historical assignment. If the existing database
	// guard rejects a late settlement, rollback preserves the checkpoint; do
	// not bypass the guard, change the source timestamp, or open a window.
	var changedID int64
	if scope.SubscriptionID == nil || canSettleAcrossExpiry(card, nativeAt, frozen) {
		err = tx.QueryRowContext(ctx, `UPDATE hosting.usage_attribution
			SET status='assigned', card_id=$4, pending_reason=NULL, assigned_at=transaction_timestamp(), usage_at=$5
			WHERE usage_log_id=$1 AND status='pending' AND pending_reason=$2 AND evidence_ref=$3
			  AND card_id IS NULL AND assigned_at IS NULL RETURNING usage_log_id`,
			id, recordIntentReason, evidence.String, card.CardID, frozen.AdmittedAt()).Scan(&changedID)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE hosting.usage_attribution
			SET status='assigned', card_id=$4, pending_reason=NULL, assigned_at=transaction_timestamp()
			WHERE usage_log_id=$1 AND status='pending' AND pending_reason=$2 AND evidence_ref=$3
			  AND card_id IS NULL AND assigned_at IS NULL RETURNING usage_log_id`,
			id, recordIntentReason, evidence.String, card.CardID).Scan(&changedID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return SettledUsageResult{}, conflict
	}
	if err != nil {
		return SettledUsageResult{}, err
	}
	return RecordSettledUsage(ctx, tx, scope, id, frozen)
}
