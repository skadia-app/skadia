package main

import (
	"os"
	"strings"
	"testing"
)

func TestStorageCheckBeforeWorkerAndDatabasePreparation(t *testing.T) {
	inOrder(t, "database_startup.go", "setUpSchema", "maintenanceMode(ctx, db.Pool)", "migrate.RunWithServerLogins", "run(ctx, db.Pool)")
	inOrder(t, "main.go", "openServerStorage", "settings.NewSettingsStore(", "storageReady(dbaccount.System(ctx, dbaccount.Admin), cfg, store)")
	inOrder(t, "main.go", "startServerDatabase", "database.NewSetup(ctx, cfg.Database.Setup", "setUpSchema(ctx, db, false)", "openServerStorage(ctx, cfg, db)",
		"db.Accounts.Enabled()", "prepareInstallation(ctx, db, cfg)", "openRuntime(ctx, db, cfg)")
	inOrder(t, "database_startup.go", "openRuntime", "migrate.CheckStart(dbaccount.Setup(ctx), db.Pool)", "startRuntime(ctx, db, cfg)")
	inOrder(t, "main.go", "startWithOwnLogins", "setUpDatabase(ctx, cfg)", `cfg.Database.Setup = ""`, "database.NewSetup(ctx, cfg.Database.Server",
		"checkServerLogin(ctx, db, cfg)", "openServerStorage(ctx, cfg, db)", "startRuntime(ctx, db, cfg)")
	inOrder(t, "main.go", "runServer", "cfg := loadServerConfig()", "serveWithAccounts(cfg.AccountMode, cfg)")
	inOrder(t, "main.go", "serveWithAccounts", "startServerDatabase(", "taskEngine.RegisterWorker(ctx)", "prepareDatabase(ctx, db, cfg)", "exitIfMaintenanceMode(")
}

// inOrder requires that the function in file contains the steps once each
// and in this order.
func inOrder(t *testing.T, file, function string, steps ...string) {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(source), "\nfunc "+function+"(")
	body, _, closed := strings.Cut(body, "\n}\n")
	if !found || !closed {
		t.Fatalf("%s has no function %s", file, function)
	}
	last := -1
	for _, step := range steps {
		at := strings.Index(body, step)
		if at <= last || strings.Count(body, step) != 1 {
			t.Errorf("%s: unsafe startup order at %s", function, step)
		}
		last = at
	}
}
