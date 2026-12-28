package hosting

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Querier is the minimal database surface used by the hosting runtime.
// *ent.Client (raw driver surface) and *sql.DB satisfy it for reads and
// writes; tx-based operations use per-statement atomicity + CAS.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// queryRow scans the first row of a QueryContext result into dest; returns
// sql.ErrNoRows on empty.
func queryRow(ctx context.Context, q Querier, query string, dest []any, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if rows.Err() != nil {
			return rows.Err()
		}
		return sql.ErrNoRows
	}
	return rows.Scan(dest...)
}

// scanCard maps a hosting.card row.
func scanCard(s rowScanner) (Card, error) {
	var c Card
	var plan sql.NullString
	var expires sql.NullTime
	var boundAccount sql.NullInt64
	err := s.Scan(&c.CardID, &c.UserID, &c.Ordinal, &plan, &c.EffectiveAt, &expires, &c.EvidenceRef, &c.IsCurrent, &boundAccount)
	if plan.Valid {
		p := plan.String
		c.PlanCode = &p
	}
	if expires.Valid {
		e := expires.Time
		c.ExpiresAt = &e
	}
	if boundAccount.Valid {
		id := boundAccount.Int64
		c.BoundAccountID = &id
	}
	return c, err
}

type rowScanner interface {
	Scan(dest ...any) error
}

const cardColumns = `card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current, bound_account_id`

// CreateCard returns the stored card row. Idempotency follows spec 593
// 2.1.1.4: same business event key (evidence_ref) with same term values is a
// no-op returning the existing card; any value difference is a hard conflict,
// never a silent DO NOTHING.
func (r *Runtime) CreateCard(ctx context.Context, card Card) (Card, error) {
	if card.UserID <= 0 || card.Ordinal <= 0 || card.EffectiveAt.IsZero() || card.EvidenceRef == "" {
		return Card{}, fmt.Errorf("hosting create card: invalid required fields")
	}
	if card.ExpiresAt != nil && !card.ExpiresAt.After(card.EffectiveAt) {
		return Card{}, fmt.Errorf("hosting create card: expires_at must be after effective_at")
	}
	existing, err := r.CardByUserOrdinal(ctx, card.UserID, card.Ordinal)
	if err == nil {
		same := existing.EffectiveAt.Equal(card.EffectiveAt)
		if existing.ExpiresAt != nil && card.ExpiresAt != nil {
			same = same && existing.ExpiresAt.Equal(*card.ExpiresAt)
		} else if (existing.ExpiresAt == nil) != (card.ExpiresAt == nil) {
			same = false
		}
		if !same || existing.EvidenceRef != card.EvidenceRef {
			return Card{}, fmt.Errorf("%w: user=%d ordinal=%d event=%q", ErrAttributionConflict, card.UserID, card.Ordinal, card.EvidenceRef)
		}
		return existing, nil
	}
	if !errors.Is(err, ErrCardNotFound) {
		return Card{}, err
	}
	var plan any
	if card.PlanCode != nil {
		plan = *card.PlanCode
	}
	var boundAccount any
	if card.BoundAccountID != nil {
		boundAccount = *card.BoundAccountID
	}
	var id int64
	err = queryRow(ctx, r.qu,
		`INSERT INTO hosting.card (user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, bound_account_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING card_id`,
		[]any{&id}, card.UserID, card.Ordinal, plan, card.EffectiveAt, card.ExpiresAt, card.EvidenceRef, boundAccount)
	if err != nil {
		// Concurrent duplicate of the same business event: re-check idempotently.
		if strings.Contains(err.Error(), "duplicate key") {
			existing, e2 := r.CardByUserOrdinal(ctx, card.UserID, card.Ordinal)
			if e2 == nil && existing.EvidenceRef == card.EvidenceRef {
				return existing, nil
			}
		}
		return Card{}, fmt.Errorf("hosting create card insert: %w", err)
	}
	card.CardID = id
	return card, nil
}

// CardByID loads a card by identity.
func (r *Runtime) CardByID(ctx context.Context, cardID int64) (Card, error) {
	var c Card
	var plan sql.NullString
	var expires sql.NullTime
	var boundAccount sql.NullInt64
	err := queryRow(ctx, r.qu, `SELECT `+cardColumns+` FROM hosting.card WHERE card_id=$1`,
		[]any{&c.CardID, &c.UserID, &c.Ordinal, &plan, &c.EffectiveAt, &expires, &c.EvidenceRef, &c.IsCurrent, &boundAccount}, cardID)
	if plan.Valid {
		p := plan.String
		c.PlanCode = &p
	}
	if expires.Valid {
		e := expires.Time
		c.ExpiresAt = &e
	}
	if boundAccount.Valid {
		id := boundAccount.Int64
		c.BoundAccountID = &id
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Card{}, ErrCardNotFound
	}
	return c, err
}

