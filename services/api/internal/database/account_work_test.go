package database

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The account role may not call set_config. Work of an account sets its
// transaction settings through the session helper.
func TestAccountWorkSetsLocalSettings(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), e.user)
	id := e.activity(vtAct{})

	t.Run("value check store", func(t *testing.T) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cache := &lockTimeoutProbeCache{}
		storeValueCheckBestEffort(ctx, tx, cache, id, e.user, "h", valuecheck.Result{})
		if err := tx.Commit(ctx); err != nil || cache.during != "200ms" {
			t.Fatalf("lock_timeout during the store %q, %v", cache.during, err)
		}
		if hash, _, _, err := (PgValueCheckCache{}).Get(ctx, db.Pool, id); err != nil || hash != "h" {
			t.Fatalf("stored result %q, %v", hash, err)
		}
	})
	t.Run("gear merge", func(t *testing.T) {
		primary := gearMergeCreateGear(t, e.db, e.user, "Gravel bike")
		secondary := gearMergeCreateGear(t, e.db, e.user, "Gravel bike (copy)")
		if err := mergeGearNow(ctx, db, e.user, primary, secondary); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("reverted fusion result", func(t *testing.T) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		deletion, err := DeleteRevertedFusionTx(ctx, tx, e.user, id, nil)
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil || len(deletion.deletedIDs) != 1 {
			t.Fatal(deletion.deletedIDs, err)
		}
	})
}

// Work of an account reads account-bound data through the views of its
// search path. A fixed schema name in front of such a name reads past them.
func TestAccountWorkReadsThroughAccountViews(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), e.user)
	id := e.activity(vtAct{})
	e.exec(`INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type) VALUES ($1, '2026-03-04 05:00Z', 52, 'garmin_fit')`, e.user)
	e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, distance_m, ascent_m, descent_m, confidence, source)
		VALUES ($1, '2026-03-04 09:00Z', '2026-03-04 09:06Z', 360, 1500, 400, 0, 'high', 'heuristic')`, id)

	if entries, err := db.GetHealthHRV(ctx, e.user, "2026-03-01", "2026-03-07"); err != nil || len(entries) == 0 {
		t.Errorf("hrv series: %d entries, %v", len(entries), err)
	}
	if entry, err := latestHRVEntry(ctx, db, e.user); err != nil || entry == nil {
		t.Errorf("latest hrv value: %v, %v", entry, err)
	}
	if lifts, err := db.GetLiftCandidates(ctx, id, e.user, LiftCandidateFilter{}); err != nil || len(lifts) != 1 {
		t.Errorf("lift candidates: %d, %v", len(lifts), err)
	}
	if _, err := db.GetOwnedActivityZoneDistributionInputs(ctx, e.user, id); err != nil {
		t.Errorf("zone inputs: %v", err)
	}
}

// The exploration area is computed and stored after its request has gone,
// as the account of that request.
func TestAccountWorkOutlivesItsRequest(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	ctx, cancel := context.WithCancel(dbaccount.As(t.Context(), e.user))
	cancel()
	if _, _, err := db.GetTerraIncognitaCoverageCached(ctx, e.user, 100); err != nil {
		t.Fatal(err)
	}
	var stored bool
	if err := e.pool.QueryRow(e.ctx, `SELECT EXISTS (SELECT 1 FROM terra_incognita_cache WHERE user_id = $1)`, e.user).Scan(&stored); err != nil || !stored {
		t.Fatalf("stored area: %t, %v", stored, err)
	}
}

// slowCounts delays the pending count of one account and the notification
// count of another beyond the limit of the notification count.
type slowCounts struct{ pending, unread string }

func (s slowCounts) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) != 1 {
		return ctx
	}
	account := fmt.Sprint(data.Args[0])
	if (strings.Contains(data.SQL, "enrichment_status") && account == s.pending) ||
		(strings.Contains(data.SQL, "FROM notifications") && account == s.unread) {
		time.Sleep(unreadCountTimeout + 200*time.Millisecond)
	}
	return ctx
}

func (slowCounts) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The job display reads both counters of an account in one pass on one
// connection of that account. The pending count has the time of its caller;
// only the notification count has a short limit of its own, and its failure
// leaves the other counter.
func TestAccountCountsShareOnePass(t *testing.T) {
	e := newVTEnv(t)
	other := insertTestUser(t, e.db)
	for _, account := range []string{e.user, other} {
		e.exec(`INSERT INTO activities (user_id, sport_type, started_at, enrichment_status) VALUES ($1, 'cycling', now(), 'pending')`, account)
		e.exec(`INSERT INTO notifications (user_id, category, title) VALUES ($1, 'system', 'sample')`, account)
	}
	pool, sw := strict.Open(t, slowCounts{pending: e.user, unread: other})
	db := &DB{Pool: pool, Accounts: sw}

	before := pool.Stat().AcquireCount()
	counts, err := db.SampleAccountCounts(t.Context(), []string{e.user, other, e.user})
	if got := pool.Stat().AcquireCount() - before; got != 2 {
		t.Errorf("%d connections taken for two accounts, want one each", got)
	}
	slow, cut := counts[e.user], counts[other]
	if slow.PendingEnrichments == nil || *slow.PendingEnrichments != 1 || slow.UnreadNotifications == nil || *slow.UnreadNotifications != 1 {
		t.Errorf("counters after a slow pending count: %+v", slow)
	}
	if cut.PendingEnrichments == nil || *cut.PendingEnrichments != 1 || cut.UnreadNotifications != nil || err == nil {
		t.Errorf("counters after a notification count beyond its limit: %+v, %v", cut, err)
	}
}

// The token of the summit tiles joins the places of its account with the
// version of the map data, a setting of the instance: each part is read
// under its own identity.
func TestAccountWorkReadsInstanceSettingsApart(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	var before *string
	if err := e.pool.QueryRow(e.ctx, `SELECT (SELECT value FROM server_settings WHERE key = $1)`, GeodataVersionKey).Scan(&before); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO server_settings (key, value) VALUES ($1, '7001') ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, GeodataVersionKey)
	t.Cleanup(func() {
		if before == nil {
			_, _ = e.pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = $1`, GeodataVersionKey)
			return
		}
		_, _ = e.pool.Exec(context.Background(), `UPDATE server_settings SET value = $2 WHERE key = $1`, GeodataVersionKey, *before)
	})
	token, err := db.GetSummitTileVersion(dbaccount.As(t.Context(), e.user), e.user)
	if err != nil || !strings.HasSuffix(token, "-7001") {
		t.Fatalf("summit tile version %q, want the stored geodata version at its end (%v)", token, err)
	}
}
