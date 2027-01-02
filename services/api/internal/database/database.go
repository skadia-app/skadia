package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

type DB struct {
	Accounts         *dbaccount.Switch
	mapPool          *pgxpool.Pool
	totalConnections int32
	// PublishHealthAnalytics is installed at startup for committed health entries.
	PublishHealthAnalytics func(userID string) error
	// GearWebhook is installed at startup and invoked only after commit.
	GearWebhook   func(userID, ruleID, name, gearID, url string) bool
	Pool          *pgxpool.Pool
	ReadonlyPool  *pgxpool.Pool
	terraInflight singleflight.Group // deduplicates concurrent terra incognita computations per user
	// osmBoundaryCols caches which optional osm_boundaries columns exist.
	osmBoundaryCols osmBoundaryColumnsCache
	// countryIndex refreshes the country boundary index in the background.
	countryIndex  countryIndexRefresher
	activityStats activityStatistics
	// syncMetrics holds Prometheus instruments for WithSystemModifierTagSyncSuspended.
	// Nil means "use the package default". Tests inject an isolated registry.
	syncMetrics *systemModifierTagSyncMetrics
	// workerID is the worker identity stamped on every session of Pool;
	// empty for pools opened with New.
	workerID string
	// leaseJobWake wakes this process's lease job runner after a job was
	// enqueued (SetLeaseJobWake); nil until the runner starts.
	leaseJobWake atomic.Pointer[func(userID string)]
	// valueTotalsChanged runs after a background re-check changed the
	// governed totals of an activity (SetValueTotalsChangedHook).
	valueTotalsChanged atomic.Pointer[func(ctx context.Context, userID, activityID string)]
	// valueCheckExtra is the process's semaphore of extra value_check
	// workers (SetValueCheckExtraWorkers); nil runs every value_check job
	// sequentially.
	valueCheckExtra atomic.Pointer[chan struct{}]
	// previewWait is the time one rule preview may still wait for application
	// connections (ForRulePreview); nil does not limit it.
	previewWait *time.Duration
}

// WorkerID returns the worker identity of the pool, or "" for an unstamped pool.
func (db *DB) WorkerID() string {
	return db.workerID
}

// New opens the connection pool for command-line subcommands, tests and
// other short-lived callers. Its sessions carry no worker identity, so job
// rows they set running have worker_id NULL and are never reaped.
func New(ctx context.Context, databaseURL string) (*DB, error) {
	return newDB(ctx, databaseURL, "", dbaccount.Off)
}

// workerAppNamePrefix prefixes application_name of every session opened by a
// worker pool; together with the worker id it identifies the sessions of one
// server process in pg_stat_activity.
const workerAppNamePrefix = "skadia-api:"

// maxWorkerIDLen keeps "skadia-api:<worker_id>" within PostgreSQL's 63-byte
// identifier limit, so application_name is never truncated.
const maxWorkerIDLen = 63 - len(workerAppNamePrefix)

// WorkerAliveLease is how long a task_workers row counts as alive after its
// last heartbeat. The scheduler and every other judge of worker liveness use
// this value.
const WorkerAliveLease = 90 * time.Second

// WorkerApplicationName returns the application_name used by the sessions of
// the worker with the given id.
func WorkerApplicationName(workerID string) string {
	return workerAppNamePrefix + workerID
}

// NewForWorker opens the connection pool of the long-running server process.
// Every session sets skadia.worker_id (read by the stamp_job_worker trigger,
// which records the owning worker when a job row becomes running) and
// application_name "skadia-api:<worker_id>".
func NewForWorker(ctx context.Context, databaseURL, workerID string) (*DB, error) {
	if strings.TrimSpace(workerID) == "" {
		return nil, fmt.Errorf("worker id is required")
	}
	if len(workerID) > maxWorkerIDLen {
		return nil, fmt.Errorf("worker id longer than %d bytes", maxWorkerIDLen)
	}
	return newDB(ctx, databaseURL, workerID, dbaccount.Off)
}

func newDB(ctx context.Context, databaseURL, workerID string, mode dbaccount.Mode) (*DB, error) {
	return openServerPool(ctx, databaseURL, databaseURL, workerID, dbaccount.NewSwitch(mode), false)
}