// CardByUserOrdinal loads the user's card at the given ordinal.
func (r *Runtime) CardByUserOrdinal(ctx context.Context, userID int64, ordinal int) (Card, error) {
	return r.CardByIDForUser(ctx, userID, ordinal)
}

func (r *Runtime) CardByIDForUser(ctx context.Context, userID int64, ordinal int) (Card, error) {
	var c Card
	var plan sql.NullString
	var expires sql.NullTime
	var boundAccount sql.NullInt64
	err := queryRow(ctx, r.qu, `SELECT `+cardColumns+` FROM hosting.card WHERE user_id=$1 AND ordinal=$2`,
		[]any{&c.CardID, &c.UserID, &c.Ordinal, &plan, &c.EffectiveAt, &expires, &c.EvidenceRef, &c.IsCurrent, &boundAccount}, userID, ordinal)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Card{}, ErrCardNotFound
		}
		return Card{}, err
	}
	if plan.Valid {
		p := plan.String
		c.PlanCode = &p
	}
	if expires.Valid {
		e := expires.Time
		c.ExpiresAt = &e
	}
	if boundAccount.Valid {
		id := boundAccount.Int64
		c.BoundAccountID = &id
	}
	return c, nil
}

// HasAnyCardForBoundAccount reports whether any card (active or expired) is
// already bound to (userID, accountID). Used by account-assignment auto-sync so
// updating an account older than 1 month never mints duplicate expired cards.
func (r *Runtime) HasAnyCardForBoundAccount(ctx context.Context, userID, accountID int64) (bool, error) {
	var exists bool
	err := queryRow(ctx, r.qu,
		`SELECT EXISTS (SELECT 1 FROM hosting.card WHERE user_id=$1 AND bound_account_id=$2)`,
		[]any{&exists}, userID, accountID)
	return exists, err
}

// FindActiveCardByBoundAccount returns the latest unexpired card bound to accountID for userID, or nil if none exists.
func (r *Runtime) FindActiveCardByBoundAccount(ctx context.Context, userID, accountID int64, now time.Time) (*Card, error) {
	var c Card
	var plan sql.NullString
	var expires sql.NullTime
	var boundAccount sql.NullInt64
	err := queryRow(ctx, r.qu, `SELECT `+cardColumns+` FROM hosting.card
		WHERE user_id=$1 AND bound_account_id=$2 AND expires_at IS NOT NULL AND expires_at>$3
		ORDER BY ordinal DESC, card_id DESC LIMIT 1`,
		[]any{&c.CardID, &c.UserID, &c.Ordinal, &plan, &c.EffectiveAt, &expires, &c.EvidenceRef, &c.IsCurrent, &boundAccount},
		userID, accountID, now.UTC())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if plan.Valid {
		p := plan.String
		c.PlanCode = &p
	}
	if expires.Valid {
		e := expires.Time
		c.ExpiresAt = &e
	}
	if boundAccount.Valid {
		id := boundAccount.Int64
		c.BoundAccountID = &id
	}
	return &c, nil
}

