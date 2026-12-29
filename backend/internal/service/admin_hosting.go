package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/lib/pq"
)

const (
	// IssueHostingCardModeAddSeat atomically creates a disabled Claude Pro
	// placeholder account, binds it to the user's active hosting group, and
	// issues a 1:1 bound hosting card.
	IssueHostingCardModeAddSeat = "add_seat"
	// IssueHostingCardModeRenew issues a renewal card bound to an existing
	// native Claude account in the user's active hosting group.
	IssueHostingCardModeRenew = "renew"
)

var (
	hostingPlaceholderFirstNames = []string{
		"alex", "emma", "liam", "olivia", "noah", "sophia", "lucas", "mia", "ethan", "ava",
		"daniel", "emily", "james", "grace", "henry", "chloe", "leo", "zoe", "mason", "hannah",
		"logan", "lily", "owen", "nora", "jack", "ella", "caleb", "claire", "ryan", "audrey",
		"nathan", "maya", "aaron", "alice", "david", "lauren", "kevin", "sarah", "jason", "rachel",
		"brian", "megan", "eric", "julia", "sam", "anna", "ben", "kate", "adam", "leah",
	}
	hostingPlaceholderLastNames = []string{
		"smith", "miller", "clark", "brooks", "turner", "parker", "morris", "wright", "walker", "hall",
		"allen", "young", "king", "scott", "green", "baker", "adams", "nelson", "carter", "mitchell",
		"perez", "roberts", "evans", "edwards", "collins", "stewart", "morgan", "cooper", "reed", "bailey",
		"bell", "murphy", "rivera", "cook", "rogers", "ward", "cox", "howard", "gray", "james",
		"watson", "kelly", "price", "bennett", "wood", "barnes", "ross", "foster", "cole", "hayes",
	}
)

// IssueHostingCardInput represents input for issuing or renewing a hosting card for a user.
type IssueHostingCardInput struct {
	UserID          int64
	EffectiveAt     time.Time
	EvidenceRef     string
	PlanCode        string // 可选，默认 "default"
	SetCurrent      bool
	BoundAccountID  *int64 // 可选；留空时自动沿用当前卡或托管组内活跃 Claude 账号
	Mode            string // 可选：""（兼容旧行为）| "add_seat" | "renew"
	PlaceholderName string // 仅 mode="add_seat" 可选；留空自动生成自然 Gmail 占位账号
	ActorAdminID    int64
}

// PublishHostingPolicyInput represents input for publishing an append-only hosting quota policy version.
type PublishHostingPolicyInput struct {
	PlanCode      string // 可选，默认 "default"
	Capacity5hUSD float64
	Capacity7dUSD float64
	EffectiveAt   time.Time // 可选，零值时取当前 UTC 时间
	PublishedBy   string
	EvidenceRef   string
	ActorAdminID  int64
}

// ResolveHostingAttributionInput represents input for promoting a pending hosting attribution to assigned.
type ResolveHostingAttributionInput struct {
	UsageLogID   int64
	CardID       int64
	EvidenceRef  string
	ActorAdminID int64
}

// ResolveHostingAttributionResult describes the resolved attribution row.
type ResolveHostingAttributionResult struct {
	UsageLogID  int64     `json:"usage_log_id"`
	CardID      int64     `json:"card_id"`
	Status      string    `json:"status"`
	UsageAt     time.Time `json:"usage_at"`
	AssignedAt  time.Time `json:"assigned_at"`
	EvidenceRef string    `json:"evidence_ref"`
}

// ConvertGroupToHostingInput represents input for converting a subscription group to hosting in place.
type ConvertGroupToHostingInput struct {
	UserID       int64
	ActorAdminID int64
}

// ConvertGroupToHostingResult describes the converted group and preserved subscription status.
type ConvertGroupToHostingResult struct {
	Group                 *Group
	UserID                int64
	SubscriptionPreserved bool
}

// SetHostingRuntime attaches the hosting three-table runtime used by admin hosting APIs.
func (s *adminServiceImpl) SetHostingRuntime(rt *hosting.Runtime) {
	if s != nil {
		s.hostingRuntime = rt
	}
}

// SetPrimaryDB attaches the primary *sql.DB used for explicit row-lock transactions.
func (s *adminServiceImpl) SetPrimaryDB(db *sql.DB) {
	if s != nil {
		s.primaryDB = db
	}
}