// NewSetup opens the initial server connection before the schema exists.
func NewSetup(ctx context.Context, databaseURL, workerID string, mode dbaccount.Mode) (*DB, error) {
	if mode == dbaccount.Off {
		return NewForWorker(ctx, databaseURL, workerID)
	}
	if strings.TrimSpace(workerID) == "" || len(workerID) > maxWorkerIDLen {
		return nil, fmt.Errorf("invalid worker id")
	}
	return openServerPool(dbaccount.Setup(ctx), databaseURL, databaseURL, workerID, dbaccount.NewSwitch(mode), true)
}

// ErrNoSetupLogin answers a command for an operator that runs where only the
// logins of the server are known.
var ErrNoSetupLogin = errors.New("this needs the login that owns the database in DATABASE_URL. " +
	"With Compose, start commands with ./scripts/compose.sh run --rm api /api instead of in the running container")

// openServerPool opens the pool for databaseURL and, when work is bound to
// identities, the map pool with the login of mapsURL.
func openServerPool(ctx context.Context, databaseURL, mapsURL, workerID string, accounts *dbaccount.Switch, setup bool) (*DB, error) {
	if databaseURL == "" {
		return nil, ErrNoSetupLogin
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database config: %w", err)
	}
	// Ensure enough connections for parallel geo-enrichment (6 modules × semaphore 3)
	// + recompute workers (4) + normal API requests + 4 parallel tile builds (2 conns each).
	if config.MaxConns < 40 {
		config.MaxConns = 40
	}
	stampWorker := func(config *pgxpool.Config) {
		if workerID == "" {
			return
		}
		config.ConnConfig.RuntimeParams["application_name"] = WorkerApplicationName(workerID)
		if accounts.Enabled() {
			// A login without rights may not call set_config.
			config.ConnConfig.RuntimeParams["skadia.worker_id"] = workerID
			return
		}
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if _, err := conn.Exec(ctx, `SELECT set_config('skadia.worker_id', $1, false)`, workerID); err != nil {
				return fmt.Errorf("set worker id: %w", err)
			}
			return nil
		}
	}
	stampWorker(config)
	total := config.MaxConns
	install := accounts.Install
	var maps *pgxpool.Config
	if setup {
		install = accounts.InstallSetup
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	} else if accounts.Enabled() {
		if maps = config.Copy(); mapsURL != databaseURL {
			if maps, err = pgxpool.ParseConfig(mapsURL); err != nil {
				return nil, fmt.Errorf("parse map database config: %w", err)
			}
			stampWorker(maps)
		}
		maps.MaxConns, maps.MinConns, maps.MinIdleConns = 8, 0, 0
		config.MaxConns -= maps.MaxConns
		config.MinConns = min(config.MinConns, config.MaxConns)
		config.MinIdleConns = min(config.MinIdleConns, config.MaxConns)
		if err := accounts.InstallMaps(maps); err != nil {
			return nil, err
		}
	}
	if err := install(config); err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	if workerID != "" {
		slog.Info("database connected", "worker_id", workerID)
	} else {
		slog.Info("database connected")
	}
	db := &DB{Pool: pool, workerID: workerID, Accounts: accounts, totalConnections: total}
	if maps != nil {
		db.mapPool, err = pgxpool.NewWithConfig(ctx, maps)
		if err != nil {
			pool.Close()
			return nil, err
		}
		if mapsURL != databaseURL {
			if err := db.mapPool.Ping(dbaccount.System(ctx, dbaccount.Maps)); err != nil {
				db.Close()
				return nil, fmt.Errorf("ping database with the login for map data: %w", err)
			}
		}
	}
	return db, nil
}

// NewBound opens the database for a command that works like a server: every
// piece of work is bound to an account or a purpose.
func NewBound(ctx context.Context, databaseURL, mapsURL string) (*DB, error) {
	return openServerPool(dbaccount.System(ctx, dbaccount.Jobs), databaseURL, mapsURL, "", dbaccount.NewSwitch(dbaccount.Strict), false)
}

// StartRuntime closes the setup pool before opening the two runtime pools.
// The map pool uses the login of mapsURL, which can be the same. The settings
// cache retains its DB reference across this transition.
func (db *DB) StartRuntime(ctx context.Context, databaseURL, mapsURL string) error {
	if !db.Accounts.Enabled() {
		return nil
	}
	db.Pool.Close()
	next, err := openServerPool(dbaccount.System(ctx, dbaccount.Jobs), databaseURL, mapsURL, db.workerID, db.Accounts, false)
	if err != nil {
		return err
	}
	db.Pool, db.mapPool = next.Pool, next.mapPool
	return nil
}

