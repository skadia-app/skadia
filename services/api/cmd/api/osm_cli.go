package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// Usage: api ensure-osm-indexes [-print-sql]
// Builds the required indexes of the OSM tables that are missing and
// rebuilds invalid ones (CREATE INDEX CONCURRENTLY), the same run the API
// starts in the background. Idempotent. It never migrates: the schema
// must already be current. -print-sql prints the equivalent psql script
// (plain CREATE INDEX) without connecting.
// Exit codes: 0 done (missing tables or columns do not count as errors),
// 75 (EX_TEMPFAIL) try again later (database unreachable, schema not yet
// migrated to this binary's version, maintenance lock held, region import
// running, connection lost), 1 failure (an index could not be built, a
// name is taken, duplicates block a unique index, the login of the
// database owner is missing, or invalid configuration).
func runEnsureOSMIndexesCLI(args []string) int {
	const exTempFail = 75
	fs := flag.NewFlagSet("ensure-osm-indexes", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: api ensure-osm-indexes [-print-sql]")
		fmt.Fprintln(fs.Output(), "Builds missing required OSM indexes. Exit codes: 0 done, 75 try again later (database unreachable, schema not current, lock held, import running), 1 failure.")
		fs.PrintDefaults()
	}
	printSQL := fs.Bool("print-sql", false, "Print the psql script that builds missing indexes and exit")
	if err := fs.Parse(args); err != nil {
		return flagExitCode(err)
	}
	if *printSQL {
		fmt.Print(osm.RequiredIndexesSQL())
		return 0
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ensure-osm-indexes: config load failed: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := database.New(ctx, cfg.Database.Setup)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ensure-osm-indexes: database connect failed: %v\n", err)
		if errors.Is(err, database.ErrNoSetupLogin) {
			return 1
		}
		return exTempFail
	}
	defer db.Close()
	if err := migrate.RequireCurrentSchema(ctx, db.Pool); err != nil {
		fmt.Fprintf(os.Stderr, "ensure-osm-indexes: %v\n", err)
		return exTempFail
	}
	res, err := osm.EnsureRequiredIndexes(ctx, db.Pool)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ensure-osm-indexes: stopped: %v\n", err)
		return exTempFail
	}
	if res.Skipped != "" {
		fmt.Fprintf(os.Stderr, "ensure-osm-indexes: skipped (%s), try again later\n", res.Skipped)
		return exTempFail
	}
	fmt.Fprintf(os.Stderr, "ensure-osm-indexes: present=%d created=%d rebuilt=%d table_missing=%d column_missing=%d name_conflict=%d unique_violation=%d failed=%d\n",
		res.Actions[osm.IndexPresent], res.Actions[osm.IndexCreated], res.Actions[osm.IndexRebuilt],
		res.Actions[osm.IndexTableMissing], res.Actions[osm.IndexColumnMissing], res.Actions[osm.IndexNameConflict],
		res.Actions[osm.IndexUniqueViolation], res.Actions[osm.IndexFailed])
	if res.Failed() {
		return 1
	}
	return 0
}
