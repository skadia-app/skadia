package geodata

import (
	"errors"
	"net/http"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

func TestOfflineAdmin_MoveAndRetry(t *testing.T) {
	h := newOmHarness(t)
	if _, err := EstimateOfflineMove(h.ctx, h.tx, h.up); !errors.Is(err, ErrOfflineNothingDesired) {
		t.Fatalf("dry run without areas = %v", err)
	}
	if err := RequestOfflineMove(h.ctx, h.tx, h.up); !errors.Is(err, ErrOfflineNothingDesired) {
		t.Fatalf("move without areas = %v", err)
	}
	if err := RetryOfflineCells(h.ctx, h.tx); !errors.Is(err, ErrOfflineNothingFailed) {
		t.Fatalf("retry without failures = %v", err)
	}

	h.area("ad-a", omA, 8, true)
	h.area("ad-east", omEast, 8, false)
	// Nothing built yet: everything would be downloaded.
	est, err := EstimateOfflineMove(h.ctx, h.tx, h.up)
	if err != nil || est.ToBuild != h.monday || est.Cells != 2 || est.Bytes <= 0 {
		t.Fatalf("dry run before the build = %+v, %v", est, err)
	}
	h.buildOld()
	gets, _, _ := h.host.counts()
	moved, err := EstimateOfflineMove(h.ctx, h.tx, h.up)
	if err != nil || moved.ToBuild != h.monday || moved.Cells != 2 || moved.Bytes != est.Bytes {
		t.Fatalf("dry run from the old build = %+v, %v (before the build %+v)", moved, err, est)
	}
	if g, _, _ := h.host.counts(); g == gets {
		t.Fatal("dry run read nothing")
	}
	// The dry run changes nothing.
	if st := h.state(); st.MoveRequestedAt != nil || st.MoveSince != nil {
		t.Fatalf("dry run changed the state: %+v", st)
	}

	// The admin move covers the cell of the area without auto-update too.
	if err := RequestOfflineMove(h.ctx, h.tx, h.up); err != nil {
		t.Fatal(err)
	}
	if st := h.state(); st.MoveRequestedAt == nil {
		t.Fatal("move not requested")
	}
	h.mustRun(true)
	if h.built(cellW.String()) != h.monday || h.built(cellE.String()) != h.monday || h.built("overview") != h.monday {
		t.Fatalf("after the admin move: W %s, E %s", h.built(cellW.String()), h.built(cellE.String()))
	}
	if est, err := EstimateOfflineMove(h.ctx, h.tx, h.up); err != nil || est.Cells != 0 || est.Bytes != 0 {
		t.Fatalf("dry run on the target = %+v, %v", est, err)
	}

	// Retry needs a failed cell.
	h.exec(`UPDATE geo_offline_cells SET error = '{"code":"timeout"}' WHERE cell = $1`, cellE.String())
	if err := RetryOfflineCells(h.ctx, h.tx); err != nil {
		t.Fatalf("retry with a failed cell = %v", err)
	}

	// Upstream failures: the dry run and the request fail alike; a move
	// that cannot start is not requested.
	notRequested := func(what string) {
		t.Helper()
		if st := h.state(); st.MoveRequestedAt != nil {
			t.Fatalf("%s: move requested at %v", what, st.MoveRequestedAt)
		}
	}
	if _, err := EstimateOfflineMove(h.ctx, h.tx, nil); !isUpstreamReason(err, OfflineUpstreamNotConfigured) {
		t.Fatalf("no upstream = %v", err)
	}
	if err := RequestOfflineMove(h.ctx, h.tx, nil); !isUpstreamReason(err, OfflineUpstreamNotConfigured) {
		t.Fatalf("request without upstream = %v", err)
	}
	notRequested("no upstream")
	h.host.set(h.monday, synthOfflineArchive(t, []offlinemap.CellID{cellW, cellE}, 8, "5.0.0"))
	h.exec(`UPDATE geo_offline_cells SET schema_version = '3.0.0'`)
	_, err = EstimateOfflineMove(h.ctx, h.tx, h.up)
	if mm, ok := errors.AsType[*offlinemap.SchemaMismatchError](err); !ok || mm.Version.Raw != "5.0.0" {
		t.Fatalf("schema = %v", err)
	}
	err = RequestOfflineMove(h.ctx, h.tx, h.up)
	if mm, ok := errors.AsType[*offlinemap.SchemaMismatchError](err); !ok || mm.Version.Raw != "5.0.0" {
		t.Fatalf("request on another schema = %v", err)
	}
	notRequested("schema")
	h.host.setStatus(http.StatusServiceUnavailable)
	if _, err := EstimateOfflineMove(h.ctx, h.tx, h.up); !isUpstreamReason(err, OfflineUpstreamUnreachable) {
		t.Fatalf("unreachable = %v", err)
	}
	if err := RequestOfflineMove(h.ctx, h.tx, h.up); !isUpstreamReason(err, OfflineUpstreamUnreachable) {
		t.Fatalf("request while unreachable = %v", err)
	}
	notRequested("unreachable")
	h.host.setStatus(0)
}

func isUpstreamReason(err error, reason string) bool {
	ue, ok := errors.AsType[*OfflineUpstreamError](err)
	return ok && ue.Reason == reason
}

// "Erneut versuchen" clears the errors of every cell no run holds, so that
// the cells a manual run leaves for its budget are built by the automatic
// runs after it.
func TestOfflineAdmin_RetryClearsErrorsForLaterRuns(t *testing.T) {
	h := newOmHarness(t)
	h.area("ad-row", omRow, 8, true)
	h.buildOld()
	cells := []string{cellW.String(), cellE.String(), cellF.String()}
	h.exec(`UPDATE geo_offline_cells SET error = '{"code":"timeout"}' WHERE cell = ANY ($1::text[])`, cells)
	h.exec(`UPDATE geo_offline_cells SET error = '{"code":"interrupted"}', working_job_id = gen_random_uuid()
	         WHERE cell = 'overview'`)
	moved := func() int {
		n := 0
		for _, c := range cells {
			if h.built(c) == h.monday {
				n++
			}
		}
		return n
	}

	// Waiting for a decision: automatic runs leave the cells alone.
	h.mustRun(false)
	if n := moved(); n != 0 {
		t.Fatalf("automatic run moved %d cells waiting for a decision", n)
	}

	if err := RetryOfflineCells(h.ctx, h.tx); err != nil {
		t.Fatal(err)
	}
	for _, c := range cells {
		if r := h.row(c); r.Err != nil || r.NextAttemptAt != nil {
			t.Fatalf("cell %s after the retry = %+v", c, r)
		}
	}
	if r := h.row("overview"); r.Err == nil {
		t.Fatal("retry cleared the error of a cell a run holds")
	}
	h.exec(`UPDATE geo_offline_cells SET working_job_id = NULL, error = NULL WHERE cell = 'overview'`)

	// A budget below one cell: the manual run moves one cell, each
	// automatic run after it one more.
	h.b.budgetBytes = 1
	for i, want := range []int{1, 2, 3} {
		h.mustRun(i == 0)
		if n := moved(); n != want {
			t.Fatalf("run %d: %d cells moved, want %d", i+1, n, want)
		}
	}
}
