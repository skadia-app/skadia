package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// Two server processes with names as long as the server accepts, equal up
// to the last byte. The one that stops cancels what its sessions have run
// for a while, for an account and on the map data, and nothing else. That
// holds with the login that owns the installation and with another one. A
// session of a login no server works with keeps its statement, whatever name
// it gives itself.
func TestStopCancelsOnlyTheQueriesOfItsProcess(t *testing.T) {
	for _, mode := range []dbaccount.Mode{dbaccount.Off, dbaccount.Strict} {
		for _, login := range []string{"owner", "other login"} {
			t.Run([]string{"off", "report", "strict"}[mode]+"/"+login, func(t *testing.T) {
				t.Parallel()
				checkQueryCancel(t, mode, login == "owner")
			})
		}
	}
}

func checkQueryCancel(t *testing.T, mode dbaccount.Mode, asOwner bool) {
	ctx, dsn := t.Context(), testdb.RequireSafeDSN(t)
	owner, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	const longest = 63
	shared := uuid.NewString()
	shared += strings.Repeat("-", longest-1-len(database.WorkerApplicationName(shared)))
	open := func(dsn, id string) *database.DB {
		t.Helper()
		db, err := database.NewSetup(ctx, dsn, id, mode)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.StartRuntime(ctx, dsn, dsn); err != nil {
			t.Fatal(err)
		}
		return db
	}
	login := dsn
	if !asOwner {
		login = testdb.SecondOwnerDSN(t)
	}
	stopping, other := open(login, shared+"a"), open(dsn, shared+"b")
	name, otherName := database.WorkerApplicationName(shared+"a"), database.WorkerApplicationName(shared+"b")
	namesake, err := pgxpool.ParseConfig(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	namesake.ConnConfig.RuntimeParams["application_name"] = name
	namesake.ConnConfig.RuntimeParams["statement_timeout"] = "0"
	foreign, err := pgxpool.NewWithConfig(ctx, namesake)
	if err != nil {
		t.Fatal(err)
	}

	work, stop := context.WithCancel(ctx)
	defer func() {
		stop()
		foreign.Close()
		stopping.Close()
		other.Close()
	}()
	run := func(work context.Context, pool *pgxpool.Pool) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := pool.Exec(work, "SELECT pg_sleep(120)")
			done <- err
		}()
		return done
	}
	running := func(name string, longerThan time.Duration) (n int) {
		t.Helper()
		if err := owner.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE application_name=$1
			AND state='active' AND query LIKE '%pg_sleep%' AND query_start < clock_timestamp()-$2::interval`, name, longerThan).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	await := func(what string, name string, longerThan time.Duration, want int) {
		t.Helper()
		for until := time.Now().Add(20 * time.Second); running(name, longerThan) != want; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(until) {
				t.Fatalf("%s: %d statements, want %d", what, running(name, longerThan), want)
			}
		}
	}

	account, maps := dbaccount.As(work, uuid.NewString()), dbaccount.System(work, dbaccount.Maps)
	stale := []<-chan error{run(account, stopping.Pool), run(maps, stopping.MapPool())}
	run(account, other.Pool)
	run(maps, other.MapPool())
	run(work, foreign)
	await("stopping process and foreign login", name, staleQueryAge, 3)
	await("other process", otherName, staleQueryAge, 2)
	run(account, stopping.Pool)
	await("recent statement", name, 0, 4)

	// Cut to what a session can carry, this is the name of the process.
	cancelWorkerQueries(stopping.Pool, name+"-longer")
	if n := running(name, 0); n != 4 {
		t.Fatalf("a longer name cancelled %d statements", 4-n)
	}
	cancelWorkerQueries(stopping.Pool, name)
	for _, done := range stale {
		select {
		case err := <-done:
			if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "57014" {
				t.Errorf("stale statement ended with %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("stale statement still runs")
		}
	}
	if own, others := running(name, 0), running(otherName, 0); own != 2 || others != 2 {
		t.Errorf("still running: %d recent and of the foreign login, %d of the other process", own, others)
	}
	if stopping.Accounts.Reports() != 0 || other.Accounts.Reports() != 0 {
		t.Error(stopping.Accounts.ReportCounts(), other.Accounts.ReportCounts())
	}
}

// Statements that hang can hold every connection of the pool. The stop then
// goes on without the cancel.
func TestStopGoesOnWithoutAFreeConnection(t *testing.T) {
	strictPool, _ := strict.Open(t)
	cfg := strictPool.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	held, err := pool.Acquire(dbaccount.System(t.Context(), dbaccount.Jobs))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	done := make(chan struct{})
	go func() {
		defer close(done)
		cancelWorkerQueries(pool, "skadia-api:"+uuid.NewString())
	}()
	select {
	case <-done:
	case <-time.After(shutdownCancelTimeout + 10*time.Second):
		held.Release()
		<-done
		t.Fatal("the cancel still waits for a connection")
	}
}
