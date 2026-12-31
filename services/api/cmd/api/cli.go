package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

var apiCommands = map[string]func([]string) int{
	"migrate-storage":         runMigrateStorageCLI,
	"repair-registry":         runRepairRegistryCLI,
	"ensure-osm-indexes":      runEnsureOSMIndexesCLI,
	"repair-activity-formats": runRepairActivityFormatsCLI,
	"geodata-adopt":           runGeodataAdoptCLI,
	"build-coverage":          runBuildCoverageCLI,
	"brouter-segments":        runBRouterSegmentsCLI,
	"import":                  runImportCLI,
	"setup":                   runSetupCLI,
}

// Only a bare invocation may start the server and run startup migrations.
func runAPI(args []string, serve func()) int {
	if len(args) == 0 {
		serve()
		return 0
	}

	if run := apiCommands[args[0]]; run != nil {
		return run(args[1:])
	}

	switch args[0] {
	case "-h", "-help", "--help":
		fmt.Println("Usage: api [command [options]]")
		fmt.Println("Run without arguments to start the server.")
		fmt.Println("Commands:", strings.Join(slices.Sorted(maps.Keys(apiCommands)), ", "))
		return 0
	default:
		fmt.Fprintf(os.Stderr, "api: unknown command %q. Run 'api --help' for available commands.\n", args[0])
		return 2
	}
}

// Preserve flag.ExitOnError's status codes while letting commands return.
func flagExitCode(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// Only commands that own schema upgrades may open the database here
// ("api setup" does the whole setup, setUpInstallation).
// Index and format repairs require an already current schema.
func openMigratedDatabase(ctx context.Context) (*config.Config, *database.DB, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("config load failed: %w", err)
	}
	db, err := database.New(ctx, cfg.Database.Setup)
	if err != nil {
		return nil, nil, fmt.Errorf("database connect failed: %w", err)
	}
	if err := migrate.Run(ctx, db.Pool); err != nil {
		db.Close()
		return nil, nil, fmt.Errorf("migrations failed: %w", err)
	}
	return cfg, db, nil
}
