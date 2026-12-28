package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

func TestStrictInstallation(t *testing.T) {
	ctx := t.Context()
	dsn := testdb.EmptyDSN(t)
	db, err := database.NewSetup(ctx, dsn, "setup", dbaccount.Strict)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	setup := db.Pool
	owner := dbaccount.Setup(ctx)
	if _, ok := dbaccount.Viewer(owner); ok {
		t.Fatal("setup has a viewer")
	}
	if setup.Config().MaxConns != 1 {
		t.Fatal("unexpected setup budget")
	}
	exitIfMaintenanceMode(owner, setup, func(int) { t.Fatal("empty database") })
	if err = migrate.Run(owner, setup); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = setup.QueryRow(owner, `SELECT count(*) FROM skadia_rules.identities
       WHERE has_table_privilege(dbrole,'public.users','DELETE')
          OR has_table_privilege(dbrole,'skadia_account.users','DELETE')`).Scan(&n); err != nil || n != 0 {
		t.Fatal("runtime delete", n, err)
	}
	if err = setup.Ping(dbaccount.System(ctx, dbaccount.Admin)); err != nil {
		t.Fatal(err)
	}
	storage := &config.Config{StorageBackend: "local", LibraryBasePath: t.TempDir()}
	store := newStorageBackends(storage).store(setup, storage, storage.StorageBackend, nil)
	if err = storageReady(dbaccount.System(ctx, dbaccount.Admin), storage, store); err != nil || db.Accounts.Reports() != 0 {
		t.Fatal("storage inventory", err, db.Accounts.ReportCounts())
	}
	reader, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	reader.User = url.UserPassword(dbrole.Readonly, uuid.NewString())
	if !prepareInstallation(ctx, db, &config.Config{DatabaseURL: dsn, ReadonlyDatabaseURL: reader.String()}) {
		t.Fatal("initial setup")
	}
	if err = setup.QueryRow(owner, "SELECT count(*) FROM users").Scan(&n); err != nil || n != 0 {
		t.Fatal("placeholder", n, err)
	}
	admin := &config.Config{BootstrapAdminUser: "test_first", BootstrapAdminEmail: "first@example.invalid", BootstrapAdminPassword: uuid.NewString()}
	reconcile := func(on bool, want database.DevUserReconcileResult) {
		t.Helper()
		if got, err := db.ReconcileDevAuthUser(owner, on); err != nil || got != want {
			t.Fatalf("development account: %s %v", got, err)
		}
	}
	reconcile(true, database.DevUserReconcileEnsured)
	if _, err = setup.Exec(owner, "UPDATE users SET hotfolder_enabled=true WHERE id=$1", database.DevAuthUserID); err != nil {
		t.Fatal(err)
	}

	if _, err = setup.Exec(owner, `INSERT INTO tags(user_id,name) VALUES($1,'synthetic-account-tag')`, database.DevAuthUserID); err != nil {
		t.Fatal(err)
	}
	reconcile(false, database.DevUserReconcileDeactivated)
	if _, err = setup.Exec(owner, `UPDATE users SET username='repurposed',is_active=true WHERE id=$1`, database.DevAuthUserID); err != nil {
		t.Fatal(err)
	}
	reconcile(false, database.DevUserReconcilePreserved)
	if err = setup.QueryRow(owner, `SELECT count(*) FROM users u JOIN tags t ON t.user_id=u.id WHERE u.is_active AND u.username='repurposed' AND t.name='synthetic-account-tag'`).Scan(&n); err != nil || n != 1 {
		t.Fatal("development data", n, err)
	}
	if err = db.StartRuntime(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	if setup.Stat().TotalConns() != 0 || db.MapPool() == db.Pool || db.MapPool().Config().MaxConns != 8 || db.ProcessConnections() != db.Pool.Config().MaxConns+8 {
		t.Fatal("pool budgets")
	}
	if !prepareDatabase(ctx, db, &config.Config{}) {
		t.Fatal("runtime preparation")
	}
	if err = db.Pool.QueryRow(dbaccount.As(ctx, database.DevAuthUserID), "SELECT system_artifacts_version FROM users").Scan(&n); err != nil || n == 0 {
		t.Fatal("account backfill", n, err)
	}
	if ids, err := db.GetUsersWithHotfolderEnabled(dbaccount.System(ctx, dbaccount.Upkeep)); err != nil || len(ids) != 1 {
		t.Fatal("watcher users", err)
	}
	if err = bootstrapAdminFromEnv(ctx, db, admin); err != nil {
		t.Fatal(err)
	}
	if err = db.ReadonlyPool.Ping(dbaccount.FreeSQL(ctx)); err != nil {
		t.Fatal(err)
	}
	recalculatePMC(ctx, db, &pmc.Service{DB: db})
	if db.Accounts.Reports() != 0 {
		t.Fatal(db.Accounts.ReportCounts())
	}
	own := dbaccount.As(ctx, database.DevAuthUserID)
	for _, source := range []context.Context{own, dbaccount.AsAgent(own), dbaccount.System(own, dbaccount.Maps)} {
		if !dbaccount.Refused(db.MapPool().Ping(dbaccount.MapStructure(source))) || !dbaccount.Refused(db.ReadonlyPool.Ping(dbaccount.FreeSQL(source))) {
			t.Fatal("account assumed a login")
		}
	}
	for _, login := range []context.Context{dbaccount.MapStructure(ctx), dbaccount.FreeSQL(ctx)} {
		if !dbaccount.Refused(db.Pool.Ping(login)) {
			t.Fatal("login accepted by main pool")
		}
	}
	if !dbaccount.Refused(db.MapPool().Ping(dbaccount.FreeSQL(ctx))) || !dbaccount.Refused(db.ReadonlyPool.Ping(dbaccount.MapStructure(ctx))) {
		t.Fatal("crossed login pools")
	}
	if err = db.Pool.Ping(owner); !dbaccount.Refused(err) {
		t.Fatal("setup identity on runtime pool", err)
	}
}

func TestRuntimeBudget(t *testing.T) {
	for name, mode := range map[string]dbaccount.Mode{"off": dbaccount.Off, "report": dbaccount.Report, "strict": dbaccount.Strict} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dsn := testdb.RequireSafeDSN(t)
			db, err := database.NewSetup(ctx, dsn, "budget", mode)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(db.Close)
			setup := db.Pool
			if err = db.StartRuntime(ctx, dsn); err != nil {
				t.Fatal(err)
			}
			if mode == dbaccount.Off && (db.Pool != setup || db.Pool != db.MapPool()) {
				t.Fatal("split while disabled")
			}
			own := dbaccount.As(ctx, database.DevAuthUserID)
			release, err := db.AcquireMultisportImportLock(own, database.DevAuthUserID)
			if err != nil {
				t.Fatal(err)
			}
			releaseOnce := sync.OnceFunc(release)
			t.Cleanup(releaseOnce)
			if db.Pool.Stat().AcquiredConns() != 1 {
				t.Fatal("expected a pooled import lock")
			}
			releaseOnce()
			if err = db.MapPool().Ping(dbaccount.System(ctx, dbaccount.Maps)); err != nil || db.Accounts.Reports() != 0 {
				t.Fatal(err, db.Accounts.ReportCounts())
			}
		})
	}
}

