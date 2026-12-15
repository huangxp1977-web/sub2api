package fulfillment

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// LockRuntime precedes financial dedup, effects and usage insertion. Even missing
// entitlement evidence is serialized by a scope advisory lock; source ownership
// is locked only after entitlement and shared state.
func LockRuntime(ctx context.Context, tx *sql.Tx, id Identity, run *Runtime) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(4232001)`); err != nil {
		return err
	}
	var valid bool
	if err := tx.QueryRowContext(ctx, `SELECT input_hash=$2 AND evidence_hash=$3 AND highwater=0 FROM fulfillment_v1.runs WHERE run_id=$1`, run.RunID, run.BinarySHA, run.ContractSHA).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return ErrConflict
	}
	// Serialize a missing entitlement without taking the source ownership lock
	// ahead of entitlement/state. Hash collisions only add serialization.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('fulfillment:' || $1::text || ':' || $2::text,0))`, id.UserID, id.SubscriptionID); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT user_id FROM fulfillment_v1.entitlements WHERE user_id=$1 AND subscription_id=$2 AND group_id=$3 FOR UPDATE`, id.UserID, id.SubscriptionID, id.GroupID)
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = tx.QueryContext(ctx, `SELECT user_id FROM fulfillment_v1.shared_state WHERE user_id=$1 AND subscription_id=$2 FOR UPDATE`, id.UserID, id.SubscriptionID)
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var group int64
	if err = tx.QueryRowContext(ctx, `SELECT group_id FROM public.user_subscriptions WHERE id=$1 AND user_id=$2 FOR UPDATE`, id.SubscriptionID, id.UserID).Scan(&group); err != nil {
		return err
	}
	if group != id.GroupID {
		return ErrConflict
	}
	return nil
}

// PersistRuntime reads the immutable source, never recalculating prices or
// accepting a caller-supplied cycle. Missing evidence produces canonical pending.
// Managed repository commands require a nonempty RequestID and enforce source
// equality. Arbitrary nullable legacy request identities are outside this writer's
// boundary; receipts require NOT NULL, so do not invent an empty replacement.
func PersistRuntime(ctx context.Context, tx *sql.Tx, id Identity, usageID int64, run *Runtime, admissions ...*Admission) error {
	var admission *Admission
	if len(admissions) == 1 {
		admission = admissions[0]
	}
	var at time.Time
	var actual, total, request string
	var key, account, user int64
	var group, sub sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT user_id,group_id,subscription_id,api_key_id,account_id,request_id,created_at,actual_cost::text,total_cost::text FROM public.usage_logs WHERE id=$1 FOR UPDATE`, usageID).Scan(&user, &group, &sub, &key, &account, &request, &at, &actual, &total); err != nil {
		return err
	}
	if user != id.UserID || !group.Valid || group.Int64 != id.GroupID || (!sub.Valid || sub.Int64 != id.SubscriptionID) {
		return ErrConflict
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM fulfillment_v1.receipts WHERE usage_log_id=$1 UNION ALL SELECT 1 FROM fulfillment_v1.exceptions WHERE usage_log_id=$1)`, usageID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrConflict
	}
	reason := "inflight_cycle_unproven"
	var start, end time.Time
	provenCycle := false
	err := tx.QueryRowContext(ctx, `SELECT starts_at,ends_at FROM fulfillment_v1.cycles WHERE user_id=$1 AND subscription_id=$2 AND group_id=$3 AND starts_at<=$4 AND ends_at>$4 ORDER BY starts_at LIMIT 1`, id.UserID, id.SubscriptionID, id.GroupID, at).Scan(&start, &end)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var card int64
	if err == nil {
		// A second overlapping cycle is ambiguous, never choose one by ordering.
		var count int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM fulfillment_v1.cycles WHERE user_id=$1 AND subscription_id=$2 AND starts_at<=$3 AND ends_at>$3`, id.UserID, id.SubscriptionID, at).Scan(&count); err != nil {
			return err
		}
		complete := false
		if count != 1 {
			reason = "inflight_cycle_unproven"
		}
		if count == 1 {
			provenCycle = true
			err = tx.QueryRowContext(ctx, `SELECT COALESCE(`+VerifiedCoverageSQL("$5")+`,false) AND coverage->>'status'='complete' AND coverage->>'version'='1' AND (coverage->>'scope_start')::timestamptz=$3 AND (coverage->>'scope_end')::timestamptz=$4 AND coverage->>'pending_count'='0' AND coverage->>'source_count'=coverage->>'receipt_count' AND (coverage->>'source_actual')::numeric=(coverage->>'receipt_actual')::numeric AND state<>'pending' AND (SELECT count(*) FROM fulfillment_v1.receipts r WHERE r.user_id=$1 AND r.subscription_id=$2 AND r.cycle_start=$3)=(coverage->>'receipt_count')::bigint+COALESCE((coverage->>'runtime_receipt_count')::bigint,0) AND (SELECT COALESCE(sum(r.actual_cost),0) FROM fulfillment_v1.receipts r WHERE r.user_id=$1 AND r.subscription_id=$2 AND r.cycle_start=$3)=(coverage->>'receipt_actual')::numeric+COALESCE((coverage->>'runtime_receipt_actual')::numeric,0) FROM fulfillment_v1.shared_state s JOIN fulfillment_v1.cycles cy ON cy.user_id=s.user_id AND cy.subscription_id=s.subscription_id AND cy.starts_at=s.cycle_start WHERE s.user_id=$1 AND s.subscription_id=$2 AND s.cycle_start=$3`, id.UserID, id.SubscriptionID, start, end, usageID).Scan(&complete)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if count == 1 {
			reason = "coverage_pending"
		}
		if complete {
			var pending bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM fulfillment_v1.exceptions WHERE (detail->>'user_id')::bigint=$1 AND (detail->>'subscription_id')::bigint=$2 AND (detail->>'at')::timestamptz >= $3 AND (detail->>'at')::timestamptz < $4)`, id.UserID, id.SubscriptionID, start, end).Scan(&pending); err != nil {
				return err
			}
			reason = "earlier_unallocated_in_cycle"
			if !pending {
				reason = "inflight_no_capacity"
				err = tx.QueryRowContext(ctx, `SELECT c.card_account_id FROM fulfillment_v1.cards c WHERE c.user_id=$1 AND c.subscription_id=$2 AND c.group_id=$3 AND c.effective_at<=$4 AND (c.service_expires_at IS NULL OR c.service_expires_at>$4) AND COALESCE((SELECT sum(r.actual_cost) FROM fulfillment_v1.receipts r WHERE r.user_id=c.user_id AND r.subscription_id=c.subscription_id AND r.card_account_id=c.card_account_id AND r.cycle_start=$5),0)<c.capacity ORDER BY c.ordinal,c.card_account_id LIMIT 1`, id.UserID, id.SubscriptionID, id.GroupID, at, start).Scan(&card)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
		}
	}
	admissionStatus := "absent"
	trustedAdmission := admission.valid(id, key, request, at, start, end)
	if admission != nil {
		admissionStatus = "mismatched"
	}
	if trustedAdmission {
		admissionStatus = "verified"
	}
	if !trustedAdmission && card != 0 {
		card = 0
		reason = "admission_" + admissionStatus
	}
	if trustedAdmission && reason == "inflight_no_capacity" && card == 0 {
		reason = "legal_inflight_no_capacity"
	}
	if len(actual) > 0 && actual[0] == '-' {
		card = 0
		reason = "negative_cost_requires_review"
	}
	var written sql.Result
	if card == 0 {
		written, err = tx.ExecContext(ctx, `INSERT INTO fulfillment_v1.exceptions(run_id,usage_log_id,reason,detail) VALUES($1,$2,$3,jsonb_build_object('usage_log_id',$2::bigint,'user_id',$4::bigint,'subscription_id',$5::bigint,'group_id',$6::bigint,'actual',$7::text,'total',$8::text,'at',$9::timestamptz,'reason',$3::text,'api_key_id',$10::bigint,'request_id',$11::text,'routed_account_id',$12::bigint,'settled_at',clock_timestamp(),'admission_status',$13::text,'admission',$14::jsonb))`, run.RunID, usageID, reason, id.UserID, id.SubscriptionID, id.GroupID, actual, total, at, key, request, account, admissionStatus, admission.evidence())
	} else {
		written, err = tx.ExecContext(ctx, `INSERT INTO fulfillment_v1.receipts(usage_log_id,user_id,subscription_id,group_id,cycle_start,card_account_id,actual_cost,total_cost,api_key_id,request_id,routed_account_id,usage_at,settled_at,evidence,run_id) SELECT $1,$2,$3,$4,$5,$6,$7::numeric,$8::numeric,$9,$10,$11,$12,clock_timestamp(),jsonb_build_object('source','runtime:db328-r1','allocation','whole_request','admission_status',$14::text,'admission',$15::jsonb,'legal_inflight_overage',($16::boolean AND COALESCE((SELECT sum(actual_cost) FROM fulfillment_v1.receipts WHERE user_id=$2 AND subscription_id=$3 AND cycle_start=$5 AND card_account_id=$6),0)+$7::numeric>c.capacity),'overage_actual',GREATEST(0,COALESCE((SELECT sum(actual_cost) FROM fulfillment_v1.receipts WHERE user_id=$2 AND subscription_id=$3 AND cycle_start=$5 AND card_account_id=$6),0)+$7::numeric-c.capacity)::text),$13 FROM fulfillment_v1.cards c WHERE c.user_id=$2 AND c.subscription_id=$3 AND c.card_account_id=$6`, usageID, id.UserID, id.SubscriptionID, id.GroupID, start, card, actual, total, key, request, account, at, run.RunID, admissionStatus, admission.evidence(), trustedAdmission)
	}
	if err != nil {
		return err
	}
	affected, err := written.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrConflict
	}
	// Full canonical after image, including evidence and final-write timestamp.
	if _, err = tx.ExecContext(ctx, `INSERT INTO fulfillment_v1.changes(run_id,usage_log_id,after_row,after_pending) VALUES($1,$2,(SELECT to_jsonb(r) FROM fulfillment_v1.receipts r WHERE usage_log_id=$2),(SELECT to_jsonb(p) FROM fulfillment_v1.exceptions p WHERE usage_log_id=$2))`, run.RunID, usageID); err != nil {
		return err
	}
	if card == 0 {
		// Unknown and late cycles cannot invalidate the current verified window.
		// Preserve the frozen initialization proof; runtime evidence is separate.
		if !provenCycle {
			return nil
		} // Unknown cycle intentionally has no state target.
		var hasTarget bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM fulfillment_v1.shared_state WHERE user_id=$1 AND subscription_id=$2 AND cycle_start=$3)`, id.UserID, id.SubscriptionID, start).Scan(&hasTarget); err != nil {
			return err
		}
		if !hasTarget {
			return nil
		} // Absent or different current cycle: canonical pending only.
		written, err = tx.ExecContext(ctx, `UPDATE fulfillment_v1.shared_state SET state='pending',current_card_id=NULL,coverage=coverage || jsonb_build_object('runtime_pending_count',COALESCE((coverage->>'runtime_pending_count')::bigint,0)+1),highwater=GREATEST(highwater,$3),run_id=$4 WHERE user_id=$1 AND subscription_id=$2 AND cycle_start=$5`, id.UserID, id.SubscriptionID, usageID, run.RunID, start)
		return requireRuntimeUpdate(written, err)
	}
	// Historical allocation uses at; the live pointer uses one current DB time.
	var evaluatedAt time.Time
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&evaluatedAt); err != nil {
		return err
	}
	written, err = tx.ExecContext(ctx, `UPDATE fulfillment_v1.shared_state s SET current_card_id=(SELECT c.card_account_id FROM fulfillment_v1.cards c WHERE c.user_id=s.user_id AND c.subscription_id=s.subscription_id AND c.effective_at<=$4 AND (c.service_expires_at IS NULL OR c.service_expires_at>$4) AND COALESCE((SELECT sum(r.actual_cost) FROM fulfillment_v1.receipts r WHERE r.user_id=c.user_id AND r.subscription_id=c.subscription_id AND r.cycle_start=$3 AND r.card_account_id=c.card_account_id),0)<c.capacity ORDER BY c.ordinal,c.card_account_id LIMIT 1),coverage=s.coverage || jsonb_build_object('runtime_receipt_count',COALESCE((s.coverage->>'runtime_receipt_count')::bigint,0)+1,'runtime_receipt_actual',(COALESCE((s.coverage->>'runtime_receipt_actual')::numeric,0)+$7::numeric)::text),highwater=GREATEST(highwater,$5),run_id=$6 WHERE s.user_id=$1 AND s.subscription_id=$2 AND s.cycle_start=$3 AND s.coverage->>'status'='complete'`, id.UserID, id.SubscriptionID, start, evaluatedAt, usageID, run.RunID, actual)
	if err = requireRuntimeUpdate(written, err); err != nil {
		return err
	}
	written, err = tx.ExecContext(ctx, `UPDATE fulfillment_v1.shared_state SET state=CASE WHEN current_card_id IS NULL THEN 'exhausted' ELSE 'available' END WHERE user_id=$1 AND subscription_id=$2 AND cycle_start=$3 AND coverage->>'status'='complete'`, id.UserID, id.SubscriptionID, start)
	return requireRuntimeUpdate(written, err)
}

func requireRuntimeUpdate(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrConflict
	}
	return nil
}