// ListCards returns the user's cards ordered by ordinal (display contract).
func (r *Runtime) ListCards(ctx context.Context, userID int64) ([]Card, error) {
	rows, err := r.qu.QueryContext(ctx, `SELECT `+cardColumns+` FROM hosting.card WHERE user_id=$1 ORDER BY ordinal, card_id`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Card
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetCurrent marks the card as the customer's current position. The partial
// unique index guarantees at most one current card per user.
func (r *Runtime) SetCurrent(ctx context.Context, cardID int64, now time.Time, evidence string) error {
	var userID int64
	if err := queryRow(ctx, r.qu, `SELECT user_id FROM hosting.card WHERE card_id=$1`, []any{&userID}, cardID); err != nil {
		return err
	}
	if _, err := r.qu.ExecContext(ctx, `UPDATE hosting.card SET is_current=false WHERE user_id=$1`, userID); err != nil {
		return err
	}
	if _, err := r.qu.ExecContext(ctx, `UPDATE hosting.card SET is_current=true WHERE card_id=$1`, cardID); err != nil {
		return err
	}
	return nil
}

// ---- windows ----

const windowColumns = `window_id, card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref`

func scanWindow(s rowScanner) (CardWindow, error) {
	var w CardWindow
	var cap sql.NullFloat64
	err := s.Scan(&w.WindowID, &w.CardID, &w.WindowKind, &w.StartsAt, &w.EndsAt, &cap, &w.CoverageStatus, &w.EvidenceRef)
	if cap.Valid {
		c := cap.Float64
		w.CapacityUSD = &c
	}
	return w, err
}

// ErrNoWindow is returned when no window of the kind covers the time.
var ErrNoWindow = errors.New("hosting window not found")

// WindowAtTime returns the unique window of the given kind covering t for a
// card. Missing coverage returns ErrNoWindow.
func (r *Runtime) WindowAtTime(ctx context.Context, cardID int64, kind WindowKind, t time.Time) (CardWindow, error) {
	var w CardWindow
	var cap sql.NullFloat64
	err := queryRow(ctx, r.qu, `SELECT `+windowColumns+` FROM hosting.card_window
		WHERE card_id=$1 AND window_kind=$2 AND starts_at<=$3 AND ends_at>$3
		ORDER BY starts_at DESC LIMIT 1`,
		[]any{&w.WindowID, &w.CardID, &w.WindowKind, &w.StartsAt, &w.EndsAt, &cap, &w.CoverageStatus, &w.EvidenceRef},
		cardID, string(kind), t)
	if errors.Is(err, sql.ErrNoRows) {
		return CardWindow{}, ErrNoWindow
	}
	if cap.Valid {
		c := cap.Float64
		w.CapacityUSD = &c
	}
	return w, err
}

// LastWindowBefore returns the most recent started window of the kind whose
// starts_at <= t (used to continue the chain; nil when none exists).
func (r *Runtime) LastWindowBefore(ctx context.Context, cardID int64, kind WindowKind, t time.Time) (*CardWindow, error) {
	var w CardWindow
	var cap sql.NullFloat64
	err := queryRow(ctx, r.qu, `SELECT `+windowColumns+` FROM hosting.card_window
		WHERE card_id=$1 AND window_kind=$2 AND starts_at<=$3
		ORDER BY starts_at DESC LIMIT 1`,
		[]any{&w.WindowID, &w.CardID, &w.WindowKind, &w.StartsAt, &w.EndsAt, &cap, &w.CoverageStatus, &w.EvidenceRef},
		cardID, string(kind), t)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if cap.Valid {
		c := cap.Float64
		w.CapacityUSD = &c
	}
	return &w, nil
}

// InsertWindow inserts one window row with a pre-resolved capacity. Same
// boundary + same values returns ErrWindowAlreadySaved (idempotent); same
// boundary with a different value returns ErrWindowConflict (never silently
// overwrites).
func (r *Runtime) InsertWindow(ctx context.Context, w CardWindow) (int64, error) {
	var id int64
	err := queryRow(ctx, r.qu, `INSERT INTO hosting.card_window
		(card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref)
		VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING window_id`,
		[]any{&id}, w.CardID, string(w.WindowKind), w.StartsAt, w.EndsAt, w.CapacityUSD, string(w.CoverageStatus), w.EvidenceRef)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "exclusion") {
			existing, e2 := r.WindowAtTime(ctx, w.CardID, w.WindowKind, w.StartsAt)
			if e2 != nil {
				return 0, fmt.Errorf("%w: %v", ErrWindowConflict, err)
			}
			if existing.StartsAt.Equal(w.StartsAt) && existing.EndsAt.Equal(w.EndsAt) {
				sameCap := (existing.CapacityUSD == nil && w.CapacityUSD == nil) ||
					(existing.CapacityUSD != nil && w.CapacityUSD != nil && floatsEqual(*existing.CapacityUSD, *w.CapacityUSD))
				if sameCap {
					return existing.WindowID, ErrWindowAlreadySaved
				}
				return 0, fmt.Errorf("%w: capacity drift for existing window=%d", ErrWindowConflict, existing.WindowID)
			}
			return 0, fmt.Errorf("%w: %v", ErrWindowConflict, err)
		}
		return 0, err
	}
	return id, nil
}

func floatsEqual(a, b float64) bool {
	const eps = 1e-9
	return (a-b) < eps && (b-a) < eps
}