func (db *DB) MapPool() *pgxpool.Pool {
	if db.mapPool != nil {
		return db.mapPool
	}
	return db.Pool
}

// ProcessConnections is the shared budget for concurrency and lock choices.
func (db *DB) ProcessConnections() int32 {
	if db.totalConnections != 0 {
		return db.totalConnections
	}
	return db.Pool.Config().MaxConns
}

func (db *DB) Close() {
	db.activityStats.close(db.refreshActivityStatistics)
	db.countryIndex.close()
	if db.mapPool != nil {
		db.mapPool.Close()
	}
	if db.ReadonlyPool != nil {
		db.ReadonlyPool.Close()
	}
	if db.Pool != nil {
		db.Pool.Close()
	}
}

func (db *DB) Ping(ctx context.Context) error {
	return db.Pool.Ping(ctx)
}

// MaxReadonlyMessageBytes caps each incoming message on the reader pool.
const MaxReadonlyMessageBytes = 16 << 20

func (db *DB) OpenReadonly(ctx context.Context, databaseURL string) error {
	if strings.TrimSpace(databaseURL) == "" {
		return fmt.Errorf("readonly database url is required")
	}
	ctx = dbaccount.FreeSQL(ctx)
	config, err := restrictedConfig(databaseURL, dbrole.Readonly)
	if err != nil {
		return err
	}
	// Enforce the limit on the protocol header, before allocating the body.
	config.ConnConfig.MaxProtocolMessageBodyLen = MaxReadonlyMessageBytes
	owner := db.Pool.Config().ConnConfig
	if config.ConnConfig.Database != owner.Database {
		return fmt.Errorf("readonly connection must target the owner database")
	}
	if config.ConnConfig.Password != "" && sameSCRAMPassword(config.ConnConfig.Password, owner.Password) {
		return fmt.Errorf("refusing to reuse the database owner password for the readonly role")
	}
	expected := dbrole.ForDatabase(dbrole.Readonly, owner.Database)
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		var user, database string
		if err := conn.QueryRow(ctx, "SELECT current_user, current_database()").Scan(&user, &database); err != nil {
			return err
		}
		if user != expected || database != owner.Database {
			return fmt.Errorf("expected readonly role %q in database %q", expected, owner.Database)
		}
		return nil
	}
	if err := db.Accounts.InstallReadonly(config); err != nil {
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("connect to readonly database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return fmt.Errorf("ping readonly database: %w", err)
	}
	db.ReadonlyPool = pool
	return nil
}

// beginUserTx begins a transaction in which row-level security shows the
// records of userID only. The caller ends it.
func beginUserTx(ctx context.Context, pool *pgxpool.Pool, userID string, opts pgx.TxOptions) (pgx.Tx, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("RLS context not initialized: userID is required")
	}
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := dbaccount.SetAccount(ctx, tx, userID); err != nil {
		tx.Rollback(ctx)
		return nil, fmt.Errorf("set local rls context: %w", err)
	}
	return tx, nil
}

func (db *DB) WithUserTx(ctx context.Context, userID string, fn func(pgx.Tx) error) error {
	return withUserTx(ctx, db.Pool, userID, pgx.TxOptions{}, fn)
}

func withUserTx(ctx context.Context, pool *pgxpool.Pool, userID string, opts pgx.TxOptions, fn func(pgx.Tx) error) error {
	tx, err := beginUserTx(ctx, pool, userID, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Helper functions

func derefOr(p *string, fallback string) string {
	if p != nil {
		return *p
	}
	return fallback
}

// visibilityOrDefault returns the given visibility if non-empty, otherwise "private".
func visibilityOrDefault(v string) string {
	if v != "" {
		return v
	}
	return "private"
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nilIfZeroF64(f float64) *float64 {
	if f == 0 {
		return nil
	}
	return &f
}

func nilIfZeroInt(i int) *int {
	if i == 0 {
		return nil
	}
	return &i
}

func nilIfZeroI16(i int16) *int16 {
	if i == 0 {
		return nil
	}
	return &i
}

func nilIfZeroI32(i int32) *int32 {
	if i == 0 {
		return nil
	}
	return &i
}

func nilIfZeroTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func ptrString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
