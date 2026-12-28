package hosting

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"time"
)

// T3UsageLimitWindow is one displayable 5h or 7d quota window returned by
// GET /v1/t3/usage-limits.
type T3UsageLimitWindow struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Label       string  `json:"label"`
	UsedPercent float64 `json:"usedPercent"`
	ResetsAt    *string `json:"resetsAt,omitempty"`
}

// T3UsageLimitAccount is one valid hosting business card rendered in T3 Code's
// native Usage -> Limits panel.
type T3UsageLimitAccount struct {
	ID      string               `json:"id"`
	Label   string               `json:"label"`
	Windows []T3UsageLimitWindow `json:"windows"`
}

// T3OpaqueCardID derives a stable, non-reversible display identifier for a
// hosting card without exposing raw card_id, group_id, account_id, or key IDs.
func T3OpaqueCardID(cardID int64) string {
	sum := sha256.Sum256([]byte("t3-usage-limits:card:" + strconv.FormatInt(cardID, 10)))
	return "card-" + hex.EncodeToString(sum[:])[:12]
}

func t3UsedPercent(usedUSD, capacityUSD float64) float64 {
	if capacityUSD <= 0 || !finiteWindowAmount(capacityUSD) || !finiteWindowAmount(usedUSD) {
		return 0
	}
	pct := math.Round((usedUSD/capacityUSD)*1000) / 10
	if pct <= 0 {
		return 0
	}
	if pct >= 100 {
		return 100
	}
	return pct
}

func t3WindowMeta(kind WindowKind) (id, t3Kind, label string) {
	switch kind {
	case Window5h:
		return "five_hour", "session", "5 小时"
	case Window7d:
		return "weekly", "weekly", "7 天"
	default:
		return string(kind), string(kind), string(kind)
	}
}

// ReadUserT3UsageLimits builds the strictly read-only T3 Usage -> Limits view
// for a hosting user. It never performs database writes, never fabricates 0%
// for pending/unverified/no-policy windows, and emits 1A idle cards with
// usedPercent=0 and omitted resetsAt only when virtualWindowState proves no
// untrusted predecessor, no coverage gap, and an active policy version.
func (r *Runtime) ReadUserT3UsageLimits(ctx context.Context, userID int64, now time.Time) ([]T3UsageLimitAccount, error) {
	if r == nil || r.qu == nil {
		return nil, fmt.Errorf("hosting t3 usage limits: runtime is not configured")
	}
	if userID <= 0 {
		return nil, fmt.Errorf("hosting t3 usage limits: invalid user_id %d", userID)
	}
	now = now.UTC().Truncate(time.Microsecond)

	cards, err := r.ListCards(ctx, userID)
	if err != nil {
		return nil, err
	}

	candidates := make([]Card, 0, len(cards))
	for _, card := range cards {
		if expired, pending := cardTerm(card, now); expired || pending != "" {
			continue
		}
		candidates = append(candidates, card)
	}
	if len(candidates) == 0 {
		return []T3UsageLimitAccount{}, nil
	}

	activeEmails, err := r.ActiveBoundAccountEmails(ctx, userID)
	if err != nil {
		return nil, err
	}

	accounts := make([]T3UsageLimitAccount, 0, len(candidates))
	for _, card := range candidates {
		if card.BoundAccountID == nil {
			continue
		}
		email, ok := activeEmails[*card.BoundAccountID]
		if !ok {
			continue
		}

		windows := make([]T3UsageLimitWindow, 0, 2)
		for _, kind := range []WindowKind{Window5h, Window7d} {
			st, err := r.windowState(ctx, card, kind, now)
			if err != nil {
				return nil, err
			}
			id, t3Kind, label := t3WindowMeta(kind)
			if st != nil {
				if st.Pending || st.Coverage != CoverageVerified ||
					st.CapacityUSD == nil || *st.CapacityUSD <= 0 ||
					!finiteWindowAmount(*st.CapacityUSD) || !finiteWindowAmount(st.UsedUSD) {
					continue
				}
				win := T3UsageLimitWindow{
					ID:          id,
					Kind:        t3Kind,
					Label:       label,
					UsedPercent: t3UsedPercent(st.UsedUSD, *st.CapacityUSD),
				}
				if st.EndsAt.After(now) {
					resets := st.EndsAt.UTC().Format(time.RFC3339)
					win.ResetsAt = &resets
				}
				windows = append(windows, win)
				continue
			}

			vst, pendingReason, err := r.virtualWindowState(ctx, card, kind, now)
			if err != nil {
				return nil, err
			}
			if pendingReason != "" || vst == nil || vst.Pending ||
				vst.CapacityUSD == nil || *vst.CapacityUSD <= 0 {
				continue
			}
			windows = append(windows, T3UsageLimitWindow{
				ID:          id,
				Kind:        t3Kind,
				Label:       label,
				UsedPercent: 0,
			})
		}

		if len(windows) == 0 {
			continue
		}
		cardLabel := fmt.Sprintf("Claude 卡 %d", len(accounts)+1)
		if masked := MaskClaudeIdentifier(email); masked != nil {
			cardLabel = *masked
		}
		accounts = append(accounts, T3UsageLimitAccount{
			ID:      T3OpaqueCardID(card.CardID),
			Label:   cardLabel,
			Windows: windows,
		})
	}
	return accounts, nil
}
