package handler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestActivityStreamsCompressionSQLUsesTimeOrderColumn(t *testing.T) {
	files, err := filepath.Glob("../migrate/migrations/*_stream_compression_steps.up.sql")
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	src, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	definition := string(src)
	if strings.Contains(definition, "timestamp") {
		t.Fatalf("compression SQL must not order by timestamp: %s", definition)
	}
	if !strings.Contains(definition, "timescaledb.compress_orderby = 'time DESC'") {
		t.Fatalf("compression SQL must order by time DESC: %s", definition)
	}
}

func TestActivityStreamsDecompressionSQLCastsChunkNameToRegclass(t *testing.T) {
	if !strings.Contains(activityStreamsDecompressionSQL, "$1::regclass") {
		t.Fatalf("decompression SQL must cast chunk names to regclass: %s", activityStreamsDecompressionSQL)
	}
}

func TestCompressionSteps(t *testing.T) {
	pool, _ := strict.Open(t)
	ctx := dbaccount.System(t.Context(), dbaccount.Admin)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, stmt := range []string{removeCompressionSQL, activityStreamsCompressionSQL, scheduleCompressionSQL, removeCompressionSQL} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatal(stmt, err)
		}
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM timescaledb_information.jobs WHERE hypertable_name='activity_streams' AND proc_name='policy_compression')`).Scan(&active); err != nil || active != (stmt == scheduleCompressionSQL) {
			t.Fatal(stmt, active, err)
		}
	}
}

func TestCompressionJobSettings(t *testing.T) {
	ctx := t.Context()
	dsn := testdb.EmptyDSN(t)
	db, err := database.NewSetup(ctx, dsn, "compression", dbaccount.Strict)
	if err != nil {
		t.Fatal("setup pool")
	}
	defer db.Close()
	if err = migrate.Run(dbaccount.Setup(ctx), db.Pool); err != nil {
		t.Fatal(err)
	}
	if err = db.StartRuntime(ctx, dsn); err != nil {
		t.Fatal("runtime pool")
	}
	h := &Handler{DB: db, Settings: settings.NewSettingsStore(db, nil, "local")}
	admin := dbaccount.System(ctx, dbaccount.Admin)
	for _, step := range []struct {
		run  func(string)
		want string
	}{{h.enableCompression, "true"}, {h.disableCompression, "false"}} {
		id := uuid.NewString()
		if _, err = db.Pool.Exec(admin, `INSERT INTO background_jobs(id,user_id,job_type,status) VALUES($1,'system','test_compression','running')`, id); err != nil {
			t.Fatal(err)
		}
		step.run(id)
		var status string
		if err = db.Pool.QueryRow(admin, "SELECT status FROM background_jobs WHERE id=$1", id).Scan(&status); err != nil || status != "completed" || h.Settings.Get("timescale.compression").Value != step.want || db.Accounts.Reports() != 0 {
			t.Fatal(status, step.want, db.Accounts.ReportCounts(), err)
		}
	}
}
