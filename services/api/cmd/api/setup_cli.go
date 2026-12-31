package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/skadia-app/skadia/services/api/internal/buildinfo"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// Usage: api setup [-schema]
// Sets up the database without starting a server: migrations, roles and
// access rules, the passwords of the read-only and the tile server login, and
// the development account. Idempotent, also next to running servers and other
// setups. It takes the same environment as the server.
// With -schema it only prints the schema version and the commit of this
// program, without configuration or database (scripts/backup-restore.sh).
// Exit codes: 0 done, 1 failure (see the log), 2 usage.
func runSetupCLI(args []string) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: api setup [-schema]")
		fmt.Fprintln(fs.Output(), "Applies the migrations, access rules and login passwords to the database and exits. The server does the same when it starts.")
		fs.PrintDefaults()
	}
	schema := fs.Bool("schema", false, "only print the schema version and the commit of this program")
	if err := fs.Parse(args); err != nil {
		return flagExitCode(err)
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	if *schema {
		version, err := migrate.LatestEmbeddedVersion()
		if err != nil {
			slog.Error("failed to read the schema version", "error", err)
			return 1
		}
		fmt.Println(version, buildinfo.Snapshot().GitCommit)
		return 0
	}
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return setUpDatabase(ctx, cfg)
}

// setUpDatabase runs the whole setup on a connection of its own and returns
// the exit code.
func setUpDatabase(ctx context.Context, cfg *config.Config) int {
	db, err := database.New(ctx, cfg.Database.Setup)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		return 1
	}
	defer db.Close()
	if !setUpInstallation(ctx, db, cfg) {
		return 1
	}
	slog.Info("database setup finished")
	return 0
}