// Decode the canonical UTC format on the existing schema. The nested CASE
// protects the cast from malformed legacy evidence and impossible dates.
const recordEvidenceTimestamp = `CASE WHEN stamp_raw IS NOT NULL AND left(stamp_raw,4) <> '0000'
		AND substr(stamp_raw,9,2)::int BETWEEN 1 AND 31
		AND substr(stamp_raw,6,2)::int BETWEEN 1 AND 12 THEN
		CASE WHEN extract(month FROM (make_date(left(stamp_raw,4)::int, substr(stamp_raw,6,2)::int, 1)
			+ (substr(stamp_raw,9,2)::int-1))) = substr(stamp_raw,6,2)::int
		THEN (make_timestamp(left(stamp_raw,4)::int, substr(stamp_raw,6,2)::int,
			substr(stamp_raw,9,2)::int, substr(stamp_raw,12,2)::int,
			substr(stamp_raw,15,2)::int, substr(stamp_raw,18,2)::int)
			+ CASE WHEN length(stamp_raw)>20 THEN rpad(substr(stamp_raw,21,length(stamp_raw)-21),6,'0')::int ELSE 0 END
				* interval '1 microsecond') AT TIME ZONE interval '00:00' END END`

func recordEvidenceJoin(evidence string) string {
	return ` CROSS JOIN LATERAL (SELECT substring(` + evidence + ` COLLATE "C" FROM
		'^hosting_record_v1/[1-9][0-9]{0,18}/[1-9][0-9]{0,18}/([0-9]{4}-[0-9]{2}-[0-9]{2}T(?:[01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](?:[.][0-9]{0,5}[1-9])?Z)$') AS stamp_raw) stamp
		CROSS JOIN LATERAL (SELECT ` + recordEvidenceTimestamp + ` AS admitted_at) record_time`
}

func assignedUsageTime(evidence, usageAtExpr string) string {
	return `CASE WHEN c.card_id IS NOT NULL THEN
		CASE
			WHEN ` + usageAtExpr + ` IS NOT NULL
				AND isfinite(` + usageAtExpr + `)
				AND ` + usageAtExpr + `>=c.effective_at
				AND (c.expires_at IS NULL OR ` + usageAtExpr + `<c.expires_at)
			THEN ` + usageAtExpr + `::timestamptz
			WHEN ` + usageAtExpr + ` IS NULL
				AND u.created_at>=c.effective_at
				AND (c.expires_at IS NULL OR u.created_at<c.expires_at)
			THEN u.created_at::timestamptz
			WHEN ` + usageAtExpr + ` IS NULL
				AND u.id>0 AND c.card_id>0 AND u.group_id>0
				AND isfinite(u.created_at) AND isfinite(c.effective_at) AND isfinite(c.expires_at)
				AND u.created_at>=c.effective_at
				AND left(` + evidence + `, length('hosting_record_v1/' || u.id || '/' || c.card_id || '/')) COLLATE "C"
					= 'hosting_record_v1/' || u.id || '/' || c.card_id || '/'
				AND record_time.admitted_at>=c.effective_at AND record_time.admitted_at<c.expires_at
			THEN record_time.admitted_at
		END
	END`
}

// NULL usage_at cannot prove spend and remains visible at native time.
var assignedUsageJoin = `
	LEFT JOIN hosting.usage_attribution a ON a.usage_log_id=u.id AND a.status='assigned'
	LEFT JOIN hosting.card c ON c.card_id=a.card_id AND c.user_id=u.user_id` + recordEvidenceJoin("a.evidence_ref") +
	` CROSS JOIN LATERAL (SELECT ` + assignedUsageTime("a.evidence_ref", "a.usage_at") + ` AS usage_at) t`

