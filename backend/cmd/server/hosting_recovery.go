package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/lib/pq"
)

const maxHostingIDBytes = 19

// Detect hosting flags even after a positional argument, where flag.Parse
// would stop and could otherwise fall through to normal startup.
func hasHostingRecoveryArgs(args []string) bool {
	for _, arg := range args {
		name, ok := strings.CutPrefix(arg, "-")
		if !ok {
			continue
		}
		name, _, _ = strings.Cut(strings.TrimPrefix(name, "-"), "=")
		switch name {
		case "recover-hosting-usage", "hosting-apply", "hosting-user-id", "hosting-subscription-id", "hosting-group-id", "hosting-usage-ids", "hosting-dsn", "hosting-scopes":
			return true
		}
	}
	return false
}

var errHostingRecoveryFlag = errors.New("invalid or repeated hosting recovery flag")

type hostingRecoveryBool struct {
	value bool
	set   bool
}

func (b *hostingRecoveryBool) String() string   { return strconv.FormatBool(b.value) }
func (b *hostingRecoveryBool) IsBoolFlag() bool { return true }
func (b *hostingRecoveryBool) Set(raw string) error {
	if b.set || (raw != "true" && raw != "false") {
		return errHostingRecoveryFlag
	}
	b.value, b.set = raw == "true", true
	return nil
}

