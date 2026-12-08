package fulfillment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"time"
)

// InitializationApproval is trusted cutover input, not an HTTP DTO. The caller
// must independently certify retention/opening, each card, and stopped/drained
// writers (including reserved usage IDs). This does not authenticate an operator
// or make privileged SQL tamper-proof. Nonzero opening requires a future reviewed
// per-card decomposition and is deliberately unsupported here.
type InitializationApproval struct {
	Identity                                         Identity
	CycleStart, CycleEnd                             time.Time
	Highwater                                        *int64
	RunID                                            string
	DrainReference, OpeningReference, CycleReference string
	OpeningActual                                    string
	// Independently certifies usage_at,usage_log_id as the historical serial
	// allocation order. Timestamps alone do not prove runtime settlement order.
	SerialOrderReference string
	Cards                map[int64]string
}

// VerifiedCoverageSQL is shared by admission, reader and writer. Aliases s and cy
// are the shared state and cycle. excludeUsage is a trusted SQL expression, never
// request input; only the writer excludes its newly inserted, not-yet-settled row.
// SHA256 is an integrity binding, NOT a secret signature. Exact current source,
// receipt, subscription, cycle and card facts are independently re-read.
func VerifiedCoverageSQL(excludeUsage string) string {
	return `(
 s.coverage->>'initializer_version'='1'
 AND s.coverage->>'status'='complete'
 AND s.coverage->>'initializer_digest'=encode(sha256(convert_to(s.coverage->>'initializer_payload','UTF8')),'hex')
 AND (s.coverage->>'initializer_payload')::jsonb = jsonb_build_object(
 'identity',jsonb_build_array(s.user_id,s.subscription_id,cy.group_id),
 'start',extract(epoch FROM cy.starts_at),'end',extract(epoch FROM cy.ends_at),'cycle_evidence',cy.evidence,
 'highwater',(s.coverage->>'source_highwater')::bigint,
 'run_id',s.coverage->>'run_id',
 'drain',s.coverage->>'drain_reference','opening',s.coverage->'opening_proof',
 'cards',s.coverage->'certified_cards',
 'source',` + frozenSourceSQL + `,
 'card_facts',` + cardFactsSQL + `,'receipts',` + frozenReceiptsSQL + `)
 AND s.coverage->>'drain_reference'<>''
 AND s.coverage->'opening_proof'->>'reference'<>''
 AND s.coverage->'opening_proof'->>'actual'='0'
 AND s.coverage->>'opening_actual'='0'
 AND ((s.coverage->>'source_count')::bigint=0 OR COALESCE(s.coverage->'opening_proof'->>'serial_order_reference','')<>'')
 AND s.coverage->>'cycle_reference'<>''
 AND (SELECT count(*) FROM fulfillment_v1.cards c WHERE c.user_id=s.user_id AND c.subscription_id=s.subscription_id)=(SELECT count(*) FROM jsonb_object_keys(s.coverage->'certified_cards'))
 AND (SELECT count(*) FROM fulfillment_v1.cards c WHERE c.user_id=s.user_id AND c.subscription_id=s.subscription_id)>0
 AND (s.coverage->>'source_count')::bigint=(SELECT count(*) FROM public.usage_logs u WHERE u.user_id=s.user_id AND u.subscription_id=s.subscription_id AND u.created_at>=cy.starts_at AND u.created_at<cy.ends_at AND u.id<=(s.coverage->>'source_highwater')::bigint)
 AND s.coverage->>'source_ids_sha256'=(SELECT encode(sha256(convert_to('[' || COALESCE(string_agg(u.id::text,',' ORDER BY u.id),'') || ']','UTF8')),'hex') FROM public.usage_logs u WHERE u.user_id=s.user_id AND u.subscription_id=s.subscription_id AND u.created_at>=cy.starts_at AND u.created_at<cy.ends_at AND u.id<=(s.coverage->>'source_highwater')::bigint)
 AND (s.coverage->>'source_actual')::numeric=(SELECT COALESCE(sum(u.actual_cost),0) FROM public.usage_logs u WHERE u.user_id=s.user_id AND u.subscription_id=s.subscription_id AND u.created_at>=cy.starts_at AND u.created_at<cy.ends_at AND u.id<=(s.coverage->>'source_highwater')::bigint)
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.receipts r LEFT JOIN fulfillment_v1.cards c ON c.user_id=r.user_id AND c.subscription_id=r.subscription_id AND c.card_account_id=r.card_account_id WHERE r.user_id=s.user_id AND r.subscription_id=s.subscription_id AND r.cycle_start=cy.starts_at AND (c.card_account_id IS NULL OR r.actual_cost<0 OR r.usage_at<c.effective_at OR (c.service_expires_at IS NOT NULL AND r.usage_at>=c.service_expires_at)))
 AND s.coverage->>'pending_count'='0'
 AND s.coverage->>'source_count'=s.coverage->>'receipt_count'
 AND (s.coverage->>'source_actual')::numeric=(s.coverage->>'receipt_actual')::numeric
 AND (s.coverage->>'scope_start')::timestamptz=cy.starts_at
 AND (s.coverage->>'scope_end')::timestamptz=cy.ends_at
 AND EXISTS(SELECT 1 FROM public.user_subscriptions us WHERE us.id=s.subscription_id AND us.user_id=s.user_id AND us.group_id=cy.group_id)
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.cards c WHERE c.user_id=s.user_id AND c.subscription_id=s.subscription_id AND (c.group_id<>cy.group_id OR COALESCE(s.coverage->'certified_cards'->>c.card_account_id::text,'')=''))
 AND NOT EXISTS(SELECT 1 FROM public.usage_logs u LEFT JOIN fulfillment_v1.receipts r ON r.usage_log_id=u.id
 WHERE u.user_id=s.user_id AND u.subscription_id=s.subscription_id AND u.created_at>=cy.starts_at AND u.created_at<cy.ends_at AND u.id<>` + excludeUsage + ` AND (r.usage_log_id IS NULL OR (` + sourceReceiptMatchSQL + `) IS NOT TRUE))
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.receipts r LEFT JOIN public.usage_logs u ON u.id=r.usage_log_id
 WHERE r.user_id=s.user_id AND r.subscription_id=s.subscription_id AND r.cycle_start=cy.starts_at AND (u.id IS NULL OR (` + sourceReceiptMatchSQL + `) IS NOT TRUE))
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.exceptions p JOIN public.usage_logs u ON u.id=p.usage_log_id WHERE u.user_id=s.user_id AND u.subscription_id=s.subscription_id AND u.created_at>=cy.starts_at AND u.created_at<cy.ends_at)
 )`
}

