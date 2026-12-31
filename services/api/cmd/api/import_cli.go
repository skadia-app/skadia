package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// Usage: api import --archive <path> --target-user <uuid>
// Imports a GDPR export ZIP or directory into an existing user account.
// The target account must have no existing activities or uploaded files. The
// import has only the rights of this account, whatever the archive contains.
func runImportCLI(args []string) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	archivePath := fs.String("archive", "", "Path to export ZIP or directory (required)")
	targetUser := fs.String("target-user", "", "Target user UUID (required)")
	if err := fs.Parse(args); err != nil {
		return flagExitCode(err)
	}

	if *archivePath == "" || *targetUser == "" {
		fmt.Fprintln(os.Stderr, "Usage: api import --archive <path> --target-user <uuid>")
		return 1
	}

	ctx := context.Background()
	cfg, db, err := openForAccount(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import: %v\n", err)
		return 1
	}
	defer db.Close()
	admin := dbaccount.System(ctx, dbaccount.Admin)
	ctx = dbaccount.As(ctx, *targetUser)

	mapProxy, err := newMapProxy(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import: %v\n", err)
		return 1
	}
	settingsStore := settings.NewSettingsStore(db, cfg.Secrets, cfg.StorageBackend)
	sfs := newStorageBackends(cfg).store(db.Pool, cfg, cfg.StorageBackend, settingsStore)

	if err := storageReady(admin, cfg, sfs); err != nil {
		fmt.Fprintf(os.Stderr, "import: aborted: %v\n", storageFailure(cfg, err, "retry api import"))
		return 1
	}

	source, err := dataimport.OpenSource(*archivePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import: open source failed: %v\n", err)
		return 1
	}
	defer source.Close()

	engine := &dataimport.Engine{
		Accounts:      db.Accounts,
		DB:            db.Pool,
		ShadowFS:      sfs,
		SettingsStore: settingsStore,
		Config: dataimport.EngineConfig{
			StorageBackend:  cfg.StorageBackend,
			LibraryBasePath: cfg.LibraryBasePath,
			MaxStorageBytes: cfg.MaxUserStorageBytes,
		},
		MapLayerProxyTarget: mapProxy.TargetCheck(model.OwnMapLayer),
	}

	vr, err := engine.ValidateAccount(ctx, *targetUser)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import: ValidateAccount failed: %v\n", err)
		return 1
	}
	if !vr.CanImport {
		fmt.Fprintf(os.Stderr, "import: %s\n", vr.Warnings[0])
		return 1
	}

	result, err := runMarkedImport(ctx, db, *targetUser, func() (*dataimport.ImportResult, error) {
		return engine.RunImport(ctx, dataimport.ImportInput{
			ActivityImported: db.ActivityImported,
			Source:           source,
			TargetUserID:     *targetUser,
			OnProgress: func(ev dataimport.ProgressEvent) {
				fmt.Fprintf(os.Stderr, "\r[Phase %d/%d] %s", ev.Phase, ev.PhasesTotal, ev.Message)
			},
		})
	})
	fmt.Fprintln(os.Stderr) // newline after progress

	if result != nil {
		fmt.Printf("Imported: %d entities, %d files (%d bytes)\n",
			result.EntitiesImported, result.FilesImported, result.BytesImported)
		fmt.Printf("Skipped: %d, Failed: %d\n", result.EntitiesSkipped, result.EntitiesFailed)
		for _, w := range result.Warnings {
			fmt.Fprintf(os.Stderr, "WARNING: %s\n", w)
		}
		for _, e := range result.Errors {
			fmt.Fprintf(os.Stderr, "ERROR [phase %d, table %s, row %d]: %s\n",
				e.Phase, e.Table, e.RowIndex, e.Error)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Import failed: %v\n", err)
		return 1
	}
	return 0
}

// openForAccount applies the migrations and access rules as the owner of the
// database and then opens it for work that is bound to an account.
func openForAccount(ctx context.Context) (*config.Config, *database.DB, error) {
	cfg, owner, err := openMigratedDatabase(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer owner.Close()
	db, err := database.NewBound(ctx, cfg.Database.Server, cfg.Database.Maps)
	return cfg, db, err
}

// runMarkedImport runs an import that has no data_import job row while it
// holds the workshop restore mark of the target account: the automatic
// workshop takeover of any process waits for the import instead of
// switching the account between the restore's preparation and its writes.
func runMarkedImport(ctx context.Context, db *database.DB, targetUser string, run func() (*dataimport.ImportResult, error)) (*dataimport.ImportResult, error) {
	release, err := db.HoldWorkshopRestore(ctx, targetUser)
	if err != nil {
		return nil, err
	}
	defer release()
	return run()
}
