package geodata

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestReloader_RunsHooksInOrderAndJoinsFailures(t *testing.T) {
	invalidated := 0
	r := NewReloader(ReloaderConfig{Invalidate: func() { invalidated++ }})
	var order []string
	r.Register(ReloadCoverage, "reader", func(context.Context) error { order = append(order, "coverage/reader"); return nil })
	r.Register(ReloadCoverage, "png", func(context.Context) error { order = append(order, "coverage/png"); return errors.New("boom") })
	r.Register(ReloadRouting, "tiles", func(context.Context) error { panic("bad hook") })
	r.Register(ReloadElevation, "dem", func(context.Context) error { order = append(order, "elevation/dem"); return nil })
	r.Register(ReloadOSM, "search", func(context.Context) error { order = append(order, "osm/search"); return nil })

	err := r.Reload(context.Background(), ReloadCoverage)
	if err == nil || !strings.Contains(err.Error(), "coverage/png") {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(order, []string{"coverage/reader", "coverage/png"}) || invalidated != 1 {
		t.Fatalf("order %v invalidated %d", order, invalidated)
	}
	order = nil
	err = r.ReloadAll(context.Background())
	if err == nil || !strings.Contains(err.Error(), "routing/tiles: panic") {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(order, []string{"elevation/dem", "coverage/reader", "coverage/png", "osm/search"}) || invalidated != 2 {
		t.Fatalf("order %v invalidated %d", order, invalidated)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("unknown kind accepted")
		}
	}()
	r.Register("tiles", "x", func(context.Context) error { return nil })
}

func TestReloader_VersionChangesOfOtherProcessesReloadAll(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, VersionKey); err != nil {
		t.Fatal(err)
	}
	r := NewReloader(ReloaderConfig{DB: tx, Invalidate: func() {}})
	runs := 0
	for _, k := range ReloadKinds {
		r.Register(k, "count", func(context.Context) error {
			if k == ReloadElevation {
				runs++
			}
			return nil
		})
	}
	// The first read only records the version.
	if ran, err := r.CheckVersion(ctx); err != nil || ran {
		t.Fatalf("first check: %v %v", ran, err)
	}
	// Another process bumps it: every hook runs once.
	if _, err := BumpVersion(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if ran, err := r.CheckVersion(ctx); err != nil || !ran || runs != 1 {
		t.Fatalf("after a foreign bump: ran %v err %v runs %d", ran, err, runs)
	}
	if ran, _ := r.CheckVersion(ctx); ran {
		t.Fatal("reloaded without a change")
	}
	// This process bumps it: nothing to reload.
	v, err := BumpVersion(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	r.VersionBumped(ctx, v)
	if ran, _ := r.CheckVersion(ctx); ran {
		t.Fatal("reloaded after its own bump")
	}
	// A foreign bump before this process's own: the next check reloads.
	if _, err := BumpVersion(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if v, err = BumpVersion(ctx, tx); err != nil {
		t.Fatal(err)
	}
	r.VersionBumped(ctx, v)
	if ran, err := r.CheckVersion(ctx); err != nil || !ran || runs != 2 {
		t.Fatalf("after a foreign and an own bump: ran %v err %v runs %d", ran, err, runs)
	}
}

// A local reload that failed leaves the readers possibly stale: the bump of
// this process does not count as seen, and every check runs all hooks until
// one pass succeeds.
func TestReloader_FailedReloadIsRetriedByTheNextCheck(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	r := NewReloader(ReloaderConfig{DB: tx, Invalidate: func() {}})
	fail := true
	runs := 0
	r.Register(ReloadCoverage, "grids", func(context.Context) error {
		runs++
		if fail {
			return errors.New("grids unreadable")
		}
		return nil
	})
	if _, err := r.CheckVersion(ctx); err != nil {
		t.Fatal(err)
	}
	// A step's local reload fails, then the run bumps.
	if err := r.Reload(ctx, ReloadCoverage); err == nil {
		t.Fatal("want the hook's error")
	}
	v, err := BumpVersion(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	r.VersionBumped(ctx, v)
	// The next check reloads; the hook still fails, so the one after does
	// again, though the version did not change.
	if ran, err := r.CheckVersion(ctx); !ran || err == nil || runs != 2 {
		t.Fatalf("first check: ran %v err %v runs %d", ran, err, runs)
	}
	fail = false
	if ran, err := r.CheckVersion(ctx); !ran || err != nil || runs != 3 {
		t.Fatalf("second check: ran %v err %v runs %d", ran, err, runs)
	}
	if ran, _ := r.CheckVersion(ctx); ran || runs != 3 {
		t.Fatalf("reloaded after a successful pass: runs %d", runs)
	}
}

// failingQuerier fails every query while fail is set.
type failingQuerier struct {
	Querier
	fail *bool
}

func (q failingQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if *q.fail {
		return errRow{}
	}
	return q.Querier.QueryRow(ctx, sql, args...)
}

type errRow struct{}

func (errRow) Scan(...any) error { return errors.New("database not ready") }

// When the first version read fails, a bump may happen before the first
// successful one: that read reloads every hook once.
func TestReloader_FirstReadAfterAFailedOneReloadsAll(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	fail := true
	r := NewReloader(ReloaderConfig{DB: failingQuerier{Querier: tx, fail: &fail}, Invalidate: func() {}})
	runs := 0
	r.Register(ReloadOSM, "count", func(context.Context) error { runs++; return nil })
	if _, err := r.CheckVersion(ctx); err == nil {
		t.Fatal("want a read error")
	}
	fail = false
	if ran, err := r.CheckVersion(ctx); !ran || err != nil || runs != 1 {
		t.Fatalf("first successful read: ran %v err %v runs %d", ran, err, runs)
	}
	if ran, _ := r.CheckVersion(ctx); ran {
		t.Fatal("reloaded again without a change")
	}
	// A process whose first read succeeds only records the version.
	r2 := NewReloader(ReloaderConfig{DB: tx, Invalidate: func() {}})
	r2.Register(ReloadOSM, "count", func(context.Context) error { runs++; return nil })
	if ran, err := r2.CheckVersion(ctx); ran || err != nil {
		t.Fatalf("fresh process: ran %v err %v", ran, err)
	}
}