// IssueHostingCard issues or renews a hosting card with Beijing calendar-month expiry and next ordinal.
func (s *adminServiceImpl) IssueHostingCard(ctx context.Context, input IssueHostingCardInput) (*hosting.Card, error) {
	if input.UserID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_USER_ID", "user_id must be positive")
	}
	if input.EffectiveAt.IsZero() {
		return nil, infraerrors.BadRequest("EFFECTIVE_AT_REQUIRED", "effective_at is required")
	}
	evidenceRef := strings.TrimSpace(input.EvidenceRef)
	if evidenceRef == "" {
		evidenceRef = fmt.Sprintf("manual:admin:%d:%s", input.ActorAdminID, time.Now().UTC().Format("20060102T150405.000000Z"))
	}
	planCode := strings.TrimSpace(input.PlanCode)
	if planCode == "" {
		planCode = "default"
	}
	mode := strings.TrimSpace(input.Mode)
	placeholderName := strings.TrimSpace(input.PlaceholderName)
	switch mode {
	case "":
		if placeholderName != "" {
			return nil, infraerrors.BadRequest("INVALID_PLACEHOLDER_NAME", "placeholder_name is only supported when mode is add_seat")
		}
	case IssueHostingCardModeAddSeat:
		if input.BoundAccountID != nil {
			return nil, infraerrors.BadRequest("INVALID_BOUND_ACCOUNT_ID", "bound_account_id must not be provided when mode is add_seat")
		}
		if err := validateHostingPlaceholderName(placeholderName); err != nil {
			return nil, err
		}
	case IssueHostingCardModeRenew:
		if placeholderName != "" {
			return nil, infraerrors.BadRequest("INVALID_PLACEHOLDER_NAME", "placeholder_name must not be provided when mode is renew")
		}
		if input.BoundAccountID == nil || *input.BoundAccountID <= 0 {
			return nil, infraerrors.BadRequest("BOUND_ACCOUNT_REQUIRED", "bound_account_id is required when mode is renew")
		}
	default:
		return nil, infraerrors.BadRequest("INVALID_ISSUE_MODE", "mode must be empty, add_seat, or renew")
	}

	if s.hostingRuntime == nil && s.primaryDB == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting runtime is not configured")
	}
	if mode != "" && s.primaryDB == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "primary database is not configured")
	}
	if s.userRepo != nil {
		if _, err := s.userRepo.GetByID(ctx, input.UserID); err != nil {
			return nil, err
		}
	}

	effectiveAt := input.EffectiveAt.UTC().Truncate(time.Microsecond)
	expiresAt := hosting.BeijingCalendarMonthExpiry(effectiveAt)
	if input.SetCurrent {
		if err := hosting.ValidateCardInterval(hosting.Card{
			EffectiveAt: effectiveAt,
			ExpiresAt:   &expiresAt,
		}, time.Now().UTC()); err != nil {
			return nil, infraerrors.BadRequest("HOSTING_CARD_NOT_CURRENT_ELIGIBLE", "cannot set future or expired card as current")
		}
	}

	var (
		created hosting.Card
		err     error
	)
	if s.primaryDB != nil {
		tx, txErr := s.primaryDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if txErr != nil {
			return nil, fmt.Errorf("begin issue hosting card tx: %w", txErr)
		}
		defer func() { _ = tx.Rollback() }()

		var lockedUserID int64
		if lockErr := tx.QueryRowContext(ctx,
			`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`,
			input.UserID,
		).Scan(&lockedUserID); lockErr != nil {
			if errors.Is(lockErr, sql.ErrNoRows) {
				return nil, ErrUserNotFound
			}
			return nil, fmt.Errorf("lock user for hosting card issuance: %w", lockErr)
		}

		boundAccountID := input.BoundAccountID
		switch mode {
		case IssueHostingCardModeAddSeat:
			newAccountID, seatErr := createPlaceholderAccountForHostingGroup(ctx, tx, input.UserID, placeholderName)
			if seatErr != nil {
				return nil, seatErr
			}
			boundAccountID = &newAccountID
		case IssueHostingCardModeRenew:
			if renewErr := verifyRenewBoundAccount(ctx, tx, input.UserID, *boundAccountID); renewErr != nil {
				return nil, renewErr
			}
		}

		rt := hosting.NewRuntime(tx)
		created, err = issueCardWithRuntime(ctx, rt, input.UserID, planCode, effectiveAt, expiresAt, evidenceRef, input.SetCurrent, boundAccountID)
		if err != nil {
			return nil, err
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return nil, fmt.Errorf("commit issue hosting card tx: %w", commitErr)
		}
	} else {
		created, err = issueCardWithRuntime(ctx, s.hostingRuntime, input.UserID, planCode, effectiveAt, expiresAt, evidenceRef, input.SetCurrent, input.BoundAccountID)
		if err != nil {
			return nil, err
		}
	}

	logger.LegacyPrintf("service.admin",
		"audit: hosting card issued actor_admin_id=%d user_id=%d card_id=%d ordinal=%d plan_code=%s mode=%s set_current=%t evidence_ref=%q",
		input.ActorAdminID, created.UserID, created.CardID, created.Ordinal, planCode, mode, created.IsCurrent, evidenceRef)
	return &created, nil
}

func validateHostingPlaceholderName(name string) error {
	if name == "" {
		return nil
	}
	if len(name) > 100 || utf8.RuneCountInString(name) > 100 {
		return infraerrors.BadRequest("INVALID_PLACEHOLDER_NAME", "placeholder_name must be at most 100 characters")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return infraerrors.BadRequest("INVALID_PLACEHOLDER_NAME", "placeholder_name must not contain control characters")
		}
	}
	return nil
}

func cryptoRandInt(max int) (int, error) {
	if max <= 0 {
		return 0, fmt.Errorf("invalid rand upper bound: %d", max)
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return 0, err
	}
	return int(n.Int64()), nil
}

func generateNaturalPlaceholderEmail() (string, error) {
	fi, err := cryptoRandInt(len(hostingPlaceholderFirstNames))
	if err != nil {
		return "", err
	}
	li, err := cryptoRandInt(len(hostingPlaceholderLastNames))
	if err != nil {
		return "", err
	}
	sepIdx, err := cryptoRandInt(2)
	if err != nil {
		return "", err
	}
	sep := ""
	if sepIdx == 0 {
		sep = "."
	}
	digitsLenIdx, err := cryptoRandInt(3)
	if err != nil {
		return "", err
	}
	digitsLen := 2 + digitsLenIdx
	low := 1
	for i := 1; i < digitsLen; i++ {
		low *= 10
	}
	offset, err := cryptoRandInt(9 * low)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%s%s%d@gmail.com", hostingPlaceholderFirstNames[fi], sep, hostingPlaceholderLastNames[li], low+offset), nil
}

