package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
)

// Publishes the ACTUAL outer Go DTO, not a mock HTTP route. Optional workspace
// output is restricted to evidence/run336 and does not modify contract inputs.
func TestFulfillmentOuterWireAndEvidence(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	a := fulfillment.Aggregate{Identity: fulfillment.Identity{UserID: 201, SubscriptionID: 301, GroupID: 401}, Card: fulfillment.Card{AccountID: 101, Capacity: "140"}, CapacitySource: "db328-r1:approved_card_capacity", Coverage: "pending"}
	p, err := fulfillment.Project(a, now)
	if err != nil {
		t.Fatal(err)
	}
	dto := AuthorizedAccountsUsageProjection{Accounts: []UserAuthorizedAccountUsage{{Fulfillment: &p, AccountID: 101, SubscriptionID: 301, GroupID: 401, Name: "Business card", Status: "pending", Source: "persisted_fulfillment", CumulativeScope: "subscription_service_period"}}, SubscriptionSummaries: []AuthorizedSubscriptionSummary{}}
	outer := struct {
		Code    int                               `json:"code"`
		Message string                            `json:"message"`
		Data    AuthorizedAccountsUsageProjection `json:"data"`
	}{0, "success", dto}
	raw, err := json.MarshalIndent(outer, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err = json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	card := wire["data"].(map[string]any)["accounts"].([]any)[0].(map[string]any)
	business := card["fulfillment"].(map[string]any)
	if business["actual_cost_usd"] != nil || business["coverage"] != "pending" || card["upstream_usage"] != nil {
		t.Fatal(string(raw))
	}
	root := os.Getenv("FULFILLMENT_WORKSPACE")
	if root == "" {
		return
	}
	dir := filepath.Join(root, "evidence", "run336")
	schema, err := os.ReadFile(filepath.Join(root, "contracts", "fulfillment-v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(schema) {
		t.Fatal("invalid frozen schema")
	}
	wireSchema, err := os.ReadFile(filepath.Join(dir, "authorized-accounts.wire.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(wireSchema) {
		t.Fatal("invalid outer schema")
	}
	files := map[string][]byte{"authorized-accounts.pending.wire.json": append(raw, '\n'), "fulfillment-v1.schema.json": schema, "authorized-accounts.wire.schema.json": wireSchema}
	manifest := map[string]string{}
	for name, data := range files {
		sum := sha256.Sum256(data)
		manifest[name] = hex.EncodeToString(sum[:])
		if err = os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "wire-sha256.json"), append(data, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
}