// windowUsageRows binds card, owner, start and end at $1..$4; scoped reads
// also bind nullable subscription and group at $5..$6. The spend-only caller
// derives the owner from the card in the same statement. amountField is
// allowlisted by the callers; only static SQL fragments vary by read mode.
// Native scans include only hosting-scoped rows (billing_type=2 or rows already
// referenced by hosting.usage_attribution) so multi-group users cannot self-lock
// on standard or subscription traffic.
func windowUsageRows(amountField string, scoped, assignedOnly bool) string {
	ownerScope := `u.user_id=$2::bigint`
	if scoped {
		ownerScope += ` AND (($5::bigint IS NULL AND u.subscription_id IS NULL)
			OR ($5::bigint IS NOT NULL AND (u.subscription_id=$5::bigint OR u.subscription_id IS NULL)))
			AND (u.group_id=$6::bigint OR u.group_id IS NULL)`
	}
	const hostingScopeFilter = ` AND (u.billing_type = 2 OR a.usage_log_id IS NOT NULL OR EXISTS (SELECT 1 FROM hosting.usage_attribution ua WHERE ua.usage_log_id = u.id))`
	const evidenceRange = `left(a.evidence_ref, 18) COLLATE "C" = 'hosting_record_v1/'
			AND record_time.admitted_at>=$3::timestamptz
			AND record_time.admitted_at<$4::timestamptz`
	const usageAtRange = `a.usage_at IS NOT NULL
			AND a.usage_at>=$3::timestamptz
			AND a.usage_at<$4::timestamptz`
	var lateEvidence, nativeCard string
	if assignedOnly {
		ownerScope = `u.user_id=COALESCE($2::bigint, (SELECT user_id FROM hosting.card WHERE card_id=$1::bigint))`
		nativeCard = ` AND a.card_id=$1::bigint`
		lateEvidence = `SELECT a.usage_log_id, a.card_id, a.evidence_ref, a.usage_at, true AS assigned
			FROM hosting.usage_attribution a` + recordEvidenceJoin("a.evidence_ref") + `
			WHERE a.status='assigned' AND a.usage_at IS NULL AND ` + evidenceRange + nativeCard + `
		UNION ALL
		SELECT a.usage_log_id, a.card_id, a.evidence_ref, a.usage_at, true AS assigned
			FROM hosting.usage_attribution a
			WHERE a.status='assigned' AND ` + usageAtRange + nativeCard
	} else {
		// Every owned card can prove coverage, but a pending checkpoint proves no spend.
		// Keep each lateral probe keyed by the owner card rather than flattening it
		// into a join that can start from the global evidence range.
		lateEvidence = `WITH owner_cards AS (
			SELECT card_id FROM hosting.card WHERE user_id=$2::bigint
		)
		SELECT e.usage_log_id, oc.card_id, e.evidence_ref, e.usage_at, true AS assigned
		FROM owner_cards oc CROSS JOIN LATERAL (
			SELECT a.usage_log_id, a.evidence_ref, a.usage_at FROM hosting.usage_attribution a` + recordEvidenceJoin("a.evidence_ref") + `
			WHERE a.status='assigned' AND a.card_id=oc.card_id AND a.usage_at IS NULL AND ` + evidenceRange + `
			OFFSET 0
		) e
		UNION ALL
		SELECT e.usage_log_id, oc.card_id, e.evidence_ref, e.usage_at, true AS assigned
		FROM owner_cards oc CROSS JOIN LATERAL (
			SELECT a.usage_log_id, a.evidence_ref, a.usage_at FROM hosting.usage_attribution a
			WHERE a.status='assigned' AND a.card_id=oc.card_id AND ` + usageAtRange + `
			OFFSET 0
		) e
		UNION ALL
		SELECT e.usage_log_id, oc.card_id, e.evidence_ref, NULL::timestamptz AS usage_at, false AS assigned
		FROM owner_cards oc CROSS JOIN LATERAL (
			SELECT a.usage_log_id, a.evidence_ref FROM hosting.usage_attribution a` + recordEvidenceJoin("a.evidence_ref") + `
			WHERE a.status='pending' AND a.pending_reason='` + recordIntentReason + `'
				AND a.card_id IS NULL AND a.assigned_at IS NULL
				AND split_part(a.evidence_ref, '/', 3) COLLATE "C" = oc.card_id::text AND ` + evidenceRange + `
			OFFSET 0
		) e`
	}

	// Use native time for missing/invalid assignments; for a valid assignment
	// use effective time even if it moves the row out of this native window.
	// Arm 2 is strictly disjoint from arm 1's [$3, $4) native window:
	// legacy hosting_record_v1 rows still require u.created_at>=$4 and
	// u.created_at>=c.expires_at, while explicit usage_at rows cover any
	// native timestamp outside [$3, $4) (both cross-expiry/late settlements
	// and aligned-forward rows whose created_at < $3).
	return `SELECT c.card_id AS card_id, c.expires_at AS expires_at,
			u.subscription_id AS subscription_id, u.group_id AS group_id,
			u.` + amountField + ` AS amount, t.usage_at IS NOT NULL AS assigned
		FROM public.usage_logs u` + assignedUsageJoin + `
		WHERE u.created_at>=$3::timestamptz AND u.created_at<$4::timestamptz
			AND ` + ownerScope + nativeCard + hostingScopeFilter + `
			AND (t.usage_at IS NULL OR (t.usage_at>=$3::timestamptz AND t.usage_at<$4::timestamptz))
		UNION ALL
		SELECT CASE WHEN e.assigned THEN c.card_id END, c.expires_at, u.subscription_id, u.group_id,
			CASE WHEN e.assigned THEN u.` + amountField + ` END, e.assigned
		FROM (` + lateEvidence + `) AS e
		JOIN public.usage_logs u ON u.id=e.usage_log_id
		JOIN hosting.card c ON c.card_id=e.card_id AND c.user_id=u.user_id` + recordEvidenceJoin("e.evidence_ref") + `
		WHERE ((u.created_at>=$4::timestamptz AND u.created_at>=c.expires_at) OR (e.usage_at IS NOT NULL AND (u.created_at<$3::timestamptz OR u.created_at>=$4::timestamptz))) AND ` + ownerScope + `
			AND (` + assignedUsageTime("e.evidence_ref", "e.usage_at") + `) IS NOT NULL`
}

