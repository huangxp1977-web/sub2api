package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/lib/pq"
)

const (
	batchMax = 500
	oldType  = "api_error"
	newType  = "subscription_error"
)

type Mode string

const (
	modePreview  Mode = "preview"
	modeApply    Mode = "apply"
	modeRollback Mode = "rollback"
)

type Options struct {
	Mode         Mode
	From, Before time.Time
	ManifestPath string
}

type Candidate struct {
	ID      int64  `json:"id"`
	Code    string `json:"code"`
	OldType string `json:"old_type"`
}

type Manifest struct {
	From   time.Time   `json:"from"`
	Before time.Time   `json:"before"`
	Rows   []Candidate `json:"rows"`
}

func parseArgs(args []string) (Options, error) {
	fs := flag.NewFlagSet("reclassify-subscription-error-logs", flag.ContinueOnError)
	from := fs.String("from", "", "inclusive RFC3339 start")
	before := fs.String("before", "", "exclusive RFC3339 end")
	mode := fs.String("mode", string(modePreview), "preview, apply, or rollback")
	path := fs.String("manifest", "", "approved preview manifest (required for apply or rollback)")
	if err := fs.Parse(args); err != nil {
		return Options{}, err
	}
	start, err1 := time.Parse(time.RFC3339, *from)
	end, err2 := time.Parse(time.RFC3339, *before)
	if err1 != nil || err2 != nil || !start.Before(end) || fs.NArg() != 0 {
		return Options{}, errors.New("provide --from and --before as increasing RFC3339 bounds")
	}
	switch Mode(*mode) {
	case modePreview:
		if *path != "" {
			return Options{}, errors.New("preview writes its manifest to stdout; do not pass --manifest")
		}
	case modeApply, modeRollback:
		if *path == "" {
			return Options{}, errors.New("apply or rollback requires --manifest")
		}
	default:
		return Options{}, errors.New("mode must be preview, apply, or rollback")
	}
	return Options{Mode: Mode(*mode), From: start.UTC(), Before: end.UTC(), ManifestPath: *path}, nil
}

func decodeManifest(r io.Reader, from, before time.Time) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(io.LimitReader(r, 128<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, errors.New("invalid manifest JSON")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("unexpected data after manifest")
	}
	return m, validateManifest(m, from, before)
}

func validateManifest(m Manifest, from, before time.Time) error {
	if !m.From.Equal(from) || !m.Before.Equal(before) || m.Rows == nil || len(m.Rows) > batchMax {
		return fmt.Errorf("manifest must match the window and contain at most %d rows", batchMax)
	}
	last := int64(0)
	for _, row := range m.Rows {
		if row.ID <= last || row.OldType != oldType || (row.Code != "SUBSCRIPTION_NOT_FOUND" && row.Code != "SUBSCRIPTION_INVALID") {
			return errors.New("manifest contains unsorted, duplicate, or ineligible rows")
		}
		last = row.ID
	}
	return nil
}

