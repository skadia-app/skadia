package geodata

import (
	"context"
	"errors"
	"testing"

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
// then the last recording.
func TestSegmentBuild_RecordAndRead(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, SegmentBuildKey); err != nil {
		t.Fatal(err)
	}
	st, err := ReadSegmentBuild(ctx, tx)
	if err != nil || st.Available || st.RecordedAt != nil {
		t.Fatalf("none recorded: %+v %v", st, err)
	}
	for _, want := range []bool{true, false, true} {
		if err := RecordSegmentBuild(ctx, tx, want); err != nil {
			t.Fatal(err)
		}
		if st, err := ReadSegmentBuild(ctx, tx); err != nil || st.Available != want || st.RecordedAt == nil {
			t.Fatalf("recorded %v: %+v %v", want, st, err)
		}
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
	if err := RecordSegmentBuild(ctx, tx, false); err != nil {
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
	if err := RecordSegmentBuild(ctx, tx, true); err != nil {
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
