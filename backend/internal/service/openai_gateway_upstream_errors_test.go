package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIOverloadRetryAfterSecondsFromHeaders(t *testing.T) {
	retryAfter := openAIOverloadRetryAfterSecondsFromHeaders(http.Header{"Retry-After": []string{"354"}})
	require.NotNil(t, retryAfter)
	require.Equal(t, 354, *retryAfter)
	require.Nil(t, openAIOverloadRetryAfterSecondsFromHeaders(http.Header{"Retry-After": []string{"invalid"}}))
}

func TestOpenAIExplicitOverload_MessageOnlyWithoutCode(t *testing.T) {
	require.True(t, isOpenAIExplicitOverload(http.StatusServiceUnavailable, "", []byte(`{"response":{"error":{"code":"","message":"Our servers are currently overloaded. Please try again later."}}}`)))
	require.True(t, isOpenAIExplicitOverload(http.StatusBadGateway, "Our servers are currently overloaded. Please try again later.", nil))
	require.False(t, isOpenAIExplicitOverload(http.StatusServiceUnavailable, "Service temporarily unavailable", nil))
	// Existing 529 behavior remains covered by its dedicated regression suite.
}

func TestOpenAIOverloadCooldown(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	fallback := 5 * time.Minute
	futureHTTPDate := now.Add(90 * time.Second).Format(http.TimeFormat)

	tests := []struct {
		name       string
		headers    http.Header
		body       string
		fallback   time.Duration
		wantSource RetryAfterSource
		wantUntil  time.Time
	}{
		{
			name:       "numeric retry after",
			headers:    http.Header{"Retry-After": []string{"320"}},
			wantSource: RetryAfterSourceHeader,
			wantUntil:  now.Add(320 * time.Second),
		},
		{
			name:       "http date retry after",
			headers:    http.Header{"Retry-After": []string{futureHTTPDate}},
			wantSource: RetryAfterSourceHTTPDate,
			wantUntil:  now.Add(90 * time.Second),
		},
		{
			name:       "structured body retry after",
			body:       `{"error":{"headers":{"retry-after":"45"}}}`,
			wantSource: RetryAfterSourceHeader,
			wantUntil:  now.Add(45 * time.Second),
		},
		{
			name:       "missing retry after falls back",
			wantSource: RetryAfterSourceFallback,
			wantUntil:  now.Add(fallback),
		},
		{
			name:       "malformed retry after falls back",
			headers:    http.Header{"Retry-After": []string{"not-a-delay"}},
			wantSource: RetryAfterSourceInvalid,
			wantUntil:  now.Add(fallback),
		},
		{
			name:       "past http date falls back",
			headers:    http.Header{"Retry-After": []string{now.Add(-time.Minute).Format(http.TimeFormat)}},
			wantSource: RetryAfterSourceInvalid,
			wantUntil:  now.Add(fallback),
		},
		{
			name:       "zero falls back",
			headers:    http.Header{"Retry-After": []string{"0"}},
			wantSource: RetryAfterSourceInvalid,
			wantUntil:  now.Add(fallback),
		},
		{
			name:       "negative falls back",
			headers:    http.Header{"Retry-After": []string{"-1"}},
			wantSource: RetryAfterSourceInvalid,
			wantUntil:  now.Add(fallback),
		},
		{
			name:       "long delay is capped",
			headers:    http.Header{"Retry-After": []string{"7200"}},
			wantSource: RetryAfterSourceHeader,
			wantUntil:  now.Add(openAIAccountOverloadMaxCooldown),
		},
		{
			name:       "nonfinite delay falls back",
			headers:    http.Header{"Retry-After": []string{"+Inf"}},
			wantSource: RetryAfterSourceInvalid,
			wantUntil:  now.Add(fallback),
		},
		{
			name:       "oversized fallback is capped",
			headers:    http.Header{},
			fallback:   2 * time.Hour,
			wantSource: RetryAfterSourceFallback,
			wantUntil:  now.Add(openAIAccountOverloadMaxCooldown),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			caseFallback := tt.fallback
			if caseFallback == 0 {
				caseFallback = fallback
			}
			gotUntil, gotSource := openAIOverloadCooldownUntil(now, tt.headers, []byte(tt.body), caseFallback)
			require.Equal(t, tt.wantSource, gotSource)
			require.Equal(t, tt.wantUntil, gotUntil)
			require.True(t, gotUntil.After(now))
			require.LessOrEqual(t, gotUntil.Sub(now), openAIAccountOverloadMaxCooldown)
		})
	}
}