func TestStrictServerStartup(t *testing.T) {
	if os.Getenv("SKADIA_TEST_STRICT_CHILD") == "1" {
		configureLogging()
		reports, err := os.OpenFile("identity-reports", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer reports.Close()
		slog.SetDefault(slog.New(startupReports{slog.Default().Handler(), reports}))
		t.Setenv("HOTFOLDER_MODE", "admin-only")
		t.Setenv("HOTFOLDER_PATH", t.TempDir())
		// The child uses the private test directory for local storage.
		library, exports, imports := os.Getenv("LIBRARY_BASE_PATH"), os.Getenv("EXPORTS_BASE_PATH"), os.Getenv("IMPORTS_BASE_PATH")
		for _, key := range []string{"LIBRARY_BASE_PATH", "EXPORTS_BASE_PATH", "IMPORTS_BASE_PATH"} {
			t.Setenv(key, "")
		}
		cfg := loadServerConfig()
		if testdb.ValidateDSN(cfg.DatabaseURL, "") != nil {
			t.Fatal("expected isolated test database")
		}
		cfg.LibraryBasePath, cfg.ExportsBasePath, cfg.ImportsBasePath = library, exports, imports
		if cfg.TaskWorker == "all" {
			// A regular file in place of scratch produces a deterministic probe result.
			if err := os.WriteFile(offlinemap.ScratchDir(cfg.OfflineMapDir), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		serveWithAccounts(dbaccount.Strict, cfg)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dsn := testdb.EmptyDSN(t)
	root := t.TempDir()
	profiles, err := filepath.Abs("../../../../config/badrouter")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(profiles, "road.json")); err != nil {
		t.Fatal(err)
	}
	env := append(accountRestartEnvironment(t, root, dsn), "BADROUTER_PROFILE_DIR="+profiles, "SKADIA_TEST_STRICT_CHILD=1", "BOOTSTRAP_ADMIN_USER=test_first", "BOOTSTRAP_ADMIN_EMAIL=first@example.invalid", "BOOTSTRAP_ADMIN_PASSWORD="+uuid.NewString())
	t.Cleanup(func() {
		data, err := os.ReadFile(filepath.Join(root, "identity-reports"))
		if err != nil {
			t.Error(err)
		} else if len(data) > 0 {
			t.Errorf("unexpected database report: %s", data)
		}
	})
	for _, mode := range []string{"initial", "restart", "worker"} {
		t.Log(mode)
		if mode == "worker" {
			env = append(env, "SKADIA_TASK_WORKER=all", "LIBRARY_SYNC_ENABLED=true", "WORKSHOP_AUTO_TAKEOVER=true")
		}
		process, _ := startAccountRestartAPI(t, exe, root, accountRestartAddress(t), env, "-test.run=^TestStrictServerStartup$")
		process.stop(t)
	}
	db, err := database.NewSetup(t.Context(), dsn, "inspect", dbaccount.Strict)
	if err != nil {
		t.Fatal("inspect installation")
	}
	defer db.Close()
	var n int
	if err = db.Pool.QueryRow(dbaccount.System(t.Context(), dbaccount.SignIn), "SELECT count(*) FROM users WHERE is_admin AND is_active AND username='test_first'").Scan(&n); err != nil || n != 1 {
		t.Fatal("bootstrap administrator", n, err)
	}
	if err = db.Pool.QueryRow(dbaccount.System(t.Context(), dbaccount.Maps), `
 SELECT count(*) FROM geo_offline_state, jsonb_each(store_probe_errors) probe
 WHERE probe.value->>'code'=$1`, offlineProbeScratchUnwritable).Scan(&n); err != nil || n != 1 {
		t.Fatal("offline map probe", n, err)
	}
}

// Capture identity reports even when the child normally logs only errors.
type startupReports struct {
	slog.Handler
	reports *os.File
}

func (h startupReports) Enabled(ctx context.Context, level slog.Level) bool {
	return level == slog.LevelWarn || h.Handler.Enabled(ctx, level)
}

func (h startupReports) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "database identity check" {
		var caller, reason string
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "reason":
				reason = a.Value.String()
			case "caller":
				caller = a.Value.String()
			}
			return true
		})
		if reason != "missing identity" || !backgroundCaller(caller) {
			_, err := fmt.Fprintf(h.reports, "%s in %s\n", reason, caller)
			return err
		}
	}
	if h.Handler.Enabled(ctx, r.Level) {
		return h.Handler.Handle(ctx, r)
	}
	return nil
}

