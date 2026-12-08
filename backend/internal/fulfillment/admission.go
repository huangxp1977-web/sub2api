package fulfillment

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// Admission is an opaque server-issued capability, not a wire input. Its card is
// evidence of available capacity only; settlement must select by BusinessAt.
type Admission struct {
	identity                        Identity
	key                             int64
	serverRequest, financialRequest string
	evaluatedAt, start, end         time.Time
	card                            int64
	state                           string
}

type admissionContextKey struct{}

type AdmissionQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// CaptureAdmission reads fresh ownership and one DB time in the same statement
// as verified coverage/capacity. Cached identities never establish ownership.
// An unproven window preserves native admission but cannot produce a capability.
func CaptureAdmission(ctx context.Context, db AdmissionQuerier, id Identity, key int64) (*Admission, error) {
	rows, err := db.QueryContext(ctx, `WITH t AS MATERIALIZED (SELECT clock_timestamp() AS at)
 SELECT t.at,cy.starts_at,cy.ends_at,c.card_account_id,s.state,
 EXISTS(SELECT 1 FROM public.user_subscriptions u JOIN public.api_keys k ON k.id=$4
 WHERE u.id=$2 AND u.user_id=$1 AND u.group_id=$3 AND u.deleted_at IS NULL AND u.status='active' AND u.starts_at<=t.at AND u.expires_at>t.at
 AND k.user_id=$1 AND k.group_id=$3 AND k.deleted_at IS NULL AND k.status='active' AND (k.expires_at IS NULL OR k.expires_at>t.at)) AS owned
 FROM t LEFT JOIN fulfillment_v1.shared_state s ON s.user_id=$1 AND s.subscription_id=$2
 LEFT JOIN fulfillment_v1.cycles cy ON cy.user_id=s.user_id AND cy.subscription_id=s.subscription_id AND cy.starts_at=s.cycle_start AND cy.group_id=$3
 AND cy.starts_at<=t.at AND cy.ends_at>t.at
 LEFT JOIN LATERAL (SELECT c.card_account_id FROM fulfillment_v1.cards c
 WHERE c.user_id=$1 AND c.subscription_id=$2 AND c.group_id=$3 AND c.effective_at<=t.at AND (c.service_expires_at IS NULL OR c.service_expires_at>t.at)
 AND COALESCE((SELECT sum(r.actual_cost) FROM fulfillment_v1.receipts r WHERE r.user_id=$1 AND r.subscription_id=$2 AND r.card_account_id=c.card_account_id AND r.cycle_start=cy.starts_at),0)<c.capacity
 ORDER BY c.ordinal,c.card_account_id LIMIT 1) c ON true
 WHERE cy.starts_at IS NULL OR (COALESCE(`+VerifiedCoverageSQL("0")+`,false)
 AND s.coverage->>'status'='complete' AND s.state<>'pending'
 AND (s.coverage->>'scope_start')::timestamptz=cy.starts_at AND (s.coverage->>'scope_end')::timestamptz=cy.ends_at
 AND (SELECT count(*) FROM fulfillment_v1.cycles x WHERE x.user_id=$1 AND x.subscription_id=$2 AND x.starts_at<=t.at AND x.ends_at>t.at)=1
 AND (SELECT count(*) FROM fulfillment_v1.receipts r WHERE r.user_id=$1 AND r.subscription_id=$2 AND r.cycle_start=cy.starts_at)=(s.coverage->>'receipt_count')::bigint+COALESCE((s.coverage->>'runtime_receipt_count')::bigint,0)
 AND (SELECT COALESCE(sum(r.actual_cost),0) FROM fulfillment_v1.receipts r WHERE r.user_id=$1 AND r.subscription_id=$2 AND r.cycle_start=cy.starts_at)=(s.coverage->>'receipt_actual')::numeric+COALESCE((s.coverage->>'runtime_receipt_actual')::numeric,0)
 AND NOT EXISTS(SELECT 1 FROM fulfillment_v1.exceptions p WHERE (p.detail->>'user_id')::bigint=$1 AND (p.detail->>'subscription_id')::bigint=$2 AND (p.detail->>'at')::timestamptz>=cy.starts_at AND (p.detail->>'at')::timestamptz<cy.ends_at))`, id.UserID, id.SubscriptionID, id.GroupID, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		// Coverage may be pending, but ownership must still be checked fresh.
		rows.Close()
		return captureOwnership(ctx, db, id, key)
	}
	var at time.Time
	var start, end sql.NullTime
	var card sql.NullInt64
	var state sql.NullString
	var owned bool
	if err := rows.Scan(&at, &start, &end, &card, &state, &owned); err != nil {
		return nil, err
	}
	if !owned {
		return nil, ErrConflict
	}
	if !start.Valid || !end.Valid {
		return nil, nil
	}
	if !card.Valid {
		return nil, ErrAdmissionExhausted
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	return &Admission{identity: id, key: key, serverRequest: hex.EncodeToString(nonce[:]), evaluatedAt: at, start: start.Time, end: end.Time, card: card.Int64, state: state.String}, rows.Err()
}

// This fallback intentionally checks ownership even when coverage cannot issue
// evidence. It does not upgrade missing coverage into a valid admission.
func captureOwnership(ctx context.Context, db AdmissionQuerier, id Identity, key int64) (*Admission, error) {
	rows, err := db.QueryContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.user_subscriptions u JOIN public.api_keys k ON k.id=$4 WHERE u.id=$2 AND u.user_id=$1 AND u.group_id=$3 AND u.deleted_at IS NULL AND u.status='active' AND u.starts_at<=clock_timestamp() AND u.expires_at>clock_timestamp() AND k.user_id=$1 AND k.group_id=$3 AND k.deleted_at IS NULL AND k.status='active' AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp()))`, id.UserID, id.SubscriptionID, id.GroupID, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var owned bool
	if !rows.Next() {
		return nil, ErrConflict
	}
	if err := rows.Scan(&owned); err != nil {
		return nil, err
	}
	if !owned {
		return nil, ErrConflict
	}
	return nil, rows.Err()
}

var ErrAdmissionExhausted = errors.New("verified fulfillment capacity exhausted")

func WithAdmission(ctx context.Context, a *Admission) context.Context {
	return context.WithValue(ctx, admissionContextKey{}, a)
}

func CopyAdmission(parent, base context.Context) context.Context {
	if parent == nil {
		return base
	}
	return WithAdmission(base, AdmissionFromContext(parent))
}

func AdmissionFromContext(ctx context.Context) *Admission {
	if ctx == nil {
		return nil
	}
	a, _ := ctx.Value(admissionContextKey{}).(*Admission)
	return a
}

// BindAdmission links the private server identity to the actual financial ID,
// including upstream/WS/forced IDs, without changing established dedup policy.
func BindAdmission(ctx context.Context, request string) *Admission {
	a := AdmissionFromContext(ctx)
	if a == nil || request == "" {
		return nil
	}
	bound := *a
	bound.financialRequest = request
	return &bound
}

// ManagedIdentity exposes only the original scope of a server-issued capability.
// A zero value is not proof; it retains the existing mismatched-pending policy.
func (a *Admission) ManagedIdentity() (Identity, bool) {
	if a == nil || a.serverRequest == "" {
		return Identity{}, false
	}
	return a.identity, true
}

func (a *Admission) BusinessAt() time.Time {
	if a == nil {
		return time.Time{}
	}
	return a.evaluatedAt
}

func (a *Admission) valid(id Identity, key int64, request string, at, start, end time.Time) bool {
	return a != nil && a.identity == id && a.key == key && a.serverRequest != "" && a.financialRequest == request && request != "" && a.card > 0 && a.state != "pending" && a.state != "" && !at.Before(a.evaluatedAt) && a.start.Equal(start) && a.end.Equal(end) && !at.Before(start) && at.Before(end)
}

func (a *Admission) evidence() string {
	if a == nil {
		return `{"status":"absent"}`
	}
	b, _ := json.Marshal(map[string]any{"status": "captured", "user_id": a.identity.UserID, "subscription_id": a.identity.SubscriptionID, "group_id": a.identity.GroupID, "api_key_id": a.key, "server_request_id": a.serverRequest, "financial_request_id": a.financialRequest, "evaluated_at": a.evaluatedAt, "cycle_start": a.start, "cycle_end": a.end, "card_account_id": a.card, "state": a.state})
	return string(b)
}
