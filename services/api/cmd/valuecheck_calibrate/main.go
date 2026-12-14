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
//	# what a re-evaluation would decide (auto, device_rule, hint, removal)
//	# per metric, by source class and device product:
//	go run ./cmd/valuecheck_calibrate -plan -jsonl /tmp/plan.jsonl
//
//	# with -plan: derive the effective stream of every activity whose plan
//	# yields a non-file distance or elevation-model altitude, and compare
//	# the derived distance and maximum speed with the planned totals, and
//	# the adjusted device-lap distance sum with the planned applied value:
//	go run ./cmd/valuecheck_calibrate -plan -effective
//
//	# per activity: how much of the stored GPS stream the elevation model
//	# covers (database.DEMCoverage) and how long the check took:
//	go run ./cmd/valuecheck_calibrate -dem-coverage -workers 1
//
// Writes NOTHING to the DB: the connection sets default_transaction_read_only,
// every activity is read inside a READ ONLY transaction, the loaders run on a
// transaction wrapper that refuses writes, and the tool checks the setting on
// startup. No migrations required: a database without the value-decision
// schema is read as if it had it, empty (see valueSchema).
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
	// plan: report what a re-evaluation would decide (PlanActivityTotalsTx).
	plan bool
	// effective (with plan): report the effective stream consistency.
	effective bool
	// demCoverage: report the elevation model coverage per activity.
	demCoverage bool
	schema      valueSchema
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
	plan := flag.Bool("plan", false, "report the planned decision per metric (stored decisions, device rules and the auto-correction setting applied)")
	effective := flag.Bool("effective", false, "with -plan: derive the effective stream of each activity with a non-file distance or dem elevation and compare it with the planned totals")
	demCoverage := flag.Bool("dem-coverage", false, "report per activity how much of the stored gps stream the elevation model covers, with the time of the check (use -workers 1 for timings)")
	flag.Parse()

	if *dbURL == "" {
		fmt.Fprintln(os.Stderr, "need -db-url or DATABASE_URL")
		os.Exit(2)
	}
	cfg := config{userID: *user, limit: *limit, workers: max(1, *workers), allSports: *noGPSFilter, jsonlPath: *jsonl, plan: *plan, effective: *effective, demCoverage: *demCoverage}
	switch inc := valuecheck.LiftInclusion(*liftInc); inc {
	case valuecheck.LiftsUnknown, valuecheck.LiftsIncluded, valuecheck.LiftsExcluded:
		cfg.lifts = inc
	default:
		fmt.Fprintln(os.Stderr, "-lift-inclusion must be unknown, included or excluded")
		os.Exit(2)
	}
	if cfg.plan && cfg.lifts != valuecheck.LiftsUnknown {
		fmt.Fprintln(os.Stderr, "-plan uses the production lift inclusion; drop -lift-inclusion")
		os.Exit(2)
	}
	if cfg.effective && !cfg.plan {
		fmt.Fprintln(os.Stderr, "-effective needs -plan")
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
	if cfg.schema, err = detectValueSchema(ctx, pool); err != nil {
		return err
	}
	if !cfg.schema.complete() {
		fmt.Fprintf(os.Stderr, "value schema incomplete, read as empty: %s\n", strings.Join(cfg.schema.missing(), ", "))
	}

	// DEMCoverage reads through the querier it is given; the DB value only
	// carries the method.
	db := &database.DB{Pool: pool, ReadonlyPool: pool}
	var demTiles string
	if cfg.demCoverage {
		if demTiles, err = database.DEMTileFingerprint(ctx, pool); err != nil {
			return err
		}
	}

	ids, err := candidateIDs(ctx, pool, cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "activities to check: %d (workers=%d, read-only)\n", len(ids), cfg.workers)

	type outcome struct {
		id   string
		rec  record
		res  valuecheck.Result
		plan *planOutcome
		cov  *demCoverageLine
		err  error
	}
	jobs := make(chan string)
	results := make(chan outcome)
	var wg sync.WaitGroup
	for range cfg.workers {
		wg.Go(func() {
			for id := range jobs {
				var o outcome
				if cfg.plan {
					po, err := planOne(ctx, pool, id, cfg)
					o = outcome{id: id, rec: po.rec, res: po.res, plan: &po, err: err}
				} else {
					rec, res, err := checkOne(ctx, pool, id, cfg)
					o = outcome{id: id, rec: rec, res: res, err: err}
				}
				if o.err == nil && cfg.demCoverage {
					o.cov, o.err = probeDEMCoverage(ctx, pool, db, id, cfg.schema)
				}
				results <- o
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
	var jsonlFile *os.File
	if cfg.jsonlPath != "" {
		f, err := os.Create(cfg.jsonlPath)
		if err != nil {
			return fmt.Errorf("create jsonl: %w", err)
		}
		// Cleanup for early returns; the success path closes explicitly below.
		defer f.Close()
		jsonlFile = f
		jw = json.NewEncoder(f)
	}

	detail := len(cfg.ids) > 0
	t := newTally()
	pt := newPlanTally()
	var ct demCoverageTally
	var effLines []*effectiveLine
	var done, failed atomic.Int64
	start := time.Now()
	for o := range results {
		n := done.Add(1)
		if o.cov != nil {
			ct.add(o.cov)
		}
		if o.err != nil {
			failed.Add(1)
			fmt.Fprintf(os.Stderr, "check error: %v\n", o.err)
		} else if o.plan != nil && o.plan.parent {
			pt.parents++
		} else {
			t.add(o.rec)
			line := activityLine{ID: o.id, Class: o.rec.Class, Product: o.rec.Product,
				SourceDevice: o.rec.SourceDevice, Sport: o.rec.Sport, Window: o.rec.Window, Result: o.res}
			if o.plan != nil {
				pt.add(o.rec.Class, o.rec.Product, o.plan.actions(), o.plan.fallbacks())
				line.Flags, line.Plan = &o.plan.flags, o.plan.lines()
				if o.plan.effective != nil {
					line.Effective = o.plan.effective
					effLines = append(effLines, o.plan.effective)
				}
			}
			line.DEMCoverage = o.cov
			if jw != nil {
				if err := jw.Encode(line); err != nil {
					return fmt.Errorf("write jsonl: %w", err)
				}
			}
			if detail {
				fmt.Print(formatResult(o.id, o.res))
				if o.plan != nil {
					fmt.Print(formatPlan(o.plan))
				}
				if o.cov != nil {
					fmt.Print(formatDEMCoverage(o.cov))
				}
			}
		}
		if n%25 == 0 || int(n) == len(ids) {
			fmt.Fprintf(os.Stderr, "[%d/%d] failed=%d elapsed=%s\n", n, len(ids), failed.Load(), time.Since(start).Round(time.Second))
		}
	}
	if jsonlFile != nil {
		if err := jsonlFile.Close(); err != nil {
			return fmt.Errorf("close jsonl: %w", err)
		}
	}
	if detail {
		fmt.Println()
	}
	t.write(os.Stdout)
	if cfg.plan {
		pt.write(os.Stdout)
	}
	if cfg.effective {
		writeEffectiveReport(os.Stdout, effLines)
	}
	if cfg.demCoverage {
		ct.write(os.Stdout, demTiles)
	}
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

	stx := newSchemaTx(tx, cfg.schema)
	row, err := loadActivityRow(ctx, stx, id)
	if err != nil {
		return record{}, zero, err
	}
	ci, _, err := database.LoadValueCheckInputTx(ctx, stx, id, row.fileValues(), row.ElevationSource == valuecheck.AltitudeSourceDEM)
	if err != nil {
		return record{}, zero, err
	}
	// The flag lets calibration runs try other lift inclusions than the
	// production default.
	ci.LiftInclusion = cfg.lifts
	in := ci.Input
	res := valuecheck.Check(ci)

	rec := row.record(res)
	times := make([]time.Time, len(in.Points))
	for i := range in.Points {
		times[i] = in.Points[i].Time
	}
	rec.Window = windowStatus(in.Start, in.End, times)
	return rec, res, nil
}

// planOutcome is the -plan outcome of one activity.
type planOutcome struct {
	rec    record
	res    valuecheck.Result
	parent bool
	flags  valuecheck.ActivityFlags
	plan   database.ValueTotalsPlan
	// effective is the -effective outcome (nil = not requested or nothing
	// derived).
	effective *effectiveLine
}

func (p *planOutcome) actions() map[valuecheck.Metric]string {
	out := map[valuecheck.Metric]string{}
	for m, mp := range p.plan.Metrics {
		out[m] = planAction(mp)
	}
	return out
}

func (p *planOutcome) fallbacks() int {
	n := 0
	for _, mp := range p.plan.Metrics {
		if mp.Fallback {
			n++
		}
	}
	return n
}

func (p *planOutcome) lines() map[valuecheck.Metric]planLine {
	out := map[valuecheck.Metric]planLine{}
	for m, mp := range p.plan.Metrics {
		out[m] = planLine{Action: planAction(mp), ValueMetricPlan: mp}
	}
	return out
}

// planLine is the -plan part of a -jsonl line for one metric.
type planLine struct {
	Action string `json:"action"`
	database.ValueMetricPlan
}

// planOne plans one activity inside a READ ONLY transaction:
// database.PlanActivityTotalsTx with the stored decisions, the device rules
// and the user's setting.
func planOne(ctx context.Context, pool *pgxpool.Pool, id string, cfg config) (planOutcome, error) {
	var out planOutcome
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only transaction
	stx := newSchemaTx(tx, cfg.schema)

	row, err := loadActivityRow(ctx, stx, id)
	if err != nil {
		return out, err
	}
	out.plan, err = database.PlanActivityTotalsTx(ctx, stx, id)
	if err != nil {
		return out, err
	}
	if out.plan.IsParent {
		out.parent = true
		return out, nil
	}
	key, err := database.ValueCheckKeyTx(ctx, stx, id, valuecheck.FileValues{}, false)
	if err != nil {
		return out, err
	}
	out.flags = key.Flags
	if out.plan.Result != nil {
		out.res = *out.plan.Result
	}
	out.rec = row.record(out.res)
	if cfg.effective {
		if out.effective, err = probeEffective(ctx, stx, id, out.plan); err != nil {
			return out, err
		}
	}
	return out, nil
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
	// Flags and Plan are set by -plan.
	Flags *valuecheck.ActivityFlags      `json:"flags,omitempty"`
	Plan  map[valuecheck.Metric]planLine `json:"plan,omitempty"`
	// Effective is set by -effective.
	Effective *effectiveLine `json:"effective,omitempty"`
	// DEMCoverage is set by -dem-coverage.
	DEMCoverage *demCoverageLine `json:"dem_coverage,omitempty"`
}