// These loops can start before readiness and run independently of setup.
func backgroundCaller(caller string) bool {
	allowed := false
	switch caller {
	case "internal/agent.(*ConfirmationManager).listenLoop",
		"internal/auth.cleanupOwnedTransferFiles",
		"internal/database.(*DB).ClaimAbandonedSegmentRecalculation",
		"internal/database.(*DB).ClaimEmptySegmentRecalculation",
		"internal/database.(*DB).EnsureCountingRefreshJobs",
		"internal/database.(*DB).claimLeaseJob",
		"internal/database.(*DB).usersWithoutRunningJob",
		"internal/geodata.ReadVersion",
		// Worker loops begin independently of synchronous registration.
		"internal/geodata.Adopt",
		"internal/geodata.RecordSegmentBuild",
		"internal/tasks.(*Engine).claimOne",
		"internal/database.(*DB).EnsureWorkshopTakeoverJobs",
		"internal/tasks.(*Engine).nextLeaseEnd",
		"internal/tasks.(*Engine).runInstance":
		allowed = true
	case "internal/dbutil.TrySessionLock":
	// Only the asynchronous field reimport may use this shared helper here.
	default:
		return false
	}
	var pcs [64]uintptr
	n := runtime.Callers(2, pcs[:]) //nolint:forbidigo // Check only function names.
	if n == len(pcs) {
		return false
	}
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, ".serveWithAccounts") {
			return false
		}
		if strings.HasSuffix(f.Function, "/internal/handler.(*Handler).RunDeveloperFieldReimport") {
			allowed = true
		}
		if !more {
			return allowed
		}
	}
}
