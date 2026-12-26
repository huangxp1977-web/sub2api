package service

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/stretchr/testify/require"
)

type stubOfficialSampleRecorder struct {
	mu      sync.Mutex
	samples []hosting.OfficialUsageSample
	err     error
}

func (s *stubOfficialSampleRecorder) RecordOfficialUsageSample(_ context.Context, sample hosting.OfficialUsageSample) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.samples = append(s.samples, sample)
	return s.err
}

func (s *stubOfficialSampleRecorder) list() []hosting.OfficialUsageSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]hosting.OfficialUsageSample, len(s.samples))
	copy(out, s.samples)
	return out
}

type noopExtraAccountRepo struct {
	AccountRepository
}

func (n *noopExtraAccountRepo) UpdateExtra(context.Context, int64, map[string]any) error { return nil }

func TestRateLimitService_PassiveSampleCaptureIsDedupedAndBestEffort(t *testing.T) {
	reset5h := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Second)
	reset7d := time.Now().UTC().Add(5 * 24 * time.Hour).Truncate(time.Second)

	makeHeaders := func(u5, u7 string) http.Header {
		h := http.Header{}
		h.Set("anthropic-ratelimit-unified-5h-utilization", u5)
		h.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(reset5h.Unix(), 10))
		h.Set("anthropic-ratelimit-unified-7d-utilization", u7)
		h.Set("anthropic-ratelimit-unified-7d-reset", strconv.FormatInt(reset7d.Unix(), 10))
		return h
	}

	t.Run("records_dedupes_and_re_records_on_delta", func(t *testing.T) {
		rec := &stubOfficialSampleRecorder{}
		svc := NewRateLimitService(&noopExtraAccountRepo{}, nil, nil, nil, nil)
		svc.SetOfficialUsageSampleRecorder(rec)

		acct := &Account{
			ID:          101,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeOAuth,
			Credentials: map[string]any{"plan_type": "pro"},
		}

		// 1st call: records both 5h and 7d
		svc.samplePassiveUsageFromHeaders(context.Background(), acct, makeHeaders("0.20", "0.10"))
		require.Len(t, rec.list(), 2)

		// 2nd call with delta < 0.01 on same reset: deduped (0 new writes)
		svc.samplePassiveUsageFromHeaders(context.Background(), acct, makeHeaders("0.205", "0.104"))
		require.Len(t, rec.list(), 2)

		// 3rd call with delta >= 0.01 on 5h only: records 1 new sample
		svc.samplePassiveUsageFromHeaders(context.Background(), acct, makeHeaders("0.22", "0.105"))
		got := rec.list()
		require.Len(t, got, 3)
		require.Equal(t, hosting.Window5h, got[2].WindowKind)
		require.Equal(t, "pro", got[2].PlanCode)
		require.Equal(t, 0.22, got[2].Utilization)
	})

	t.Run("recorder_error_is_best_effort_and_non_fatal", func(t *testing.T) {
		rec := &stubOfficialSampleRecorder{err: errors.New("db write timeout")}
		svc := NewRateLimitService(&noopExtraAccountRepo{}, nil, nil, nil, nil)
		svc.SetOfficialUsageSampleRecorder(rec)

		acct := &Account{
			ID:          102,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeSetupToken,
			Credentials: map[string]any{"plan_type": "max"},
		}
		require.NotPanics(t, func() {
			svc.samplePassiveUsageFromHeaders(context.Background(), acct, makeHeaders("0.30", "0.15"))
		})
		require.Len(t, rec.list(), 2)
	})

	t.Run("ignores_non_anthropic_and_apikey_accounts", func(t *testing.T) {
		rec := &stubOfficialSampleRecorder{}
		svc := NewRateLimitService(&noopExtraAccountRepo{}, nil, nil, nil, nil)
		svc.SetOfficialUsageSampleRecorder(rec)

		for _, acct := range []*Account{
			{ID: 201, Platform: PlatformAnthropic, Type: AccountTypeAPIKey},
			{ID: 202, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
			{ID: 203, Platform: PlatformAntigravity, Type: AccountTypeOAuth},
		} {
			svc.samplePassiveUsageFromHeaders(context.Background(), acct, makeHeaders("0.40", "0.20"))
		}
		require.Empty(t, rec.list())
	})
}
