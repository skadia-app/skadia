package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// policyWrite returns a settings write of the policy keys: before holds the
// stored values, updates those the write names.
func policyWrite(before, updates map[string]string) settings.Write {
	w := settings.Write{Before: map[string]string{}, After: map[string]string{}, Updated: map[string]bool{}}
	for _, k := range []string{DerivedRebuildKey, BRouterModeKey} {
		w.Before[k] = settings.KeysByKey[k].Default
	}
	for k, v := range before {
		w.Before[k] = v
	}
	for k, v := range w.Before {
		w.After[k] = v
	}
	for k, v := range updates {
		w.After[k], w.Updated[k] = v, true
	}
	return w
}

// The recorded capability of the cluster: none until a worker records it,
// then that worker's latest recording.
func TestSegmentBuild_RecordAndRead(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, SegmentBuildKey); err != nil {
		t.Fatal(err)
	}
	st, err := ReadSegmentBuild(ctx, tx)
	if err != nil || st.Available || st.RecordedAt != nil || st.Workers == nil || len(st.Workers) != 0 {
		t.Fatalf("none recorded: %+v %v", st, err)
	}
	for _, want := range []bool{true, false, true} {
		if err := RecordSegmentBuild(ctx, tx, "test-geodata-worker", "", want); err != nil {
			t.Fatal(err)
		}
		if st, err := ReadSegmentBuild(ctx, tx); err != nil || st.Available != want || st.RecordedAt == nil || len(st.Workers) != 1 {
			t.Fatalf("recorded %v: %+v %v", want, st, err)
		}
	}
}

// storeSegmentBuildRecords writes the records as stored, past
// RecordSegmentBuild.
func storeSegmentBuildRecords(t *testing.T, tx pgx.Tx, recs map[string]segmentBuildRecord) {
	t.Helper()
	raw, err := json.Marshal(recs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, SegmentBuildKey, string(raw)); err != nil {
		t.Fatal(err)
	}
}

