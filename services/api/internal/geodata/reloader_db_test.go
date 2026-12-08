package geodata

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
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
