package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type journalTestRepo struct {
	UsageBillingRepository
	calls    int
	fail     bool
	received *UsageBillingCommand
}

func (r *journalTestRepo) Apply(_ context.Context, c *UsageBillingCommand) (*UsageBillingApplyResult, error) {
	r.calls++
	r.received = c
	if r.fail {
		return nil, errors.New("identity conflict")
	}
	return &UsageBillingApplyResult{Applied: true}, nil
}
func TestBillingJournalImmutableRecovery(t *testing.T) {
	j := BillingJournal{Dir: filepath.Join(t.TempDir(), "journal")}
	c := &UsageBillingCommand{RequestID: "original", APIKeyID: 7, UserID: 8, SubscriptionCost: 1.23456789, UsageLog: &UsageLog{RequestID: "original", ActualCost: 1.23456789, CreatedAt: time.Now().UTC(), User: &User{Email: "must-not-leak"}, APIKey: &APIKey{Key: "never-journal-credentials"}}}
	c.Normalize()
	sub, group := int64(15), int64(3)
	c.SubscriptionID = &sub
	c.UsageLog.SubscriptionID = &sub
	c.UsageLog.GroupID = &group
	t.Setenv("FULFILLMENT_DB328_ENABLED", "1")
	t.Setenv("FULFILLMENT_DB328_SCOPES", "8:15:3")
	t.Setenv("FULFILLMENT_BINARY_SHA256", strings.Repeat("a", 64))
	t.Setenv("FULFILLMENT_CONTRACT_SHA256", strings.Repeat("b", 64))
	path, e := j.Retain(c)
	if e != nil {
		t.Fatal(e)
	}
	original, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if string(original) == "" {
		t.Fatal("empty")
	}
	c.SubscriptionCost = 999
	c.UsageLog.RequestID = "mutated"
	repo := &journalTestRepo{fail: true}
	if n, e := j.Replay(context.Background(), repo); e == nil || n != 0 {
		t.Fatalf("conflict %d %v", n, e)
	}
	if b, e := os.ReadFile(path); e != nil || string(b) != string(original) {
		t.Fatal("conflict erased/changed event")
	}
	repo.fail = false
	if n, e := j.Replay(context.Background(), repo); e != nil || n != 1 {
		t.Fatalf("recover %d %v", n, e)
	}
	if repo.received.SubscriptionCost != 1.23456789 || repo.received.UsageLog.RequestID != "original" || repo.received.UsageLog.User != nil || repo.received.UsageLog.APIKey != nil {
		t.Fatal("snapshot lost or relations retained")
	}
	if n, e := j.Replay(context.Background(), repo); e != nil || n != 0 {
		t.Fatalf("repeat %d %v", n, e)
	}
}
func TestBillingJournalUnsafeOrCorrupt(t *testing.T) {
	dir := t.TempDir()
	j := BillingJournal{Dir: filepath.Join(dir, "journal")}
	if e := os.Mkdir(j.Dir, 0755); e != nil {
		t.Fatal(e)
	}
	c := &UsageBillingCommand{RequestID: "x", UsageLog: &UsageLog{}}
	if _, e := j.Retain(c); e == nil {
		t.Fatal("public journal accepted")
	}
	if e := os.Chmod(j.Dir, 0700); e != nil {
		t.Fatal(e)
	}
	path, e := j.Retain(c)
	if e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte("corrupt"), 0600); e != nil {
		t.Fatal(e)
	}
	r := &journalTestRepo{}
	if n, e := j.Replay(context.Background(), r); e == nil || n != 0 || r.calls != 0 {
		t.Fatal("corrupt journal applied")
	}
}