// WindowUsed returns the same-origin attributed usage within the window:
// SUM(usage_logs.<amount field>) over valid assignments to the card with
// effective usage time in [starts_at, ends_at). The amount field is a
// fixed parameter at call time; capacity_usd and used must use the same
// field (spec 593 9.2.3).
func (r *Runtime) WindowUsed(ctx context.Context, cardID int64, startsAt, endsAt time.Time, amountField string) (float64, error) {
	if amountField != "actual_cost" && amountField != "total_cost" {
		return 0, fmt.Errorf("hosting window used: invalid amount field %q", amountField)
	}
	var used float64
	err := queryRow(ctx, r.qu, `SELECT COALESCE(SUM(w.amount),0) FROM (`+windowUsageRows(amountField, false, true)+`) AS w
		WHERE w.assigned`, []any{&used}, cardID, nil, startsAt, endsAt)
	return used, err
}

// ---- attribution ----

// assignAttributionWithUsageAt writes an assigned attribution row with an
// explicit effective usage_at timestamp so cross-expiry settlements remain
// bound to the card in which the request was admitted.
func (r *Runtime) assignAttributionWithUsageAt(ctx context.Context, usageLogID int64, card Card, usageAt time.Time, evidence string, assignedAt time.Time) error {
	if err := ValidateAttributionGuard(card.UserID, usageAt, card); err != nil {
		return err
	}
	if _, err := r.qu.ExecContext(ctx, `INSERT INTO hosting.usage_attribution
		(usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at, usage_at)
		VALUES ($1,$2,'assigned',NULL,$3,$4,$5) ON CONFLICT (usage_log_id) DO NOTHING`,
		usageLogID, card.CardID, evidence, assignedAt, usageAt); err != nil {
		return err
	}
	return r.verifyAssignedAttribution(ctx, usageLogID, card.CardID)
}

func (r *Runtime) verifyAssignedAttribution(ctx context.Context, usageLogID, cardID int64) error {
	// Re-read to detect drift (batch replay wrote a different card).
	var gotCard sql.NullInt64
	var status string
	if err := queryRow(ctx, r.qu, `SELECT card_id, status FROM hosting.usage_attribution WHERE usage_log_id=$1`,
		[]any{&gotCard, &status}, usageLogID); err != nil {
		return err
	}
	if status != string(AttrAssigned) || !gotCard.Valid || gotCard.Int64 != cardID {
		return fmt.Errorf("%w: usage_log=%d already owned by card=%v status=%s", ErrAttributionConflict, usageLogID, gotCard.Int64, status)
	}
	return nil
}

// AssignAttribution writes an assigned attribution row. On conflict the
// existing row must carry identical card_id / status, otherwise conflict.
func (r *Runtime) AssignAttribution(ctx context.Context, usageLogID int64, card Card, usageAt time.Time, evidence string, assignedAt time.Time) error {
	if err := ValidateAttributionGuard(card.UserID, usageAt, card); err != nil {
		return err
	}
	if _, err := r.qu.ExecContext(ctx, `INSERT INTO hosting.usage_attribution
		(usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at)
		VALUES ($1,$2,'assigned',NULL,$3,$4) ON CONFLICT (usage_log_id) DO NOTHING`,
		usageLogID, card.CardID, evidence, assignedAt); err != nil {
		return err
	}
	return r.verifyAssignedAttribution(ctx, usageLogID, card.CardID)
}