func createPlaceholderAccountForHostingGroup(ctx context.Context, tx *sql.Tx, userID int64, requestedName string) (int64, error) {
	var hostingGroupID int64
	if err := tx.QueryRowContext(ctx, `
		SELECT g.id
		FROM public.groups g
		JOIN public.user_allowed_groups uag ON uag.group_id = g.id
		WHERE uag.user_id = $1
		  AND g.subscription_type = $2
		  AND g.status = $3
		  AND g.deleted_at IS NULL
		ORDER BY g.id ASC
		LIMIT 1`,
		userID, SubscriptionTypeHosting, StatusActive,
	).Scan(&hostingGroupID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, infraerrors.BadRequest("HOSTING_GROUP_REQUIRED", "user does not have an active hosting group")
		}
		return 0, fmt.Errorf("lookup active hosting group for user %d: %w", userID, err)
	}

	resolvedName := requestedName
	if resolvedName != "" {
		var exists bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM public.accounts WHERE lower(name) = lower($1) AND deleted_at IS NULL)`,
			resolvedName,
		).Scan(&exists); err != nil {
			return 0, fmt.Errorf("check placeholder account uniqueness: %w", err)
		}
		if exists {
			return 0, infraerrors.Conflict("PLACEHOLDER_ACCOUNT_EXISTS", "placeholder account name already exists")
		}
	} else {
		const maxAttempts = 12
		for attempt := 0; attempt < maxAttempts; attempt++ {
			candidate, genErr := generateNaturalPlaceholderEmail()
			if genErr != nil {
				return 0, fmt.Errorf("generate placeholder email: %w", genErr)
			}
			var exists bool
			if err := tx.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM public.accounts WHERE lower(name) = lower($1) AND deleted_at IS NULL)`,
				candidate,
			).Scan(&exists); err != nil {
				return 0, fmt.Errorf("check generated placeholder uniqueness: %w", err)
			}
			if !exists {
				resolvedName = candidate
				break
			}
		}
		if resolvedName == "" {
			return 0, infraerrors.Conflict("PLACEHOLDER_ACCOUNT_EXISTS", "could not generate a unique placeholder account name")
		}
	}

	var accountID int64
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO public.accounts (name, platform, type, credentials, extra, concurrency, priority, status, schedulable)
		VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6, $7, $8, $9)
		RETURNING id`,
		resolvedName,
		PlatformAnthropic,
		AccountTypeOAuth,
		`{"placeholder":true,"plan_type":"pro"}`,
		`{}`,
		10,
		1,
		StatusActive,
		false,
	).Scan(&accountID); err != nil {
		return 0, fmt.Errorf("insert hosting placeholder account: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO public.account_groups (account_id, group_id, priority)
		VALUES ($1, $2, 1)`,
		accountID, hostingGroupID,
	); err != nil {
		return 0, fmt.Errorf("bind hosting placeholder account %d to group %d: %w", accountID, hostingGroupID, err)
	}
	return accountID, nil
}

