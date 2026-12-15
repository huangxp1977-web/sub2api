//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestHandleOpenAIAccountUpstreamError_529WithoutBodyUsesFallbackCooldown(t *testing.T) {
	repo := &overloadAccountRepoStub{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	gateway := &OpenAIGatewayService{rateLimitService: svc}
	account := &Account{ID: 5290, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	before := time.Now()

	shouldDisable := gateway.handleOpenAIAccountUpstreamError(context.Background(), account, 529, nil, nil, "gpt-6.1-terra")

	require.False(t, shouldDisable)
	require.Equal(t, 1, repo.overloadCalls)
	require.True(t, repo.lastOverloadEnd.After(before.Add(9*time.Minute)))
	require.True(t, repo.lastOverloadEnd.Before(before.Add(11*time.Minute)))
}

func TestHandleOpenAIAccountUpstreamError_529UsesRetryAfterCooldown(t *testing.T) {
	repo := &overloadAccountRepoStub{}
	settingsRepo := newMockSettingRepo()
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc.SetSettingService(NewSettingService(settingsRepo, &config.Config{}))
	gateway := &OpenAIGatewayService{rateLimitService: svc}
	account := &Account{ID: 5291, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	before := time.Now()

	shouldDisable := gateway.handleOpenAIAccountUpstreamError(
		context.Background(), account, 529,
		http.Header{"Retry-After": []string{"320"}},
		[]byte(`{"error":{"message":"Our servers are currently overloaded. Please try again later."}}`),
		"gpt-6.1-terra",
	)

	require.False(t, shouldDisable)
	require.Equal(t, 1, repo.overloadCalls)
	require.Equal(t, int64(5291), repo.lastOverloadID)
	require.True(t, repo.lastOverloadEnd.After(before.Add(319*time.Second)))
	require.True(t, repo.lastOverloadEnd.Before(before.Add(321*time.Second)))
	require.Zero(t, repo.errorCalls)
}

func TestHandleOpenAIAccountUpstreamError_503ExplicitOverloadUsesRetryAfterCooldown(t *testing.T) {
	repo := &overloadAccountRepoStub{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	gateway := &OpenAIGatewayService{rateLimitService: svc}
	account := &Account{ID: 5293, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	before := time.Now()

	shouldDisable := gateway.handleOpenAIAccountUpstreamError(
		context.Background(), account, http.StatusServiceUnavailable,
		http.Header{"Retry-After": []string{"367"}},
		[]byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`),
		"gpt-6.2-sol",
	)

	require.False(t, shouldDisable)
	require.Equal(t, 1, repo.overloadCalls)
	require.True(t, repo.lastOverloadEnd.After(before.Add(366*time.Second)))
	require.True(t, repo.lastOverloadEnd.Before(before.Add(368*time.Second)))
}

func TestHandleOpenAIAccountUpstreamError_502OrdinaryDoesNotCooldown(t *testing.T) {
	repo := &overloadAccountRepoStub{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	gateway := &OpenAIGatewayService{rateLimitService: svc}
	account := &Account{ID: 5294, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	shouldDisable := gateway.handleOpenAIAccountUpstreamError(
		context.Background(), account, http.StatusBadGateway, http.Header{"Retry-After": []string{"367"}},
		[]byte(`{"error":{"message":"bad gateway"}}`), "gpt-6.2-sol")

	require.False(t, shouldDisable)
	require.Zero(t, repo.overloadCalls)
}

func TestHandleUpstreamError_OpenAI529UsesRetryAfterCooldown(t *testing.T) {
	repo := &overloadAccountRepoStub{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	account := &Account{ID: 5292, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	before := time.Now()

	svc.HandleUpstreamError(context.Background(), account, 529, http.Header{"Retry-After": []string{"320"}}, []byte(`{"error":{"message":"overloaded"}}`))

	require.Equal(t, 1, repo.overloadCalls)
	require.True(t, repo.lastOverloadEnd.After(before.Add(319*time.Second)))
	require.True(t, repo.lastOverloadEnd.Before(before.Add(321*time.Second)))
	require.Zero(t, repo.errorCalls)
}