const sourceReceiptMatchSQL = `u.user_id=r.user_id AND u.subscription_id IS NOT DISTINCT FROM r.subscription_id AND u.group_id IS NOT DISTINCT FROM r.group_id AND r.group_id=cy.group_id AND r.cycle_start=cy.starts_at AND u.created_at>=cy.starts_at AND u.created_at<cy.ends_at AND u.created_at=r.usage_at AND u.actual_cost=r.actual_cost AND u.total_cost=r.total_cost AND u.api_key_id=r.api_key_id AND u.request_id IS NOT DISTINCT FROM r.request_id AND u.account_id=r.routed_account_id`

// Epoch numerics retain PostgreSQL microseconds and SQL NULL without depending
// on the connection TimeZone. Override every timestamptz in whole-row JSON;
// evidence JSON remains opaque and is compared exactly as stored.
const frozenSourceSQL = `(SELECT COALESCE(jsonb_agg(jsonb_build_array(u.id,u.user_id,u.subscription_id,u.group_id,u.api_key_id,u.request_id,u.account_id,extract(epoch FROM u.created_at),u.actual_cost,u.total_cost) ORDER BY u.id),'[]'::jsonb) FROM public.usage_logs u WHERE u.user_id=s.user_id AND u.subscription_id=s.subscription_id AND u.created_at>=cy.starts_at AND u.created_at<cy.ends_at AND u.id<=(s.coverage->>'source_highwater')::bigint)`
const frozenReceiptsSQL = `(SELECT COALESCE(jsonb_agg(to_jsonb(r) || jsonb_build_object('cycle_start',extract(epoch FROM r.cycle_start),'usage_at',extract(epoch FROM r.usage_at),'settled_at',extract(epoch FROM r.settled_at)) ORDER BY r.usage_log_id),'[]'::jsonb) FROM fulfillment_v1.receipts r WHERE r.user_id=s.user_id AND r.subscription_id=s.subscription_id AND r.cycle_start=cy.starts_at AND r.usage_log_id<=(s.coverage->>'source_highwater')::bigint)`
const cardFactsSQL = `(SELECT COALESCE(jsonb_agg(to_jsonb(c) || jsonb_build_object('effective_at',extract(epoch FROM c.effective_at),'service_expires_at',extract(epoch FROM c.service_expires_at)) ORDER BY c.ordinal,c.card_account_id),'[]'::jsonb) FROM fulfillment_v1.cards c WHERE c.user_id=s.user_id AND c.subscription_id=s.subscription_id)`

