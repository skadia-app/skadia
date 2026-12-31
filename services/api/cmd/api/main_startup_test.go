package main

import (
	"os"
	"strings"
	"testing"
)

func TestStorageCheckBeforeWorkerAndDatabasePreparation(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	migrations := strings.Index(text, "migrate.Run(setupCtx, db.Pool)")
	check := strings.Index(text, "storageReady(dbaccount.System(ctx, dbaccount.Admin), cfg, store)")
	worker := strings.Index(text, "taskEngine.RegisterWorker(ctx)")
	prepare := strings.Index(text, "prepareDatabase(ctx, db, cfg)")
	install := strings.Index(text, "prepareInstallation(ctx, db, cfg)")
	activate := strings.Index(text, "db.StartRuntime(ctx, cfg.Database.Server)")
	if install <= check || activate <= install || worker <= activate || migrations < 0 || check <= migrations || check >= worker || check >= prepare {
		t.Fatalf("unsafe startup order: migrations=%d storage=%d worker=%d preparation=%d", migrations, check, worker, prepare)
	}
}
