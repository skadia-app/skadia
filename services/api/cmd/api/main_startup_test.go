package main

import (
	"os"
	"strings"
	"testing"
)

func TestStartupBackfillsCourseEligibilityAfterMigrationsWithoutBlockingHealthz(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	text := string(source)
	migrateIdx := strings.Index(text, "migrate.Run(setupCtx, db.Pool)")
	readyGateIdx := strings.Index(text, "courseEligibilityProjectionReady := &atomic.Bool{}")
	routerIdx := strings.Index(text, "chi.NewRouter()")
	backfillIdx := strings.LastIndex(text, "EnsureCourseEligibilityProjections(dbaccount.System(ctx, dbaccount.Compare))")
	serverIdx := strings.Index(text, "srv.ListenAndServe()")
	if migrateIdx < 0 {
		t.Fatalf("startup migrate.Run call missing")
	}
	if readyGateIdx < 0 {
		t.Fatalf("startup course eligibility readiness gate missing")
	}
	if backfillIdx < 0 {
		t.Fatalf("startup course eligibility backfill call missing")
	}
	if routerIdx < 0 {
		t.Fatalf("startup router setup anchor missing")
	}
	if serverIdx < 0 {
		t.Fatalf("startup server anchor missing")
	}
	if migrateIdx >= readyGateIdx || readyGateIdx >= routerIdx || routerIdx >= backfillIdx || backfillIdx >= serverIdx {
		t.Fatalf("course eligibility startup order invalid: migrate=%d readyGate=%d router=%d backfill=%d server=%d", migrateIdx, readyGateIdx, routerIdx, backfillIdx, serverIdx)
	}
}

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
	activate := strings.Index(text, "db.StartRuntime(ctx, cfg.DatabaseURL)")
	if install <= check || activate <= install || worker <= activate || migrations < 0 || check <= migrations || check >= worker || check >= prepare {
		t.Fatalf("unsafe startup order: migrations=%d storage=%d worker=%d preparation=%d", migrations, check, worker, prepare)
	}
}