func verifyRenewBoundAccount(ctx context.Context, tx *sql.Tx, userID int64, accountID int64) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM public.accounts a
			JOIN public.account_groups ag ON ag.account_id = a.id
			JOIN public.groups g ON g.id = ag.group_id
			JOIN public.user_allowed_groups uag ON uag.group_id = g.id
			WHERE a.id = $1
			  AND uag.user_id = $2
			  AND g.subscription_type = $3
			  AND g.status = $4
			  AND g.deleted_at IS NULL
			  AND a.deleted_at IS NULL
			  AND a.platform = $5
			  AND a.type IN ($6, $7)
		)`,
		accountID, userID, SubscriptionTypeHosting, StatusActive, PlatformAnthropic, AccountTypeOAuth, AccountTypeSetupToken,
	).Scan(&exists); err != nil {
		return fmt.Errorf("verify renew bound account %d for user %d: %w", accountID, userID, err)
	}
	if !exists {
		return infraerrors.BadRequest("BOUND_ACCOUNT_NOT_IN_HOSTING_GROUP", "bound account is not a native Claude account in the user's active hosting group")
	}
	return nil
}

// staggerEffectiveAt returns base unchanged when no unexpired card shares an
// effective_at within 60 seconds of base; otherwise it advances from the latest
// unexpired card in the same batch by a deterministic 10–30 minute offset.
func staggerEffectiveAt(existing []hosting.Card, base time.Time, seed int64, now time.Time) time.Time {
	base = base.UTC().Truncate(time.Microsecond)
	hasCollision := false
	latest := base
	for i := range existing {
		c := existing[i]
		if c.ExpiresAt == nil || !c.ExpiresAt.After(now) {
			continue
		}
		diff := c.EffectiveAt.Sub(base)
		if diff < 0 {
			diff = -diff
		}
		if diff <= time.Minute {
			hasCollision = true
		}
		if !c.EffectiveAt.Before(base.Add(-time.Minute)) && c.EffectiveAt.Before(base.Add(24*time.Hour)) && c.EffectiveAt.After(latest) {
			latest = c.EffectiveAt
		}
	}
	if !hasCollision {
		return base
	}
	h := seed * 2654435761
	if h < 0 {
		h = -h
	}
	stepSecs := 600 + (h % 1201) // 10..30 minutes
	return latest.Add(time.Duration(stepSecs) * time.Second).UTC().Truncate(time.Microsecond)
}

func issueCardWithRuntime(
	ctx context.Context,
	rt *hosting.Runtime,
	userID int64,
	planCode string,
	effectiveAt time.Time,
	expiresAt time.Time,
	evidenceRef string,
	setCurrent bool,
	boundAccountID *int64,
) (hosting.Card, error) {
	cards, err := rt.ListCards(ctx, userID)
	if err != nil {
		return hosting.Card{}, fmt.Errorf("list hosting cards: %w", err)
	}
	maxOrdinal := 0
	var fallbackBoundAccountID *int64
	for i := range cards {
		if cards[i].Ordinal > maxOrdinal {
			maxOrdinal = cards[i].Ordinal
		}
		if cards[i].BoundAccountID != nil {
			if cards[i].IsCurrent || fallbackBoundAccountID == nil {
				id := *cards[i].BoundAccountID
				fallbackBoundAccountID = &id
			}
		}
	}
	if boundAccountID == nil && fallbackBoundAccountID != nil {
		boundAccountID = fallbackBoundAccountID
	}
	if boundAccountID == nil {
		if activeEmails, emailErr := rt.ActiveBoundAccountEmails(ctx, userID); emailErr == nil && len(activeEmails) > 0 {
			var minID int64
			for id := range activeEmails {
				if minID == 0 || id < minID {
					minID = id
				}
			}
			if minID > 0 {
				boundAccountID = &minID
			}
		}
	}
	seed := int64(maxOrdinal + 1)
	if boundAccountID != nil && *boundAccountID > 0 {
		seed = *boundAccountID
	}
	now := time.Now().UTC()
	staggered := staggerEffectiveAt(cards, effectiveAt, seed, now)
	if !staggered.Equal(effectiveAt) {
		effectiveAt = staggered
		expiresAt = hosting.BeijingCalendarMonthExpiry(effectiveAt)
		if setCurrent {
			if err := hosting.ValidateCardInterval(hosting.Card{
				EffectiveAt: effectiveAt,
				ExpiresAt:   &expiresAt,
			}, now); err != nil {
				return hosting.Card{}, infraerrors.BadRequest("HOSTING_CARD_NOT_CURRENT_ELIGIBLE", "cannot set future or expired card as current after staggering")
			}
		}
	}
	planCopy := planCode
	expCopy := expiresAt
	created, err := rt.CreateCard(ctx, hosting.Card{
		UserID:         userID,
		Ordinal:        maxOrdinal + 1,
		PlanCode:       &planCopy,
		EffectiveAt:    effectiveAt,
		ExpiresAt:      &expCopy,
		EvidenceRef:    evidenceRef,
		BoundAccountID: boundAccountID,
	})
	if err != nil {
		return hosting.Card{}, err
	}
	if setCurrent {
		if err := rt.SetCurrent(ctx, created.CardID, time.Now().UTC(), evidenceRef); err != nil {
			return hosting.Card{}, fmt.Errorf("set current hosting card: %w", err)
		}
		created.IsCurrent = true
	}
	return created, nil
}

// syncHostingCardsForAccount ensures that when a native Claude account
// (platform='anthropic', type IN ('oauth', 'setup-token')) is bound to one or
// more active hosting groups, each bound user has a 1:1 unexpired hosting card
// attached to this account. Idempotent across repeated updates.
func (s *adminServiceImpl) syncHostingCardsForAccount(ctx context.Context, account *Account, groupIDs []int64) error {
	if s == nil || s.primaryDB == nil || account == nil || account.ID <= 0 || len(groupIDs) == 0 {
		return nil
	}
	if account.Platform != PlatformAnthropic || (account.Type != AccountTypeOAuth && account.Type != AccountTypeSetupToken) {
		return nil
	}

	rows, err := s.primaryDB.QueryContext(ctx, `
		SELECT g.id, uag.user_id
		FROM public.groups g
		JOIN public.user_allowed_groups uag ON uag.group_id = g.id
		WHERE g.id = ANY($1)
			AND g.subscription_type = 'hosting'
			AND g.status = 'active'
			AND g.deleted_at IS NULL
		ORDER BY g.id ASC, uag.user_id ASC`, pq.Array(groupIDs))
	if err != nil {
		return fmt.Errorf("lookup hosting groups for account %d: %w", account.ID, err)
	}
	type binding struct {
		groupID int64
		userID  int64
	}
	var targets []binding
	for rows.Next() {
		var b binding
		if scanErr := rows.Scan(&b.groupID, &b.userID); scanErr != nil {
			_ = rows.Close()
			return scanErr
		}
		targets = append(targets, b)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	baseEff := account.CreatedAt.UTC().Truncate(time.Microsecond)
	if baseEff.IsZero() {
		baseEff = now
	}
	baseExp := hosting.BeijingCalendarMonthExpiry(baseEff)
	accountID := account.ID

	for _, t := range targets {
		tx, txErr := s.primaryDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if txErr != nil {
			return fmt.Errorf("begin sync hosting card tx: %w", txErr)
		}
		var lockedUserID int64
		if lockErr := tx.QueryRowContext(ctx,
			`SELECT id FROM public.users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`,
			t.userID,
		).Scan(&lockedUserID); lockErr != nil {
			_ = tx.Rollback()
			if errors.Is(lockErr, sql.ErrNoRows) {
				continue
			}
			return fmt.Errorf("lock user %d for hosting card sync: %w", t.userID, lockErr)
		}

		rt := hosting.NewRuntime(tx)
		exists, findErr := rt.HasAnyCardForBoundAccount(ctx, t.userID, accountID)
		if findErr != nil {
			_ = tx.Rollback()
			return fmt.Errorf("check existing bound hosting card: %w", findErr)
		}
		if exists {
			if commitErr := tx.Commit(); commitErr != nil {
				return commitErr
			}
			continue
		}

		evidenceRef := fmt.Sprintf("auto:account:%d:group:%d", accountID, t.groupID)
		if _, issueErr := issueCardWithRuntime(ctx, rt, t.userID, "default", baseEff, baseExp, evidenceRef, false, &accountID); issueErr != nil {
			_ = tx.Rollback()
			return fmt.Errorf("auto-issue hosting card for account %d user %d: %w", accountID, t.userID, issueErr)
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return fmt.Errorf("commit sync hosting card tx: %w", commitErr)
		}
	}
	return nil
}

// ListHostingCards returns a user's hosting cards and live 5h/7d window states.
func (s *adminServiceImpl) ListHostingCards(ctx context.Context, userID int64) ([]hosting.CardState, error) {
	if userID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_USER_ID", "user_id must be positive")
	}
	if s.hostingRuntime == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting runtime is not configured")
	}
	cards, err := s.hostingRuntime.ListUserCards(ctx, userID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if cards == nil {
		return []hosting.CardState{}, nil
	}
	return cards, nil
}

// PublishHostingPolicy appends a new versioned 5h/7d hosting quota policy.
func (s *adminServiceImpl) PublishHostingPolicy(ctx context.Context, input PublishHostingPolicyInput) (*hosting.PolicyVersion, error) {
	if s.hostingRuntime == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting runtime is not configured")
	}
	// Match hosting.validPolicyCapacity bounds ([0.00000000005, 1e10)) so unusable
	// versions are rejected at publish time with 400.
	const (
		minHostingPolicyCapacityUSD = 0.00000000005
		maxHostingPolicyCapacityUSD = 1e10
	)
	if math.IsNaN(input.Capacity5hUSD) || math.IsInf(input.Capacity5hUSD, 0) ||
		input.Capacity5hUSD < minHostingPolicyCapacityUSD || input.Capacity5hUSD >= maxHostingPolicyCapacityUSD {
		return nil, infraerrors.BadRequest("INVALID_POLICY_CAPACITY", "capacity_5h_usd must be finite and within [0.00000000005, 1e10)")
	}
	if math.IsNaN(input.Capacity7dUSD) || math.IsInf(input.Capacity7dUSD, 0) ||
		input.Capacity7dUSD < minHostingPolicyCapacityUSD || input.Capacity7dUSD >= maxHostingPolicyCapacityUSD {
		return nil, infraerrors.BadRequest("INVALID_POLICY_CAPACITY", "capacity_7d_usd must be finite and within [0.00000000005, 1e10)")
	}
	evidenceRef := strings.TrimSpace(input.EvidenceRef)
	if evidenceRef == "" {
		return nil, infraerrors.BadRequest("EVIDENCE_REF_REQUIRED", "evidence_ref is required")
	}
	planCode := strings.TrimSpace(input.PlanCode)
	if planCode == "" {
		planCode = "default"
	}
	effectiveAt := input.EffectiveAt.UTC().Truncate(time.Microsecond)
	if effectiveAt.IsZero() {
		effectiveAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	publishedBy := strings.TrimSpace(input.PublishedBy)
	if publishedBy == "" {
		if input.ActorAdminID > 0 {
			publishedBy = fmt.Sprintf("admin:%d", input.ActorAdminID)
		} else {
			publishedBy = "admin"
		}
	}

	published, err := s.hostingRuntime.PublishPolicy(ctx, hosting.PolicyVersion{
		PlanCode:      planCode,
		Capacity5hUSD: input.Capacity5hUSD,
		Capacity7dUSD: input.Capacity7dUSD,
		EffectiveAt:   effectiveAt,
		PublishedBy:   publishedBy,
		EvidenceRef:   evidenceRef,
	})
	if err != nil {
		return nil, err
	}

	logger.LegacyPrintf("service.admin",
		"audit: hosting policy published actor_admin_id=%d policy_id=%d plan_code=%s cap_5h=%.8f cap_7d=%.8f effective_at=%s published_by=%q evidence_ref=%q",
		input.ActorAdminID, published.PolicyID, published.PlanCode, published.Capacity5hUSD, published.Capacity7dUSD, published.EffectiveAt.Format(time.RFC3339Nano), published.PublishedBy, published.EvidenceRef)
	return &published, nil
}

// ListHostingPolicies lists all append-only hosting quota policy versions.
func (s *adminServiceImpl) ListHostingPolicies(ctx context.Context) ([]hosting.PolicyVersion, error) {
	if s.hostingRuntime == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting runtime is not configured")
	}
	versions, err := s.hostingRuntime.ListPolicyVersions(ctx)
	if err != nil {
		return nil, err
	}
	if versions == nil {
		return []hosting.PolicyVersion{}, nil
	}
	return versions, nil
}

// parsePendingRecordIntent inspects a pending attribution's evidence_ref for a
// hosting_record_v1/<usage_log_id>/<card_id>/<admitted_at> checkpoint so
// cross-expiry pending rows can be resolved using their proven admitted_at.
func parsePendingRecordIntent(usageLogID int64, evidence string) (cardID int64, admittedAt time.Time, hasIntent bool, valid bool) {
	if !strings.HasPrefix(evidence, "hosting_record_v1/") {
		return 0, time.Time{}, false, true
	}
	if evidence == fmt.Sprintf("hosting_record_v1/%d/missing", usageLogID) {
		return 0, time.Time{}, false, true
	}
	parts := strings.SplitN(evidence, "/", 4)
	if len(parts) != 4 || parts[0] != "hosting_record_v1" || parts[1] != strconv.FormatInt(usageLogID, 10) {
		return 0, time.Time{}, true, false
	}
	cid, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || cid <= 0 {
		return 0, time.Time{}, true, false
	}
	ts, err := time.Parse(time.RFC3339Nano, parts[3])
	if err != nil || ts.Year() < 1 || ts.Year() > 9999 || ts.Nanosecond()%1000 != 0 {
		return 0, time.Time{}, true, false
	}
	if parts[3] != ts.UTC().Format(time.RFC3339Nano) {
		return 0, time.Time{}, true, false
	}
	return cid, ts.UTC(), true, true
}

// ResolveHostingPendingAttribution promotes a pending hosting attribution to
// assigned after validating ownership and card term under row locks matching
// hosting.record_recovery: usage_logs (FOR NO KEY UPDATE) -> usage_attribution
// (FOR UPDATE) -> hosting.card (FOR SHARE).
func (s *adminServiceImpl) ResolveHostingPendingAttribution(ctx context.Context, input ResolveHostingAttributionInput) (*ResolveHostingAttributionResult, error) {
	if input.UsageLogID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_USAGE_LOG_ID", "usage_log_id must be positive")
	}
	if input.CardID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_CARD_ID", "card_id must be positive")
	}
	evidenceRef := strings.TrimSpace(input.EvidenceRef)
	if evidenceRef == "" {
		return nil, infraerrors.BadRequest("EVIDENCE_REF_REQUIRED", "evidence_ref is required")
	}
	if s.primaryDB == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting database is not configured")
	}

	tx, err := s.primaryDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin resolve attribution tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		usageUserID   int64
		nativeCreated time.Time
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT user_id, created_at FROM public.usage_logs WHERE id = $1 FOR NO KEY UPDATE`,
		input.UsageLogID,
	).Scan(&usageUserID, &nativeCreated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, infraerrors.NotFound("USAGE_LOG_NOT_FOUND", "usage log not found")
		}
		return nil, fmt.Errorf("lock usage log: %w", err)
	}

	var (
		status         string
		existingCardID sql.NullInt64
		prevReason     sql.NullString
		prevEvidence   sql.NullString
		prevAssignedAt sql.NullTime
		existingUsage  sql.NullTime
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT status, card_id, pending_reason, evidence_ref, assigned_at, usage_at FROM hosting.usage_attribution WHERE usage_log_id = $1 FOR UPDATE`,
		input.UsageLogID,
	).Scan(&status, &existingCardID, &prevReason, &prevEvidence, &prevAssignedAt, &existingUsage); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, infraerrors.NotFound("HOSTING_ATTRIBUTION_NOT_FOUND", "hosting attribution not found")
		}
		return nil, fmt.Errorf("lock hosting attribution: %w", err)
	}
	if status != string(hosting.AttrPending) {
		return nil, infraerrors.Conflict("HOSTING_ATTRIBUTION_NOT_PENDING", "hosting attribution is not pending")
	}
	if existingCardID.Valid && existingCardID.Int64 != input.CardID {
		return nil, infraerrors.Conflict("HOSTING_ATTRIBUTION_CONFLICT", "pending attribution is linked to a different card")
	}

	var (
		card     hosting.Card
		planCode sql.NullString
		expires  sql.NullTime
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT card_id, user_id, ordinal, plan_code, effective_at, expires_at, evidence_ref, is_current FROM hosting.card WHERE card_id = $1 FOR NO KEY UPDATE`,
		input.CardID,
	).Scan(&card.CardID, &card.UserID, &card.Ordinal, &planCode, &card.EffectiveAt, &expires, &card.EvidenceRef, &card.IsCurrent); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, infraerrors.NotFound("HOSTING_CARD_NOT_FOUND", "hosting card not found")
		}
		return nil, fmt.Errorf("lock hosting card: %w", err)
	}
	if planCode.Valid {
		p := planCode.String
		card.PlanCode = &p
	}
	if expires.Valid {
		e := expires.Time
		card.ExpiresAt = &e
	}

	effectiveUsageAt := nativeCreated.UTC()
	if existingUsage.Valid {
		effectiveUsageAt = existingUsage.Time.UTC()
	} else if prevEvidence.Valid {
		intentCardID, intentAdmittedAt, hasIntent, valid := parsePendingRecordIntent(input.UsageLogID, prevEvidence.String)
		if hasIntent {
			if !valid || intentCardID != input.CardID {
				return nil, infraerrors.Conflict("HOSTING_ATTRIBUTION_CONFLICT", "pending attribution recording intent conflicts with target card")
			}
			effectiveUsageAt = intentAdmittedAt
		}
	}

	if err := hosting.ValidateAttributionGuard(usageUserID, effectiveUsageAt, card); err != nil {
		return nil, infraerrors.BadRequest("HOSTING_ATTRIBUTION_GUARD_FAILED", "usage does not belong to card user or card validity interval")
	}

	rt := hosting.NewRuntime(tx)
	effectiveUsageAt, alignReason, err := rt.AlignDemandDrivenUsageAt(ctx, card, effectiveUsageAt)
	if err != nil {
		return nil, fmt.Errorf("align hosting attribution windows: %w", err)
	}
	if alignReason != "" {
		return nil, infraerrors.Conflict("HOSTING_WINDOW_COVERAGE_FAILED", "cannot align attribution to verified hosting windows: "+alignReason)
	}

	var assignedAt time.Time
	if err := tx.QueryRowContext(ctx, `UPDATE hosting.usage_attribution
		SET status = 'assigned',
		    card_id = $2,
		    pending_reason = NULL,
		    evidence_ref = $3,
		    assigned_at = transaction_timestamp(),
		    usage_at = $4
		WHERE usage_log_id = $1 AND status = 'pending'
		RETURNING assigned_at`,
		input.UsageLogID, input.CardID, evidenceRef, effectiveUsageAt,
	).Scan(&assignedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, infraerrors.Conflict("HOSTING_ATTRIBUTION_NOT_PENDING", "hosting attribution is no longer pending")
		}
		return nil, fmt.Errorf("update hosting attribution: %w", err)
	}

	winPending, err := rt.EnsureDemandDrivenWindows(ctx, card, effectiveUsageAt, evidenceRef)
	if err != nil {
		return nil, fmt.Errorf("ensure hosting covering windows: %w", err)
	}
	if winPending != "" {
		return nil, infraerrors.Conflict("HOSTING_WINDOW_COVERAGE_FAILED", "cannot verify covering hosting windows: "+winPending)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit resolve attribution tx: %w", err)
	}

	logger.LegacyPrintf("service.admin",
		"audit: hosting attribution resolved actor_admin_id=%d usage_log_id=%d card_id=%d prev_reason=%q prev_evidence=%q new_evidence=%q usage_at=%s",
		input.ActorAdminID, input.UsageLogID, input.CardID, prevReason.String, prevEvidence.String, evidenceRef, effectiveUsageAt.Format(time.RFC3339Nano))
	return &ResolveHostingAttributionResult{
		UsageLogID:  input.UsageLogID,
		CardID:      input.CardID,
		Status:      string(hosting.AttrAssigned),
		UsageAt:     effectiveUsageAt,
		AssignedAt:  assignedAt.UTC(),
		EvidenceRef: evidenceRef,
	}, nil
}