func loadCandidates(ctx context.Context, tx *sql.Tx, from, before time.Time, mode Mode, approvedIDs []int64) ([]Candidate, error) {
	q := `SELECT e.id, reason.code, e.error_type
		FROM ops_error_logs e
		CROSS JOIN LATERAL (SELECT CASE WHEN pg_input_is_valid(e.error_body, 'jsonb') THEN e.error_body::jsonb->>'code' END AS code) reason
		WHERE e.created_at >= $1 AND e.created_at < $2 AND e.status_code = 403
		  AND e.error_phase = 'request' AND e.error_source = 'client_request' AND e.is_business_limited IS TRUE
		  AND e.account_id IS NULL AND e.upstream_status_code IS NULL
		  AND COALESCE(e.upstream_error_message,'') = '' AND COALESCE(e.upstream_error_detail,'') = ''
		  AND COALESCE(NULLIF(btrim(e.upstream_errors::text),''),'[]') IN ('[]','null')
		  AND reason.code IN ('SUBSCRIPTION_NOT_FOUND','SUBSCRIPTION_INVALID')`
	args := []any{from, before, oldType}
	if mode == modePreview {
		q += ` AND e.error_type = $3 ORDER BY e.id LIMIT 501`
	} else {
		q += ` AND e.error_type IN ($3,$4) AND e.id = ANY($5::bigint[]) ORDER BY e.id FOR UPDATE OF e`
		args = append(args, newType, pq.Array(approvedIDs))
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query subscription log candidates: %w", err)
	}
	defer rows.Close()
	out := make([]Candidate, 0)
	for rows.Next() {
		var row Candidate
		if err := rows.Scan(&row.ID, &row.Code, &row.OldType); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > batchMax {
		return nil, fmt.Errorf("more than %d candidates; split the time window", batchMax)
	}
	return out, nil
}

func runBackfill(ctx context.Context, db *sql.DB, opt Options, approved Manifest) (Manifest, int64, error) {
	preview := opt.Mode == modePreview
	if !preview {
		if opt.Mode != modeApply && opt.Mode != modeRollback {
			return Manifest{}, 0, errors.New("invalid write mode")
		}
		if err := validateManifest(approved, opt.From, opt.Before); err != nil {
			return Manifest{}, 0, err
		}
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: preview})
	if err != nil {
		return Manifest{}, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '15s'; SET LOCAL lock_timeout = '2s'`); err != nil {
		return Manifest{}, 0, err
	}
	ids := make([]int64, 0, len(approved.Rows))
	for _, c := range approved.Rows {
		ids = append(ids, c.ID)
	}
	rows, err := loadCandidates(ctx, tx, opt.From, opt.Before, opt.Mode, ids)
	if err != nil {
		return Manifest{}, 0, err
	}
	if preview {
		m := Manifest{From: opt.From, Before: opt.Before, Rows: rows}
		return m, 0, tx.Commit()
	}
	if len(rows) != len(approved.Rows) {
		return Manifest{}, 0, errors.New("candidate set changed since preview; no rows updated")
	}
	from, to := oldType, newType
	if opt.Mode == modeRollback {
		from, to = to, from
	}
	ready := 0
	for i, r := range rows {
		if r.ID != approved.Rows[i].ID || r.Code != approved.Rows[i].Code {
			return Manifest{}, 0, errors.New("candidate identity changed since preview; no rows updated")
		}
		if r.OldType == from {
			ready++
		}
	}
	if ready == 0 {
		return Manifest{}, 0, tx.Commit()
	}
	if ready != len(rows) {
		return Manifest{}, 0, errors.New("manifest contains mixed classifications; no rows updated")
	}
	res, err := tx.ExecContext(ctx, `UPDATE ops_error_logs SET error_type=$1 WHERE error_type=$2 AND id=ANY($3::bigint[])`, to, from, pq.Array(ids))
	if err != nil {
		return Manifest{}, 0, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != int64(len(rows)) {
		return Manifest{}, 0, errors.New("affected count differs from manifest; transaction rolled back")
	}
	if err := tx.Commit(); err != nil {
		return Manifest{}, 0, err
	}
	return Manifest{}, n, nil
}

func main() {
	opt, err := parseArgs(os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}
	var approved Manifest
	if opt.Mode != modePreview {
		f, err := os.Open(opt.ManifestPath)
		if err != nil {
			log.Fatal(err)
		}
		approved, err = decodeManifest(f, opt.From, opt.Before)
		_ = f.Close()
		if err != nil {
			log.Fatal(err)
		}
	}
	cfg, err := config.LoadForBootstrap()
	if err != nil {
		log.Fatal("load Sub2API database configuration")
	}
	db, err := sql.Open("postgres", cfg.Database.DSN())
	if err != nil {
		log.Fatal("initialize PostgreSQL connection")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	m, n, err := runBackfill(ctx, db, opt, approved)
	if err != nil {
		log.Fatal(err)
	}
	if opt.Mode == modePreview {
		enc := json.NewEncoder(os.Stdout)
		if err := enc.Encode(m); err != nil {
			log.Fatal(err)
		}
		return
	}
	fmt.Printf("mode=%s updated=%d\n", opt.Mode, n)
}