// verifyHistoricalAllocation replays whole requests, never splitting a threshold
// crossing. The caller independently certifies this order; settled_at (including
// NULL on historical receipts) is not treated as chronology evidence.
func verifyHistoricalAllocation(ctx context.Context, tx *sql.Tx, a InitializationApproval) error {
	type historicalCard struct {
		id             int64
		effective      time.Time
		expires        sql.NullTime
		capacity, used *big.Rat
	}
	cards := []historicalCard{}
	rows, err := tx.QueryContext(ctx, `SELECT card_account_id,effective_at,service_expires_at,capacity::text FROM fulfillment_v1.cards WHERE user_id=$1 AND subscription_id=$2 ORDER BY ordinal,card_account_id FOR UPDATE`, a.Identity.UserID, a.Identity.SubscriptionID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var c historicalCard
		var capacity string
		if err = rows.Scan(&c.id, &c.effective, &c.expires, &capacity); err != nil {
			rows.Close()
			return err
		}
		var ok bool
		c.capacity, ok = new(big.Rat).SetString(capacity)
		if !ok || c.capacity.Sign() <= 0 || a.Cards[c.id] == "" {
			rows.Close()
			return ErrConflict
		}
		c.used = new(big.Rat)
		cards = append(cards, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = tx.QueryContext(ctx, `SELECT usage_log_id,card_account_id,usage_at,actual_cost::text FROM fulfillment_v1.receipts WHERE user_id=$1 AND subscription_id=$2 AND cycle_start=$3 ORDER BY usage_at,usage_log_id FOR UPDATE`, a.Identity.UserID, a.Identity.SubscriptionID, a.CycleStart)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var usageID, assigned int64
		var at time.Time
		var actual string
		if err = rows.Scan(&usageID, &assigned, &at, &actual); err != nil {
			return err
		}
		cost, ok := new(big.Rat).SetString(actual)
		if !ok || cost.Sign() < 0 || at.Before(a.CycleStart) || !at.Before(a.CycleEnd) {
			return ErrConflict
		}
		selected := -1
		for i := range cards {
			c := &cards[i]
			if !at.Before(c.effective) && (!c.expires.Valid || at.Before(c.expires.Time)) && c.used.Cmp(c.capacity) < 0 {
				selected = i
				break
			}
		}
		if selected < 0 || cards[selected].id != assigned {
			return fmt.Errorf("historical usage %d violates serial whole-request allocation: %w", usageID, ErrConflict)
		}
		cards[selected].used.Add(cards[selected].used, cost)
	}
	return rows.Err()
}

// InitializeVerified owns a READ COMMITTED transaction and commits only a fully
// verified scope. Any failure leaves existing state untouched. No source prices,
// receipts, counters or schema are modified.
func InitializeVerified(ctx context.Context, db *sql.DB, a InitializationApproval) error {
	if db == nil || a.Highwater == nil || *a.Highwater < 0 || a.RunID == "" || a.DrainReference == "" || a.OpeningReference == "" || a.CycleReference == "" || a.OpeningActual != "0" || len(a.Cards) == 0 || !a.CycleEnd.After(a.CycleStart) {
		return fmt.Errorf("initialization requires independent drain/opening/cycle/card approval: %w", ErrInvalid)
	}
	for id, ref := range a.Cards {
		if id <= 0 || ref == "" {
			return ErrInvalid
		}
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(4232001)`); err != nil {
		return err
	}
	id := a.Identity
	var group int64
	if err = tx.QueryRowContext(ctx, `SELECT group_id FROM fulfillment_v1.entitlements WHERE user_id=$1 AND subscription_id=$2 FOR UPDATE`, id.UserID, id.SubscriptionID).Scan(&group); err != nil {
		return err
	}
	if group != id.GroupID {
		return ErrConflict
	}
	rows, err := tx.QueryContext(ctx, `SELECT user_id FROM fulfillment_v1.shared_state WHERE user_id=$1 AND subscription_id=$2 FOR UPDATE`, id.UserID, id.SubscriptionID)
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
	if err = tx.QueryRowContext(ctx, `SELECT group_id FROM public.user_subscriptions WHERE id=$1 AND user_id=$2 FOR UPDATE`, id.SubscriptionID, id.UserID).Scan(&group); err != nil {
		return err
	}
	if group != id.GroupID {
		return ErrConflict
	}
	var cycleEvidence []byte
	if err = tx.QueryRowContext(ctx, `SELECT evidence FROM fulfillment_v1.cycles WHERE user_id=$1 AND subscription_id=$2 AND group_id=$3 AND starts_at=$4 AND ends_at=$5 FOR UPDATE`, id.UserID, id.SubscriptionID, id.GroupID, a.CycleStart, a.CycleEnd).Scan(&cycleEvidence); err != nil {
		return err
	}
	var overlap int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM fulfillment_v1.cycles WHERE user_id=$1 AND subscription_id=$2 AND starts_at<$4 AND ends_at>$3`, id.UserID, id.SubscriptionID, a.CycleStart, a.CycleEnd).Scan(&overlap); err != nil {
		return err
	}
	if overlap != 1 {
		return ErrConflict
	}
	// Lock originals in ID order before canonical verification. Final delta below
	// still demands external drain: advisory locks cannot stop uncooperative SQL.
	rows, err = tx.QueryContext(ctx, `SELECT id FROM public.usage_logs WHERE user_id=$1 AND subscription_id=$2 AND created_at>=$3 AND created_at<$4 ORDER BY id FOR UPDATE`, id.UserID, id.SubscriptionID, a.CycleStart, a.CycleEnd)
	if err != nil {
		return err
	}
	ids := []int64{}
	for rows.Next() {
		var n int64
		if err = rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, n := range ids {
		if n > *a.Highwater {
			return fmt.Errorf("source advanced beyond supplied highwater; drain and repeat: %w", ErrConflict)
		}
	}
	if len(ids) > 0 && a.SerialOrderReference == "" {
		return fmt.Errorf("historical serial allocation order requires independent evidence: %w", ErrConflict)
	}
	if err = verifyHistoricalAllocation(ctx, tx, a); err != nil {
		return err
	}
	idsJSON, _ := json.Marshal(ids)
	idsHash := sha256.Sum256(idsJSON)
	opening := map[string]string{"actual": "0", "reference": a.OpeningReference, "serial_order_reference": a.SerialOrderReference}
	coverage := map[string]any{"version": 1, "status": "complete", "initializer_version": 1, "scope_start": a.CycleStart, "scope_end": a.CycleEnd, "source_highwater": *a.Highwater, "source_count": len(ids), "receipt_count": len(ids), "pending_count": 0, "source_actual": "0", "receipt_actual": "0", "opening_actual": "0", "opening_proof": opening, "source_ids_sha256": hex.EncodeToString(idsHash[:]), "run_id": a.RunID, "drain_reference": a.DrainReference, "certified_cards": a.Cards, "cycle_reference": a.CycleReference}
	raw, _ := json.Marshal(coverage)
	// Use a virtual state to build exactly the same proof the runtime revalidates.
	base := `WITH s AS (SELECT $1::bigint user_id,$2::bigint subscription_id,$3::jsonb coverage), cy AS (SELECT * FROM fulfillment_v1.cycles WHERE user_id=$1 AND subscription_id=$2 AND starts_at=$4) `
	var payload string
	if err = tx.QueryRowContext(ctx, base+`SELECT jsonb_build_object('identity',jsonb_build_array(s.user_id,s.subscription_id,cy.group_id),'start',extract(epoch FROM cy.starts_at),'end',extract(epoch FROM cy.ends_at),'cycle_evidence',cy.evidence,'highwater',(s.coverage->>'source_highwater')::bigint,'run_id',s.coverage->>'run_id','drain',s.coverage->>'drain_reference','opening',s.coverage->'opening_proof','cards',s.coverage->'certified_cards','source',`+frozenSourceSQL+`,'card_facts',`+cardFactsSQL+`,'receipts',`+frozenReceiptsSQL+`)::text FROM s,cy`, id.UserID, id.SubscriptionID, string(raw), a.CycleStart).Scan(&payload); err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(payload))
	coverage["initializer_payload"] = payload
	coverage["initializer_digest"] = hex.EncodeToString(hash[:])
	var actual string
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(sum(actual_cost),0)::text FROM public.usage_logs WHERE user_id=$1 AND subscription_id=$2 AND created_at>=$3 AND created_at<$4`, id.UserID, id.SubscriptionID, a.CycleStart, a.CycleEnd).Scan(&actual); err != nil {
		return err
	}
	coverage["source_actual"] = actual
	coverage["receipt_actual"] = actual
	raw, _ = json.Marshal(coverage)
	var valid bool
	if err = tx.QueryRowContext(ctx, base+`SELECT COALESCE(`+VerifiedCoverageSQL("0")+`,false) FROM s,cy`, id.UserID, id.SubscriptionID, string(raw), a.CycleStart).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("source/receipt/provenance verification failed: %w", ErrConflict)
	}
	var card sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT (SELECT c.card_account_id FROM fulfillment_v1.cards c WHERE c.user_id=$1 AND c.subscription_id=$2 AND c.effective_at<=clock_timestamp() AND (c.service_expires_at IS NULL OR c.service_expires_at>clock_timestamp()) AND COALESCE((SELECT sum(r.actual_cost) FROM fulfillment_v1.receipts r WHERE r.user_id=c.user_id AND r.subscription_id=c.subscription_id AND r.card_account_id=c.card_account_id AND r.cycle_start=$3),0)<c.capacity ORDER BY c.ordinal,c.card_account_id LIMIT 1)`, id.UserID, id.SubscriptionID, a.CycleStart).Scan(&card); err != nil {
		return err
	}
	state := "exhausted"
	if card.Valid {
		state = "available"
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO fulfillment_v1.shared_state(user_id,subscription_id,cycle_start,current_card_id,state,highwater,run_id,coverage) VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb || jsonb_build_object('verified_at',clock_timestamp())) ON CONFLICT(user_id,subscription_id) DO UPDATE SET cycle_start=EXCLUDED.cycle_start,current_card_id=EXCLUDED.current_card_id,state=EXCLUDED.state,highwater=EXCLUDED.highwater,run_id=EXCLUDED.run_id,coverage=EXCLUDED.coverage WHERE fulfillment_v1.shared_state.cycle_start<=EXCLUDED.cycle_start`, id.UserID, id.SubscriptionID, a.CycleStart, card, state, *a.Highwater, a.RunID, string(raw))
	if err = requireRuntimeUpdate(result, err); err != nil {
		return err
	}
	// A fresh READ COMMITTED statement catches additions/mutations since snapshot.
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(`+VerifiedCoverageSQL("0")+`,false) AND NOT EXISTS(SELECT 1 FROM public.usage_logs u WHERE u.user_id=s.user_id AND u.subscription_id=s.subscription_id AND u.created_at>=cy.starts_at AND u.created_at<cy.ends_at AND u.id>(s.coverage->>'source_highwater')::bigint) FROM fulfillment_v1.shared_state s JOIN fulfillment_v1.cycles cy ON cy.user_id=s.user_id AND cy.subscription_id=s.subscription_id AND cy.starts_at=s.cycle_start WHERE s.user_id=$1 AND s.subscription_id=$2`, id.UserID, id.SubscriptionID).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("final source delta/drift; drain and repeat: %w", ErrConflict)
	}
	return tx.Commit()
}
