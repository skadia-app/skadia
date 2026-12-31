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

// Usage: api setup [-check | -schema]
// Sets up the database without starting a server: migrations, roles and
// access rules, the passwords of the read-only and the tile server login, and
// the development account. Idempotent, also next to running servers and other
// setups. It takes the same environment as the server. With logins for the
// server it warns about rows that tie the data of one account to that of
// another, and finally looks at the result with the login of the server.
// -check only reports whether the server can change to its own logins now.
// -schema only prints the schema version and the commit of this program,
// without configuration or database (scripts/backup-restore.sh).
// Exit codes: 0 done, 1 failure (see the log), 2 usage.
func runSetupCLI(args []string) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: api setup [-check | -schema]")
		fmt.Fprintln(fs.Output(), "Applies the migrations, access rules and login passwords to the database and exits. A server with the login of the owner does the same when it starts.")
		fs.PrintDefaults()
	}
	check := fs.Bool("check", false, "Change nothing and report whether the server can change to its own logins now")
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
	if *check {
		return checkSwitch(ctx, cfg)
	}
	if code := setUpDatabase(ctx, cfg); code != 0 || !cfg.Database.OwnLogins() {
		return code
	}
	db, err := database.NewSetup(ctx, cfg.Database.Server, "setup", cfg.AccountMode)
	if err != nil {
		slog.Error("the server cannot log in", "error", err)
		return 1
	}
	defer db.Close()
	if !checkServerLogin(ctx, db, cfg) {
		return 1
	}
	return 0
}

func checkSwitch(ctx context.Context, cfg *config.Config) int {
	db, err := database.New(ctx, cfg.Database.Setup)
	if err == nil {
		defer db.Close()
		err = migrate.CheckSwitch(ctx, db.Pool)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "setup: the server cannot change to its own database logins now:\n%v\n", err)
		return 1
	}
	return 0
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
	if cfg.Database.OwnLogins() {
		warnStrayLinks(ctx, db)
	}
	slog.Info("database setup finished")
	return 0
}

// warnStrayLinks reports rows from before the database refused them. The
// server works with them, but an account may no longer see what they add.
func warnStrayLinks(ctx context.Context, db *database.DB) {
	links, err := migrate.FindStrayLinks(ctx, db.Pool)
	if err != nil {
		slog.Warn("cannot look for data that is tied to another account", "error", err)
	}
	for _, link := range links {
		slog.Warn("data of one account is tied to that of another", "found", link, "help", migrate.StrayLinkHelp)
	}
}