// PendingAttribution writes a pending reason without a card.
func (r *Runtime) PendingAttribution(ctx context.Context, usageLogID int64, reason, evidence string) error {
	if _, err := r.qu.ExecContext(ctx, `INSERT INTO hosting.usage_attribution
		(usage_log_id, card_id, status, pending_reason, evidence_ref, assigned_at)
		VALUES ($1,NULL,'pending',$2,$3,NULL) ON CONFLICT (usage_log_id) DO NOTHING`,
		usageLogID, reason, evidence); err != nil {
		return err
	}
	return nil
}

// AttributionForLog returns cardID + usage time when the log is assigned.
func (r *Runtime) AttributionForLog(ctx context.Context, usageLogID int64) (int64, time.Time, error) {
	var cardID int64
	var createdAt time.Time
	err := queryRow(ctx, r.qu, `SELECT a.card_id, t.usage_at FROM public.usage_logs u`+assignedUsageJoin+`
		WHERE u.id=$1 AND t.usage_at IS NOT NULL`, []any{&cardID, &createdAt}, usageLogID)
	return cardID, createdAt, err
}

// ---- policy ----

// settingsKey is the append-only quota policy list under public.settings.
const settingsKey = "hosting_quota_policy_v1"

const settingsValueLimit = 65536 // settings.value is text; guard against unbounded growth

// ListPolicyVersions reads the append-only version list (oldest first).
func (r *Runtime) ListPolicyVersions(ctx context.Context) ([]PolicyVersion, error) {
	var raw string
	err := queryRow(ctx, r.qu, `SELECT value FROM public.settings WHERE key=$1`, []any{&raw}, settingsKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []PolicyVersion
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("hosting policy decode: %w", err)
	}
	return out, nil
}

// PublishPolicy appends a new version atomically (spec 593 5.2) using
// optimistic CAS on the settings value: another concurrent publish with a
// stale read fails and the caller retries. published_at is the DB clock.
func (r *Runtime) PublishPolicy(ctx context.Context, v PolicyVersion) (PolicyVersion, error) {
	v.PlanCode = strings.ToLower(strings.TrimSpace(v.PlanCode))
	if v.PlanCode == "" {
		v.PlanCode = "default"
	}
	if v.Capacity5hUSD <= 0 || v.Capacity7dUSD <= 0 {
		return PolicyVersion{}, fmt.Errorf("hosting publish: capacities must be positive")
	}
	if v.EffectiveAt.IsZero() || v.PublishedBy == "" || v.EvidenceRef == "" {
		return PolicyVersion{}, fmt.Errorf("hosting publish: effective_at/published_by/evidence_ref required")
	}
	for attempt := 0; attempt < 3; attempt++ {
		var raw string
		readErr := queryRow(ctx, r.qu, `SELECT value FROM public.settings WHERE key=$1`, []any{&raw}, settingsKey)
		if readErr != nil && !errors.Is(readErr, sql.ErrNoRows) {
			return PolicyVersion{}, readErr
		}
		var list []PolicyVersion
		if readErr == nil && strings.TrimSpace(raw) != "" {
			if err := json.Unmarshal([]byte(raw), &list); err != nil {
				return PolicyVersion{}, err
			}
		}
		next := int64(1)
		if len(list) > 0 {
			next = list[len(list)-1].PolicyID + 1
		}
		v.PolicyID = next
		var published time.Time
		if err := queryRow(ctx, r.qu, `SELECT transaction_timestamp()`, []any{&published}); err != nil {
			return PolicyVersion{}, err
		}
		v.PublishedAt = published
		list = append(list, v)
		blob, err := json.Marshal(list)
		if err != nil {
			return PolicyVersion{}, err
		}
		if len(blob) > settingsValueLimit {
			return PolicyVersion{}, fmt.Errorf("hosting publish: settings value would exceed %d bytes", settingsValueLimit)
		}
		var res sql.Result
		if readErr == nil {
			res, err = r.qu.ExecContext(ctx, `UPDATE public.settings SET value=$2, updated_at=$3 WHERE key=$1 AND value=$4`,
				settingsKey, string(blob), published, raw)
		} else {
			res, err = r.qu.ExecContext(ctx, `INSERT INTO public.settings (key, value, updated_at) VALUES ($1,$2,$3)`,
				settingsKey, string(blob), published)
		}
		if err != nil {
			return PolicyVersion{}, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return PolicyVersion{}, err
		}
		if n == 1 {
			return v, nil
		}
		// Stale read; loop retries.
	}
	return PolicyVersion{}, fmt.Errorf("hosting publish: concurrent modification retries exhausted")
}

