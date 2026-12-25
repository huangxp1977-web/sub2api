package service

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

type noFulfillmentAccountRepo struct{ AccountRepository }
type noFulfillmentGroupRepo struct{ GroupRepository }
type noFulfillmentHTTPUpstream struct{ HTTPUpstream }

func TestBackendHasNoLegacyFulfillmentReferences(t *testing.T) {
	backendDir, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(backendDir, "go.mod"))

	_, err = os.Stat(filepath.Join(backendDir, "internal", "fulfillment"))
	require.Error(t, err, "legacy internal/fulfillment directory must not exist")
	require.True(t, os.IsNotExist(err), "expected not-exist error for internal/fulfillment, got: %v", err)

	forbidden := []string{
		"internal/fulfillment",
		"FULFILLMENT_DB328_ENABLED",
		"FULFILLMENT_DB328_SCOPES",
		"FULFILLMENT_BINARY_SHA256",
		"FULFILLMENT_CONTRACT_SHA256",
	}

	err = filepath.WalkDir(backendDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || filepath.Ext(path) != ".go" {
			return nil
		}
		if filepath.Base(path) == "claude_supply_identity_no_fulfillment_test.go" {
			return nil
		}
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		text := string(content)
		for _, needle := range forbidden {
			require.NotContainsf(t, text, needle, "file %s still contains legacy fulfillment reference %q", path, needle)
		}
		return nil
	})
	require.NoError(t, err)
}

func TestNewReasoningSupply_IgnoresLegacyFulfillmentEnvVars(t *testing.T) {
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "bad")

	svc := &GatewayService{
		accountRepo:        noFulfillmentAccountRepo{},
		groupRepo:          noFulfillmentGroupRepo{},
		concurrencyService: &ConcurrencyService{},
		settingService:     &SettingService{},
		httpUpstream:       noFulfillmentHTTPUpstream{},
	}
	keys := &APIKeyService{}
	billing := &BillingCacheService{}
	ingressKey := &APIKey{ID: 1, UserID: 2, Key: "sk-test-key"}
	original := &UserSubscription{ID: 3, UserID: 2, GroupID: 4}
	body := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)

	selector, transports := svc.NewReasoningSupply(keys, nil, billing, ingressKey, "127.0.0.1", original, body, "claude-sonnet-4-5")
	require.NotNil(t, selector)
	require.NotNil(t, transports)
}
