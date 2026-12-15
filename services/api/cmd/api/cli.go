package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// lookupCommand returns nil when the name has no registered handler.
func lookupCommand(name string) func([]string) int {
	switch name {
	case "migrate-storage":
		return runMigrateStorageCLI
	case "repair-registry":
		return runRepairRegistryCLI
	case "ensure-osm-indexes":
		return runEnsureOSMIndexesCLI
	case "repair-activity-formats":
		return runRepairActivityFormatsCLI
	case "geodata-adopt":
		return runGeodataAdoptCLI
	case "build-coverage":
		return runBuildCoverageCLI
	case "import":
		return runImportCLI
	default:
		return nil
	}
}

// Preserve flag.ExitOnError's status codes while letting commands return.
func flagExitCode(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// Only commands that own schema upgrades may open the database here.
// Index and format repairs require an already current schema.
func openMigratedDatabase(ctx context.Context) (*config.Config, *database.DB, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("config load failed: %w", err)
	}
	db, err := database.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, nil, fmt.Errorf("database connect failed: %w", err)
	}
	if err := migrate.Run(ctx, db.Pool); err != nil {
		db.Close()
		return nil, nil, fmt.Errorf("migrations failed: %w", err)
	}
	return cfg, db, nil
}