func validPolicyCapacity(v float64) bool {
	return finiteWindowAmount(v) && v >= 0.00000000005 && v < 1e10
}

func selectBestPolicy(versions []PolicyVersion, planCode string, startsAt, observedAt time.Time) (best *PolicyVersion, matched, ambiguous bool) {
	for i := range versions {
		v := &versions[i]
		if strings.ToLower(strings.TrimSpace(v.PlanCode)) != planCode || v.EffectiveAt.After(startsAt) {
			continue
		}
		if !observedAt.IsZero() && v.PublishedAt.After(observedAt) {
			continue
		}
		matched = true
		if best == nil || v.EffectiveAt.After(best.EffectiveAt) {
			best, ambiguous = v, false
		} else if v.EffectiveAt.Equal(best.EffectiveAt) {
			ambiguous = true
		}
	}
	return best, matched, ambiguous
}

// resolvePolicyForPlanWindow is the single authoritative policy lookup for a
// card plan and window start. It matches an exact non-blank plan_code first,
// falling back to an explicitly published "default" policy only when no
// exact-plan candidate is eligible. Ties at the latest effective_at, missing
// metadata, or unrepresentable capacities fail closed with ErrNoPolicy.
func resolvePolicyForPlanWindow(versions []PolicyVersion, planCode *string, startsAt, observedAt time.Time) (*PolicyVersion, error) {
	target := ""
	if planCode != nil {
		target = strings.ToLower(strings.TrimSpace(*planCode))
	}
	var best *PolicyVersion
	var matched, ambiguous bool
	if target != "" {
		best, matched, ambiguous = selectBestPolicy(versions, target, startsAt, observedAt)
		if ambiguous {
			return nil, ErrNoPolicy
		}
	}
	if !matched && target != "default" {
		best, matched, ambiguous = selectBestPolicy(versions, "default", startsAt, observedAt)
		if ambiguous {
			return nil, ErrNoPolicy
		}
	}
	if !matched || best == nil || best.PolicyID <= 0 || best.EffectiveAt.IsZero() || best.PublishedAt.IsZero() ||
		strings.TrimSpace(best.PublishedBy) == "" || strings.TrimSpace(best.EvidenceRef) == "" ||
		!validPolicyCapacity(best.Capacity5hUSD) || !validPolicyCapacity(best.Capacity7dUSD) {
		return nil, ErrNoPolicy
	}
	v := *best
	return &v, nil
}

// PolicyForPlanWindow returns the applicable policy version for planCode at
// startsAt (exact plan_code first, falling back to explicit "default").
func (r *Runtime) PolicyForPlanWindow(ctx context.Context, planCode *string, startsAt time.Time) (*PolicyVersion, error) {
	list, err := r.ListPolicyVersions(ctx)
	if err != nil {
		return nil, err
	}
	return resolvePolicyForPlanWindow(list, planCode, startsAt, time.Time{})
}

// CapacityForPlanWindow resolves the applicable capacity for a plan and window start.
func (r *Runtime) CapacityForPlanWindow(ctx context.Context, planCode *string, startsAt time.Time, kind WindowKind) (*float64, error) {
	v, err := r.PolicyForPlanWindow(ctx, planCode, startsAt)
	if err != nil {
		return nil, err
	}
	var cap float64
	switch kind {
	case Window5h:
		cap = v.Capacity5hUSD
	case Window7d:
		cap = v.Capacity7dUSD
	default:
		return nil, fmt.Errorf("%w: unknown window kind", ErrInvalidEvent)
	}
	return &cap, nil
}

// PolicyForWindow delegates to PolicyForPlanWindow with a nil planCode.
func (r *Runtime) PolicyForWindow(ctx context.Context, startsAt time.Time) (*PolicyVersion, error) {
	return r.PolicyForPlanWindow(ctx, nil, startsAt)
}

// CapacityForWindow delegates to CapacityForPlanWindow with a nil planCode.
func (r *Runtime) CapacityForWindow(ctx context.Context, startsAt time.Time, kind WindowKind) (*float64, error) {
	return r.CapacityForPlanWindow(ctx, nil, startsAt, kind)
}
