//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type claudeSupplyAdmissionSettingRepo struct {
	SettingRepository
	value string
}

func (r claudeSupplyAdmissionSettingRepo) GetValue(_ context.Context, _ string) (string, error) {
	return r.value, nil
}

func TestClaudeSupplyAdmissionLegacyPurposeAndNoExpiryRemainEligible(t *testing.T) {
	changedAt := time.Now().UTC().Truncate(time.Second)
	raw := fmt.Sprintf(`{
		"account_id":79,
		"revision":1,
		"state":"enabled",
		"purpose":"identity-model-query",
		"platform":"anthropic",
		"auth_type":"apikey",
		"authorization_ref":"offline fixture",
		"order":1,
		"binding":"offline binding",
		"approved_by":2,
		"changed_at":%q
	}`, changedAt.Format(time.RFC3339))

	settings := NewSettingService(claudeSupplyAdmissionSettingRepo{value: raw}, nil)
	record, rawPtr, err := settings.loadClaudeSupplyAccountAdmission(context.Background(), 79)
	require.NoError(t, err)
	require.NotNil(t, rawPtr)
	require.Equal(t, raw, *rawPtr)
	require.True(t, claudeSupplyAdmissionEligible(record, PlatformAnthropic, time.Now()))
}

func TestClaudeSupplyAdmissionExpirySemantics(t *testing.T) {
	now := time.Now()
	order := 1
	record := claudeSupplyRecord{ClaudeSupplyAdmission: ClaudeSupplyAdmission{
		AccountID:        79,
		Revision:         1,
		State:            "enabled",
		Platform:         PlatformAnthropic,
		AuthType:         AccountTypeAPIKey,
		AuthorizationRef: "offline fixture",
		Order:            &order,
	}}

	require.True(t, claudeSupplyAdmissionEligible(record, PlatformAnthropic, now))

	zero := time.Time{}
	record.ExpiresAt = &zero
	require.True(t, claudeSupplyAdmissionEligible(record, PlatformAnthropic, now))

	expired := now.Add(-time.Minute)
	record.ExpiresAt = &expired
	require.False(t, claudeSupplyAdmissionEligible(record, PlatformAnthropic, now))

	future := now.Add(time.Minute)
	record.ExpiresAt = &future
	require.True(t, claudeSupplyAdmissionEligible(record, PlatformAnthropic, now))
}

func TestSVGPurposeSupplyAccountAllowedWithoutGroupBinding(t *testing.T) {
	account := &Account{
		ID:          79,
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{"api_key": "offline fixture"},
	}
	selector := &ClaudeSupplySelector{hostingGateway: &GatewayService{}}
	req := ClaudeSupplyRequest{
		GroupID:     123,
		Purpose:     ClaudeSupplySVGPurpose,
		TargetModel: "claude-sonnet-4-5",
	}

	require.Empty(t, account.AccountGroups)
	require.Empty(t, account.GroupIDs)
	require.True(t, selector.svgSupplyAccountAllowed(context.Background(), account, req))
}