// The capability is recorded per geodata worker: build is available only
// when every worker seen within a week can build. A worker that signs off
// no longer counts; one that was not seen for a week neither, while a
// worker whose row still beats counts however old its record is.
func TestSegmentBuild_PerWorker(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	for _, q := range []string{`DELETE FROM server_settings WHERE key = '` + SegmentBuildKey + `'`,
		`DELETE FROM task_workers WHERE worker_id LIKE 'sbw-%'`} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	read := func() SegmentBuildState {
		t.Helper()
		st, err := ReadSegmentBuild(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	ids := func(st SegmentBuildState) []string {
		var out []string
		for _, w := range st.Workers {
			out = append(out, w.WorkerID)
		}
		return out
	}
	if err := RecordSegmentBuild(ctx, tx, "sbw-a", "host-a", true); err != nil {
		t.Fatal(err)
	}
	if err := RecordSegmentBuild(ctx, tx, "sbw-b", "host-b", false); err != nil {
		t.Fatal(err)
	}
	if st := read(); st.Available || !slices.Equal(ids(st), []string{"sbw-a", "sbw-b"}) || st.RecordedAt == nil {
		t.Fatalf("workers that differ: %+v", st)
	}
	if w := read().Workers[0]; w.Hostname != "host-a" || !w.Available || w.SeenAt.IsZero() {
		t.Fatalf("worker a = %+v", w)
	}
	if err := ForgetSegmentBuild(ctx, tx, "sbw-b"); err != nil {
		t.Fatal(err)
	}
	if st := read(); !st.Available || !slices.Equal(ids(st), []string{"sbw-a"}) {
		t.Fatalf("after b signed off: %+v", st)
	}

	// Records of last week: one whose worker still beats counts, one whose
	// worker is gone does not and is dropped by the next recording.
	old := time.Now().Add(-8 * 24 * time.Hour)
	storeSegmentBuildRecords(t, tx, map[string]segmentBuildRecord{
		"sbw-a":    {Available: true, RecordedAt: time.Now(), Hostname: "host-a"},
		"sbw-live": {Available: false, RecordedAt: old, Hostname: "host-l"},
		"sbw-gone": {Available: false, RecordedAt: old, Hostname: "host-g"},
	})
	if _, err := tx.Exec(ctx, `INSERT INTO task_workers (worker_id, hostname, runs_tasks) VALUES ('sbw-live', 'host-l', true)`); err != nil {
		t.Fatal(err)
	}
	if st := read(); st.Available || !slices.Equal(ids(st), []string{"sbw-a", "sbw-live"}) {
		t.Fatalf("with an old record of a live worker: %+v", st)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM task_workers WHERE worker_id = 'sbw-live'`); err != nil {
		t.Fatal(err)
	}
	if st := read(); !st.Available || !slices.Equal(ids(st), []string{"sbw-a"}) {
		t.Fatalf("after a week without the worker: %+v", st)
	}
	if err := RecordSegmentBuild(ctx, tx, "sbw-a", "host-a", true); err != nil {
		t.Fatal(err)
	}
	var v string
	if err := tx.QueryRow(ctx, `SELECT value FROM server_settings WHERE key = $1`, SegmentBuildKey).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if recs := parseSegmentBuild(v); len(recs) != 1 {
		t.Fatalf("stale records kept: %v", recs)
	}

	// A process that started again on the same host after a crash replaces
	// the record of its predecessor, whose row is gone.
	storeSegmentBuildRecords(t, tx, map[string]segmentBuildRecord{
		"sbw-crashed": {Available: false, RecordedAt: time.Now(), Hostname: "host-c"},
		"sbw-other":   {Available: true, RecordedAt: time.Now(), Hostname: "host-o"},
	})
	if err := RecordSegmentBuild(ctx, tx, "sbw-restarted", "host-c", true); err != nil {
		t.Fatal(err)
	}
	if st := read(); !st.Available || !slices.Equal(ids(st), []string{"sbw-other", "sbw-restarted"}) {
		t.Fatalf("after the restart: %+v", st)
	}

	// A value of the earlier shape reads as none recorded.
	if _, err := tx.Exec(ctx, `UPDATE server_settings SET value = 'true' WHERE key = $1`, SegmentBuildKey); err != nil {
		t.Fatal(err)
	}
	if st := read(); st.Available || len(st.Workers) != 0 {
		t.Fatalf("earlier shape: %+v", st)
	}
}

// The policy write check, judged on the stored values plus the write:
// build only when the cluster can build segments, and never with
// with_updates; a write that leaves the stored values as they are passes.
func TestPolicyWriteCheck(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	check := func(before, updates map[string]string) error {
		return settings.CheckWrite(ctx, tx, policyWrite(before, updates))
	}
	code := func(err error) string {
		if pe, ok := errors.AsType[*PolicyError](err); ok {
			return pe.Code
		}
		return ""
	}
	build := map[string]string{BRouterModeKey: BRouterModeBuild}

	// No capability recorded: build is refused, download is not.
	if _, err := tx.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, SegmentBuildKey); err != nil {
		t.Fatal(err)
	}
	err := check(nil, build)
	if code(err) != CodeValueNotOffered || !errors.Is(err, settings.ErrValidation) || !errors.Is(err, ErrNotOffered) {
		t.Fatalf("build without a record: %v", err)
	}
	if pe, _ := errors.AsType[*PolicyError](err); pe.Params["field"] != "brouter_mode" || pe.Params["value"] != BRouterModeBuild {
		t.Fatalf("params %v", pe.Params)
	}
	if err := check(nil, map[string]string{BRouterModeKey: BRouterModeDownload}); err != nil {
		t.Fatalf("download: %v", err)
	}
	// A worker without the capability recorded: still refused.
	if err := RecordSegmentBuild(ctx, tx, "test-geodata-worker", "", false); err != nil {
		t.Fatal(err)
	}
	if err := check(nil, build); code(err) != CodeValueNotOffered {
		t.Fatalf("build, worker without capability: %v", err)
	}
	// A stored build stays writable around: other keys, and build sent
	// again, leave it as stored.
	if err := check(build, map[string]string{DerivedRebuildKey: DerivedRebuildMonthly}); err != nil {
		t.Fatalf("monthly with build stored: %v", err)
	}
	if err := check(build, build); err != nil {
		t.Fatalf("build sent again: %v", err)
	}
	// With the capability recorded build is accepted.
	if err := RecordSegmentBuild(ctx, tx, "test-geodata-worker", "", true); err != nil {
		t.Fatal(err)
	}
	if err := check(nil, build); err != nil {
		t.Fatalf("build with the capability: %v", err)
	}

	// The combination: refused whether both come with the write or one is
	// stored; a stored combination (written before the rule) does not
	// block a write that leaves it as it is.
	withUpdates := map[string]string{DerivedRebuildKey: DerivedRebuildWithUpdates}
	both := map[string]string{DerivedRebuildKey: DerivedRebuildWithUpdates, BRouterModeKey: BRouterModeBuild}
	for name, tc := range map[string][2]map[string]string{
		"both in the write": {nil, both},
		"build stored":      {build, withUpdates},
		"with_updates kept": {withUpdates, build},
	} {
		err := check(tc[0], tc[1])
		if code(err) != CodeCombinationNotOffered || !errors.Is(err, ErrCombinationNotOffered) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := check(both, build); err != nil {
		t.Errorf("stored combination left as it is: %v", err)
	}
	if err := check(both, map[string]string{DerivedRebuildKey: DerivedRebuildMonthly}); err != nil {
		t.Errorf("stored combination resolved: %v", err)
	}
	// Keys of other settings never reach the policy rules.
	w := policyWrite(both, nil)
	w.Updated["tasks.timezone"] = true
	if err := settings.CheckWrite(ctx, tx, w); err != nil {
		t.Errorf("unrelated key: %v", err)
	}
}