// ConvertGroupToHosting converts an anthropic subscription group to hosting in
// place while keeping existing user_subscriptions rows untouched for rollback.
// Lock order matches userRepository.AddGroupToAllowedGroups:
//
//	groups (FOR UPDATE) -> users (ORDER BY id FOR UPDATE)
//
// so concurrent AddGroupToAllowedGroups calls cannot deadlock.
func (s *adminServiceImpl) ConvertGroupToHosting(ctx context.Context, groupID int64, input ConvertGroupToHostingInput) (*ConvertGroupToHostingResult, error) {
	if groupID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_GROUP_ID", "group_id must be positive")
	}
	if input.UserID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_USER_ID", "user_id must be positive")
	}
	if s.primaryDB == nil {
		return nil, infraerrors.ServiceUnavailable("HOSTING_RUNTIME_UNAVAILABLE", "hosting database is not configured")
	}

	tx, err := s.primaryDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin convert group to hosting tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 1. Lock group row first (matches AddGroupToAllowedGroups: groups -> users).
	var (
		lockedGroupID    int64
		platform         string
		status           string
		subscriptionType string
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT id, platform, status, subscription_type FROM groups WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`,
		groupID,
	).Scan(&lockedGroupID, &platform, &status, &subscriptionType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrGroupNotFound
		}
		return nil, fmt.Errorf("lock group for hosting conversion: %w", err)
	}

	if platform != PlatformAnthropic {
		return nil, infraerrors.BadRequest("HOSTING_GROUP_PLATFORM_INVALID", "hosting groups only support anthropic platform")
	}
	if subscriptionType == SubscriptionTypeHosting {
		return nil, infraerrors.Conflict("GROUP_ALREADY_HOSTING", "group is already a hosting group")
	}
	if subscriptionType != SubscriptionTypeSubscription {
		return nil, infraerrors.BadRequest("GROUP_NOT_SUBSCRIPTION", "only subscription groups can be converted to hosting")
	}

	var hasFallbackRef bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM groups
		WHERE deleted_at IS NULL
		  AND id <> $1
		  AND (fallback_group_id = $1 OR fallback_group_id_on_invalid_request = $1)
	)`, groupID).Scan(&hasFallbackRef); err != nil {
		return nil, fmt.Errorf("check fallback references to group: %w", err)
	}
	if hasFallbackRef {
		return nil, infraerrors.Conflict("GROUP_REFERENCED_AS_FALLBACK", "group is referenced as a fallback target by another group")
	}

	// 2. Lock target user and any existing allowed users ordered by id ASC.
	rows, err := tx.QueryContext(ctx, `SELECT id FROM users
		WHERE (id = $1 OR id IN (SELECT user_id FROM user_allowed_groups WHERE group_id = $2))
		  AND deleted_at IS NULL
		ORDER BY id
		FOR UPDATE`,
		input.UserID, groupID,
	)
	if err != nil {
		return nil, fmt.Errorf("lock users for hosting conversion: %w", err)
	}
	lockedUserIDs := make([]int64, 0, 1)
	targetFound := false
	for rows.Next() {
		var uid int64
		if scanErr := rows.Scan(&uid); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan locked user id: %w", scanErr)
		}
		lockedUserIDs = append(lockedUserIDs, uid)
		if uid == input.UserID {
			targetFound = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate locked user ids: %w", err)
	}
	_ = rows.Close()
	if !targetFound {
		return nil, ErrUserNotFound
	}

	// 3. Verify target user holds at least one currently valid hosting card.
	cards, err := hosting.NewRuntime(tx).ListCards(ctx, input.UserID)
	if err != nil {
		return nil, fmt.Errorf("list user hosting cards: %w", err)
	}
	now := time.Now().UTC()
	hasValidCard := false
	for i := range cards {
		if hosting.ValidateCardInterval(cards[i], now) == nil {
			hasValidCard = true
			break
		}
	}
	if !hasValidCard {
		return nil, infraerrors.BadRequest("HOSTING_VALID_CARD_REQUIRED", "user does not have an active valid hosting card")
	}

	// 4. Enforce at most 1 active hosting group for target and existing allowed users.
	if status == StatusActive {
		var hasOtherActiveHosting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM user_allowed_groups uag
			JOIN groups g ON g.id = uag.group_id
			WHERE uag.user_id = ANY($1)
			  AND uag.group_id <> $2
			  AND g.deleted_at IS NULL
			  AND g.status = $3
			  AND g.subscription_type = $4
		)`, pq.Array(lockedUserIDs), groupID, StatusActive, SubscriptionTypeHosting).Scan(&hasOtherActiveHosting); err != nil {
			return nil, fmt.Errorf("check existing active hosting groups: %w", err)
		}
		if hasOtherActiveHosting {
			return nil, ErrUserHostingGroupLimitExceeded
		}
	}

	// 5. Convert group in place without touching portal_key_hidden or user_subscriptions.
	if _, err := tx.ExecContext(ctx, `UPDATE groups
		SET subscription_type = $2,
		    is_exclusive = true,
		    daily_limit_usd = NULL,
		    weekly_limit_usd = NULL,
		    monthly_limit_usd = NULL,
		    fallback_group_id = NULL,
		    fallback_group_id_on_invalid_request = NULL,
		    peak_rate_enabled = false,
		    peak_start = '',
		    peak_end = '',
		    peak_rate_multiplier = 1.0,
		    updated_at = transaction_timestamp()
		WHERE id = $1 AND deleted_at IS NULL`,
		groupID, SubscriptionTypeHosting,
	); err != nil {
		return nil, fmt.Errorf("update group to hosting: %w", err)
	}

	// 6. Ensure user_allowed_groups contains (user_id, group_id).
	if _, err := tx.ExecContext(ctx, `INSERT INTO user_allowed_groups (user_id, group_id)
		VALUES ($1, $2)
		ON CONFLICT (user_id, group_id) DO NOTHING`,
		input.UserID, groupID,
	); err != nil {
		return nil, fmt.Errorf("grant user_allowed_groups for hosting conversion: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit convert group to hosting tx: %w", err)
	}

	// 7. Invalidate auth caches after commit so API keys pick up hosting mode immediately.
	if s.authCacheInvalidator != nil {
		s.authCacheInvalidator.InvalidateAuthCacheByGroupID(ctx, groupID)
		s.authCacheInvalidator.InvalidateAuthCacheByUserID(ctx, input.UserID)
	}

	var updatedGroup *Group
	if s.groupRepo != nil {
		if g, getErr := s.groupRepo.GetByID(ctx, groupID); getErr == nil {
			updatedGroup = g
		}
	}
	if updatedGroup == nil {
		updatedGroup = &Group{
			ID:               groupID,
			Platform:         platform,
			Status:           status,
			SubscriptionType: SubscriptionTypeHosting,
			IsExclusive:      true,
		}
	}

	logger.LegacyPrintf("service.admin",
		"audit: group converted to hosting actor_admin_id=%d group_id=%d user_id=%d subscription_preserved=true",
		input.ActorAdminID, groupID, input.UserID)
	return &ConvertGroupToHostingResult{
		Group:                 updatedGroup,
		UserID:                input.UserID,
		SubscriptionPreserved: true,
	}, nil
}

// guardHostingGroupActivation enforces hosting invariants before UpdateGroup
// transitions a group into active hosting state (standard -> hosting on an
// active group, or inactive -> active on a hosting group).
// Lock order matches ConvertGroupToHosting and AddGroupToAllowedGroups:
//
//	groups (FOR UPDATE) -> users (ORDER BY id FOR UPDATE).
func (s *adminServiceImpl) guardHostingGroupActivation(ctx context.Context, groupID int64) error {
	tx, err := s.primaryDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("begin guard hosting group activation tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		lockedGroupID int64
		lockedStatus  string
		lockedSubType string
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT id, status, subscription_type FROM groups WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`,
		groupID,
	).Scan(&lockedGroupID, &lockedStatus, &lockedSubType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGroupNotFound
		}
		return fmt.Errorf("lock group for hosting activation: %w", err)
	}
	if lockedSubType == SubscriptionTypeSubscription {
		return infraerrors.BadRequest("HOSTING_CONVERSION_REQUIRED", "use convert-to-hosting endpoint to convert a subscription group to hosting")
	}

	var hasFallbackRef bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM groups
		WHERE deleted_at IS NULL
		  AND id <> $1
		  AND (fallback_group_id = $1 OR fallback_group_id_on_invalid_request = $1)
	)`, groupID).Scan(&hasFallbackRef); err != nil {
		return fmt.Errorf("check fallback references to group: %w", err)
	}
	if hasFallbackRef {
		return infraerrors.Conflict("GROUP_REFERENCED_AS_FALLBACK", "group is referenced as a fallback target by another group")
	}

	rows, err := tx.QueryContext(ctx, `SELECT id FROM users
		WHERE id IN (SELECT user_id FROM user_allowed_groups WHERE group_id = $1)
		  AND deleted_at IS NULL
		ORDER BY id
		FOR UPDATE`,
		groupID,
	)
	if err != nil {
		return fmt.Errorf("lock users for hosting activation: %w", err)
	}
	lockedUserIDs := make([]int64, 0)
	for rows.Next() {
		var uid int64
		if scanErr := rows.Scan(&uid); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan locked user id: %w", scanErr)
		}
		lockedUserIDs = append(lockedUserIDs, uid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate locked user ids: %w", err)
	}
	_ = rows.Close()

	if len(lockedUserIDs) > 0 {
		var hasOtherActiveHosting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM user_allowed_groups uag
			JOIN groups g ON g.id = uag.group_id
			WHERE uag.user_id = ANY($1)
			  AND uag.group_id <> $2
			  AND g.deleted_at IS NULL
			  AND g.status = $3
			  AND g.subscription_type = $4
		)`, pq.Array(lockedUserIDs), groupID, StatusActive, SubscriptionTypeHosting).Scan(&hasOtherActiveHosting); err != nil {
			return fmt.Errorf("check existing active hosting groups: %w", err)
		}
		if hasOtherActiveHosting {
			return ErrUserHostingGroupLimitExceeded
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit guard hosting group activation tx: %w", err)
	}
	return nil
}

// ensureAtMostOneActiveHostingGroup rejects full-slice AllowedGroups payloads
// that assign more than one active hosting group to the same user.
func (s *adminServiceImpl) ensureAtMostOneActiveHostingGroup(ctx context.Context, groupIDs []int64) error {
	if s.groupRepo == nil || len(groupIDs) < 2 {
		return nil
	}
	seen := make(map[int64]struct{}, len(groupIDs))
	activeHostingCount := 0
	for _, gid := range groupIDs {
		if gid <= 0 {
			continue
		}
		if _, dup := seen[gid]; dup {
			continue
		}
		seen[gid] = struct{}{}
		g, err := s.groupRepo.GetByIDLite(ctx, gid)
		if err != nil {
			if errors.Is(err, ErrGroupNotFound) {
				continue
			}
			return err
		}
		if g != nil && g.IsHostingType() && g.IsActive() {
			activeHostingCount++
			if activeHostingCount > 1 {
				return ErrUserHostingGroupLimitExceeded
			}
		}
	}
	return nil
}
