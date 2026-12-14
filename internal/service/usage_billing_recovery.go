package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/fulfillment"
)

// BillingJournal contains priced commands, never prompts, account credentials or
// hydrated domain objects. Its private persistent directory is a trust boundary.
type BillingJournal struct{ Dir string }
type billingJournalEvent struct {
	Version   int
	Command   *UsageBillingCommand
	Admission json.RawMessage
}

func DefaultBillingJournal() BillingJournal {
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = "/app/data"
	}
	return BillingJournal{Dir: filepath.Join(dir, "usage-billing-journal-v1")}
}

func (j BillingJournal) prepare() error {
	if !filepath.IsAbs(j.Dir) {
		return errors.New("billing journal requires absolute persistent DATA_DIR")
	}
	if err := os.MkdirAll(j.Dir, 0700); err != nil {
		return err
	}
	fi, err := os.Lstat(j.Dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
		return errors.New("billing journal must be a private directory (0700)")
	}
	// Persist creation of the journal directory itself before any event effects.
	return syncBillingDir(filepath.Dir(j.Dir))
}

func syncBillingDir(dir string) error {
	f, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}

// Retain publishes a complete immutable normalized snapshot before any effects.
// Content-addressed events preserve distinct already-consumed attempts; the
// established financial fingerprint/dedup remains the sole charge authority.
func (j BillingJournal) Retain(c *UsageBillingCommand) (string, error) {
	if c == nil || c.UsageLog == nil {
		return "", errors.New("billing journal requires original usage")
	}
	if err := j.prepare(); err != nil {
		return "", err
	}
	snapshot := *c
	snapshot.ManagedRecovery = true
	snapshot.Admission = nil
	log := *c.UsageLog
	log.User = nil
	log.APIKey = nil
	log.Account = nil
	log.Group = nil
	log.Subscription = nil
	snapshot.UsageLog = &log
	b, e := json.Marshal(billingJournalEvent{1, &snapshot, fulfillment.MarshalRecoveryAdmission(c.Admission)})
	if e != nil {
		return "", e
	}
	sum := sha256.Sum256(b)
	name := hex.EncodeToString(sum[:]) + ".json"
	path := filepath.Join(j.Dir, name)
	if old, e := os.ReadFile(path); e == nil {
		if !bytes.Equal(old, b) {
			return "", errors.New("billing journal content conflict")
		}
		// A racing publisher may have linked before its directory sync.
		return path, syncBillingDir(j.Dir)
	} else if !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	f, e := os.CreateTemp(j.Dir, ".capture-")
	if e != nil {
		return "", e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, e = f.Write(b); e != nil {
		f.Close()
		return "", e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return "", e
	}
	if e = f.Close(); e != nil {
		return "", e
	}
	// Link is no-replace: a second writer can never overwrite an existing event.
	if e = os.Link(tmp, path); e != nil && !errors.Is(e, os.ErrExist) {
		return "", e
	}
	if e = syncBillingDir(j.Dir); e != nil {
		return "", e
	}
	return path, nil
}

func (j BillingJournal) Complete(path string) error {
	if filepath.Dir(path) != j.Dir {
		return errors.New("billing journal path outside journal")
	}
	if e := os.Remove(path); e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	return syncBillingDir(j.Dir)
}

// Replay is an independent disk-only recovery entry. The repository repeats
// identity locking, canonical checks and original financial dedup. Errors leave
// the immutable event in place; no upstream requests, pricing or scope rewrite.
func (j BillingJournal) Replay(ctx context.Context, repo UsageBillingRepository) (int, error) {
	if repo == nil {
		return 0, errors.New("billing recovery repository required")
	}
	if e := j.prepare(); e != nil {
		return 0, e
	}
	entries, e := os.ReadDir(j.Dir)
	if e != nil {
		return 0, e
	}
	completed := 0
	var failures []error
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(j.Dir, entry.Name())
		fi, e := os.Lstat(path)
		if e != nil {
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			return completed, e
		}
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
			failures = append(failures, fmt.Errorf("unsafe journal event %s", entry.Name()))
			continue
		}
		b, e := os.ReadFile(path)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return completed, e
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:])+".json" != entry.Name() {
			failures = append(failures, fmt.Errorf("journal digest mismatch %s", entry.Name()))
			continue
		}
		var event billingJournalEvent
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if e = dec.Decode(&event); e != nil {
			failures = append(failures, e)
			continue
		}
		if event.Version != 1 || event.Command == nil || event.Command.UsageLog == nil || event.Command.RequestID == "" || event.Command.RequestFingerprint == "" {
			failures = append(failures, errors.New("invalid billing journal event"))
			continue
		}
		// A retained event is managed even when it had no admission proof.
		// Never allow a disabled/moved scope to replay as legacy settlement.
		c := event.Command
		if c.SubscriptionID == nil || c.UsageLog.SubscriptionID == nil || c.UsageLog.GroupID == nil {
			failures = append(failures, fulfillment.ErrConflict)
			continue
		}
		runtime, scopeErr := fulfillment.RuntimeFor(fulfillment.Identity{UserID: c.UserID, SubscriptionID: *c.SubscriptionID, GroupID: *c.UsageLog.GroupID})
		if scopeErr != nil {
			failures = append(failures, scopeErr)
			continue
		}
		if runtime == nil {
			failures = append(failures, fulfillment.ErrConflict)
			continue
		}
		event.Command.Admission, e = fulfillment.RestoreRecoveryAdmission(event.Admission)
		if e != nil {
			failures = append(failures, e)
			continue
		}
		if _, e = repo.Apply(ctx, event.Command); e != nil {
			failures = append(failures, fmt.Errorf("replay %s: %w", entry.Name(), e))
			continue
		}
		if e = j.Complete(path); e != nil {
			failures = append(failures, e)
			continue
		}
		completed++
	}
	return completed, errors.Join(failures...)
}