func parseHostingID(raw string) (int64, bool) {
	if len(raw) == 0 || len(raw) > maxHostingIDBytes {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0 && strconv.FormatInt(id, 10) == raw
}

func parseHostingRecoveryIDs(raw string) ([]int64, bool) {
	const maxIDs = hosting.MaxRecordRecoveryIDs
	if len(raw) == 0 || len(raw) > maxIDs*(maxHostingIDBytes+1)-1 || strings.Count(raw, ",") >= maxIDs {
		return nil, false
	}
	parts := strings.Split(raw, ",")
	ids := make([]int64, 0, len(parts))
	seen := make(map[int64]bool, len(parts))
	for _, part := range parts {
		id, ok := parseHostingID(part)
		if !ok || seen[id] {
			return nil, false
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, true
}

func hostingRecoveryScopeAllowed(raw string, scope hosting.RequestWindowScope) bool {
	const maxScopes = 64
	if len(raw) == 0 || len(raw) > maxScopes*3*(maxHostingIDBytes+1)-1 || strings.Count(raw, ",") >= maxScopes {
		return false
	}
	if scope.SubscriptionID == nil || *scope.SubscriptionID <= 0 {
		return false
	}
	want := [3]int64{scope.UserID, *scope.SubscriptionID, scope.GroupID}
	seen := make(map[[3]int64]bool)
	for _, entry := range strings.Split(raw, ",") {
		parts := strings.SplitN(entry, ":", 4)
		if len(parts) != 3 {
			return false
		}
		var tuple [3]int64
		for i, part := range parts {
			id, ok := parseHostingID(part)
			if !ok {
				return false
			}
			tuple[i] = id
		}
		if seen[tuple] {
			return false
		}
		seen[tuple] = true
	}
	return seen[want]
}

type hostingRecoveryReport struct {
	Mode     string                       `json:"mode"`
	Results  []hosting.RecordRecoveryItem `json:"results"`
	Error    string                       `json:"error,omitempty"`
	ExitCode int                          `json:"exit_code"`
}

func runHostingRecovery(args []string) int {
	// A dedicated flag set rejects setup/version/billing recovery and suppresses
	// flag diagnostics that could echo arguments.
	flags := flag.NewFlagSet("hosting recovery", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var selected, apply hostingRecoveryBool
	flags.Var(&selected, "recover-hosting-usage", "Inspect exact hosting usage recovery")
	flags.Var(&apply, "hosting-apply", "Apply eligible hosting usage recovery")
	var user, subscription, group, usageIDs, dsn, scopes string
	for name, dst := range map[string]*string{
		"hosting-user-id": &user, "hosting-subscription-id": &subscription,
		"hosting-group-id": &group, "hosting-usage-ids": &usageIDs,
		"hosting-dsn": &dsn, "hosting-scopes": &scopes,
	} {
		flags.Func(name, "Required hosting recovery argument", func(raw string) error {
			if *dst != "" || raw == "" {
				return errHostingRecoveryFlag
			}
			*dst = raw
			return nil
		})
	}
	if err := flags.Parse(args); err != nil || !selected.value || flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "hosting recovery: invalid invocation")
		return 2
	}
	userID, userOK := parseHostingID(user)
	subscriptionID, subscriptionOK := parseHostingID(subscription)
	groupID, groupOK := parseHostingID(group)
	ids, idsOK := parseHostingRecoveryIDs(usageIDs)
	if !userOK || !subscriptionOK || !groupOK || !idsOK {
		fmt.Fprintln(os.Stderr, "hosting recovery: invalid or missing IDs")
		return 2
	}
	subID := subscriptionID
	scope := hosting.RequestWindowScope{UserID: userID, SubscriptionID: &subID, GroupID: groupID}
	if strings.TrimSpace(dsn) == "" {
		fmt.Fprintln(os.Stderr, "hosting recovery: --hosting-dsn required")
		return 2
	}
	if !hostingRecoveryScopeAllowed(scopes, scope) {
		fmt.Fprintln(os.Stderr, "hosting recovery: scope not authorized")
		return 2
	}

	report := hostingRecoveryReport{Mode: "preview"}
	if apply.value {
		report.Mode = "apply"
	}
	db, err := openHostingRecoveryDB(dsn)
	if err != nil {
		report.Results, report.Error = uncheckedHostingRecovery(ids), "inspection_failed"
	} else {
		defer func() { _ = db.Close() }()
		report.Results, report.Error = recoverHostingBatch(db, scope, ids, apply.value)
	}
	if report.Error != "" {
		report.ExitCode = 1
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		fmt.Fprintln(os.Stderr, "hosting recovery: could not write report")
		return 1
	}
	return report.ExitCode
}

func openHostingRecoveryDB(dsn string) (*sql.DB, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		var err error
		dsn, err = pq.ParseURL(dsn)
		if err != nil {
			return nil, err
		}
	}
	// The last value wins, and two spaces keep the option separate even if
	// a trailing backslash in an unquoted value consumes the first space.
	return sql.Open("postgres", dsn+"  connect_timeout=3")
}

func uncheckedHostingRecovery(ids []int64) []hosting.RecordRecoveryItem {
	items := make([]hosting.RecordRecoveryItem, 0, len(ids))
	for _, id := range ids {
		items = append(items, hosting.RecordRecoveryItem{UsageLogID: id, Status: hosting.RecordRecoveryNotChecked})
	}
	return items
}

func hasHostingRecoveryStatus(items []hosting.RecordRecoveryItem, status hosting.RecordRecoveryStatus) bool {
	for _, item := range items {
		if item.Status == status {
			return true
		}
	}
	return false
}

func recoverHostingBatch(db *sql.DB, scope hosting.RequestWindowScope, ids []int64, apply bool) ([]hosting.RecordRecoveryItem, string) {
	ctx := context.Background()
	before, err := hosting.InspectRecordRecovery(ctx, db, scope, ids)
	if err != nil {
		return uncheckedHostingRecovery(ids), "inspection_failed"
	}
	if hasHostingRecoveryStatus(before, hosting.RecordRecoverySourceNotVisible) {
		return before, "source_not_visible"
	}
	if !apply || !hasHostingRecoveryStatus(before, hosting.RecordRecoveryEligible) {
		return before, ""
	}

	applyErr := hosting.ApplyRecordRecovery(ctx, db, scope, before)
	// A lost commit ACK is not a reason to retry. Read back the exact set
	// with a fresh deadline and report stored state, not who wrote it.
	after, err := hosting.InspectRecordRecovery(ctx, db, scope, ids)
	if err != nil {
		after = uncheckedHostingRecovery(ids)
	}
	if applyErr != nil {
		return after, "recovery_failed"
	}
	if err != nil {
		return after, "post_apply_inspection_failed"
	}
	if hasHostingRecoveryStatus(after, hosting.RecordRecoverySourceNotVisible) {
		return after, "source_not_visible"
	}
	for i, item := range before {
		if item.Status == hosting.RecordRecoveryEligible && !after[i].ProvesAssignmentOf(item) {
			return after, "assignment_not_proven"
		}
	}
	return after, ""
}
