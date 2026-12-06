// Standalone read-only tool: run the value plausibility check over stored
// activities and report verdict distributions for threshold calibration.
//
// Usage:
//
//	DATABASE_URL=postgres://user:pass@localhost:5432/skadia \
//	  go run ./cmd/valuecheck_calibrate -limit 200
//
//	# per-activity detail (candidates, qualities, rules) for chosen ids:
//	go run ./cmd/valuecheck_calibrate -ids <uuid>,<uuid>
//
// Writes NOTHING to the DB: the connection sets default_transaction_read_only,
// every activity is read inside a READ ONLY transaction, and the tool checks
// the setting on startup. No migrations required.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

type config struct {
	userID    string
	limit     int
	ids       []string
	workers   int
	lifts     valuecheck.LiftInclusion
	allSports bool
	jsonlPath string
}

func main() {
	dbURL := flag.String("db-url", os.Getenv("DATABASE_URL"), "PostgreSQL connection string")
	user := flag.String("user", "", "restrict to one user id (uuid)")
	limit := flag.Int("limit", 0, "check only the N most recent activities (0 = all)")
	idList := flag.String("ids", "", "comma-separated activity ids; prints per-activity detail")
	workers := flag.Int("workers", 4, "concurrent workers")
	liftInc := flag.String("lift-inclusion", "unknown", "whether file distances include lift distance: unknown, included, excluded")
	noGPSFilter := flag.Bool("include-no-gps", false, "also check activities without GPS")
	jsonl := flag.String("jsonl", "", "write one JSON line per checked activity (labels + full result) to this file")
	flag.Parse()

	if *dbURL == "" {
		fmt.Fprintln(os.Stderr, "need -db-url or DATABASE_URL")
		os.Exit(2)
	}
	cfg := config{userID: *user, limit: *limit, workers: max(1, *workers), allSports: *noGPSFilter, jsonlPath: *jsonl}
	switch inc := valuecheck.LiftInclusion(*liftInc); inc {
	case valuecheck.LiftsUnknown, valuecheck.LiftsIncluded, valuecheck.LiftsExcluded:
		cfg.lifts = inc
	default:
		fmt.Fprintln(os.Stderr, "-lift-inclusion must be unknown, included or excluded")
		os.Exit(2)
	}
	for s := range strings.SplitSeq(*idList, ",") {
		if s = strings.TrimSpace(s); s != "" {
			cfg.ids = append(cfg.ids, s)
		}
	}

	if err := run(context.Background(), *dbURL, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "valuecheck_calibrate:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dbURL string, cfg config) error {
	pcfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return fmt.Errorf("parse db url: %w", err)
	}
	pcfg.MaxConns = int32(cfg.workers + 1)
	// Read-only at the session level, in addition to the per-activity READ
	// ONLY transactions below.
	pcfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer pool.Close()

	var ro string
	if err := pool.QueryRow(ctx, `SHOW transaction_read_only`).Scan(&ro); err != nil {
		return fmt.Errorf("check read-only: %w", err)
	}
	if ro != "on" {
		return fmt.Errorf("session is not read-only (transaction_read_only=%s)", ro)
	}

	ids, err := candidateIDs(ctx, pool, cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "activities to check: %d (workers=%d, read-only)\n", len(ids), cfg.workers)

	type outcome struct {
		id  string
		rec record
		res valuecheck.Result
		err error
	}
	jobs := make(chan string)
	results := make(chan outcome)
	var wg sync.WaitGroup
	for range cfg.workers {
		wg.Go(func() {
			for id := range jobs {
				rec, res, err := checkOne(ctx, pool, id, cfg)
				results <- outcome{id: id, rec: rec, res: res, err: err}
			}
		})
	}
	go func() {
		for _, id := range ids {
			jobs <- id
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	var jw *json.Encoder
	if cfg.jsonlPath != "" {
		f, err := os.Create(cfg.jsonlPath)
		if err != nil {
			return fmt.Errorf("create jsonl: %w", err)
		}
		defer f.Close()
		jw = json.NewEncoder(f)
	}

	detail := len(cfg.ids) > 0
	t := newTally()
	var done, failed atomic.Int64
	start := time.Now()
	for o := range results {
		n := done.Add(1)
		if o.err != nil {
			failed.Add(1)
			fmt.Fprintf(os.Stderr, "check error: %v\n", o.err)
		} else {
			t.add(o.rec)
			if jw != nil {
				if err := jw.Encode(activityLine{ID: o.id, Class: o.rec.Class, Product: o.rec.Product,
					SourceDevice: o.rec.SourceDevice, Sport: o.rec.Sport, Window: o.rec.Window, Result: o.res}); err != nil {
					return fmt.Errorf("write jsonl: %w", err)
				}
			}
			if detail {
				fmt.Print(formatResult(o.id, o.res))
			}
		}
		if n%25 == 0 || int(n) == len(ids) {
			fmt.Fprintf(os.Stderr, "[%d/%d] failed=%d elapsed=%s\n", n, len(ids), failed.Load(), time.Since(start).Round(time.Second))
		}
	}
	if detail {
		fmt.Println()
	}
	t.write(os.Stdout)
	if failed.Load() > 0 {
		fmt.Printf("\nfailed activities: %d\n", failed.Load())
	}
	return nil
}

func candidateIDs(ctx context.Context, pool *pgxpool.Pool, cfg config) ([]string, error) {
	if len(cfg.ids) > 0 {
		return cfg.ids, nil
	}
	q := `SELECT a.id::text FROM activities a WHERE ($1 = '' OR a.user_id::text = $1)`
	if !cfg.allSports {
		q += ` AND a.has_gps`
	}
	q += ` ORDER BY a.started_at DESC`
	args := []any{cfg.userID}
	if cfg.limit > 0 {
		q += ` LIMIT $2`
		args = append(args, cfg.limit)
	}
	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan activity id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// checkOne loads one activity inside a READ ONLY transaction and checks it.
func checkOne(ctx context.Context, pool *pgxpool.Pool, id string, cfg config) (record, valuecheck.Result, error) {
	var zero valuecheck.Result
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return record{}, zero, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only transaction

	row, err := loadActivityRow(ctx, tx, id)
	if err != nil {
		return record{}, zero, err
	}
	ci, _, err := database.LoadValueCheckInputTx(ctx, tx, id, row.fileValues(), row.ElevationSource == valuecheck.AltitudeSourceDEM)
	if err != nil {
		return record{}, zero, err
	}
	// The flag lets calibration runs try other lift inclusions than the
	// production default.
	ci.LiftInclusion = cfg.lifts
	in := ci.Input
	res := valuecheck.Check(ci)

	rec := newRecord(classifySource(row.Format, row.PlatformLinked), deviceLabel(row.DeviceName, row.DeviceManufacturer, row.DeviceProductID), res)
	rec.SourceDevice = row.SourceDevice
	if rec.SourceDevice == "" {
		rec.SourceDevice = noDeviceLabel
	}
	rec.Sport = row.Sport
	times := make([]time.Time, len(in.Points))
	for i := range in.Points {
		times[i] = in.Points[i].Time
	}
	rec.Window = windowStatus(in.Start, in.End, times)
	return rec, res, nil
}

// activityLine is one line of the -jsonl output.
type activityLine struct {
	ID           string            `json:"id"`
	Class        string            `json:"class"`
	Product      string            `json:"product"`
	SourceDevice string            `json:"source_device"`
	Sport        string            `json:"sport"`
	Window       string            `json:"window"`
	Result       valuecheck.Result `json:"result"`
}
