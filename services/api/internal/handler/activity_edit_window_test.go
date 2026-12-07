package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func (f sportFlowFixture) postEditStatus(t *testing.T, op, activityID string, body any) int {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+activityID+"/"+op, bytes.NewReader(raw))
	req = req.WithContext(withUserAndAdmin(req.Context(), f.userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", activityID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	switch op {
	case "trim":
		f.h.TrimActivity(w, req)
	case "split":
		f.h.SplitActivity(w, req)
	default:
		t.Fatalf("unknown edit op %q", op)
	}
	return w.Code
}

func sameWindowState(a, b windowState) bool {
	samePos := func(x, y *float64) bool {
		if x == nil || y == nil {
			return x == nil && y == nil
		}
		return *x == *y
	}
	return a.startedAt.Equal(b.startedAt) && a.endedAt.Equal(b.endedAt) &&
		a.elapsed == b.elapsed && a.moving == b.moving &&
		a.distance == b.distance && a.avgSpeed == b.avgSpeed &&
		samePos(a.startLat, b.startLat) && samePos(a.endLat, b.endLat)
}

// A reprocess right after a trim or split writes exactly what the edit
// wrote: both derive the window values the same way.
func TestReprocessAfterEditIsNoOp(t *testing.T) {
	f := newEditWindowFixture(t)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	for _, tc := range []struct {
		name   string
		format string
		raw    []byte
		edit   func(id string)
	}{
		{"gpx trim", "gpx", buildEditWindowGPX(0), func(id string) {
			f.postEdit(t, "trim", id, map[string]string{"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339)})
		}},
		{"tcx trim", "tcx", buildEditWindowTCX(), func(id string) {
			f.postEdit(t, "trim", id, map[string]string{"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339)})
		}},
		{"tcx standing trim", "tcx", buildEditWindowTCX(), func(id string) {
			f.postEdit(t, "trim", id, map[string]string{
				"trim_start": editWindowBase.Add(20 * time.Minute).Format(time.RFC3339),
				"trim_end":   editWindowBase.Add(30 * time.Minute).Format(time.RFC3339),
			})
		}},
		{"gpx split", "gpx", buildEditWindowGPX(0), func(id string) {
			f.postEdit(t, "split", id, map[string]string{"split_at": to.Format(time.RFC3339)})
		}},
	} {
		id := f.importedFile(t, tc.format, tc.raw)
		tc.edit(id)
		edited := f.windowState(t, id)
		f.reprocess(t, id, "metrics")
		if got := f.windowState(t, id); !sameWindowState(edited, got) {
			t.Errorf("%s: reprocess changed the edited activity:\n edited %+v\n got    %+v", tc.name, edited, got)
		}
	}
}

// Trim bounds keep sub-second precision: a trim of a recording with
// fractional timestamps replays to the same window.
func TestTrimKeepsSubSecondBounds(t *testing.T) {
	f := newEditWindowFixture(t)
	const offset = 500 * time.Millisecond
	id := f.importedFile(t, "gpx", buildEditWindowGPX(offset))
	whole := f.windowState(t, id)
	if want := editWindowBase.Add(30*time.Minute + offset); !whole.endedAt.Equal(want) {
		t.Fatalf("imported ended_at = %s, want %s", whole.endedAt, want)
	}

	// Only trim_start: trim_end defaults to the stored fractional end.
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": editWindowBase.Add(5*time.Minute + offset).Format(time.RFC3339Nano),
	})
	trimmed := f.windowState(t, id)
	if !trimmed.endedAt.Equal(whole.endedAt) {
		t.Fatalf("trimmed ended_at = %s, want %s", trimmed.endedAt, whole.endedAt)
	}
	var stored string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT edit_data->>'trim_end' FROM activity_edits WHERE activity_id = $1 AND edit_type = 'trim'`, id).
		Scan(&stored); err != nil {
		t.Fatalf("read trim record: %v", err)
	}
	if got, err := time.Parse(time.RFC3339Nano, stored); err != nil || !got.Equal(whole.endedAt) {
		t.Errorf("stored trim_end = %q, want %s", stored, whole.endedAt.Format(time.RFC3339Nano))
	}

	f.reprocess(t, id, "metrics")
	if got := f.windowState(t, id); !sameWindowState(trimmed, got) {
		t.Errorf("reprocess changed the trim:\n trimmed %+v\n got     %+v", trimmed, got)
	}
}

// A trim only narrows the activity's current window; bounds outside it are
// rejected, also for the first part of a split.
func TestTrimOutsideCurrentWindowRejected(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": editWindowBase.Add(5 * time.Minute).Format(time.RFC3339),
		"trim_end":   editWindowBase.Add(25 * time.Minute).Format(time.RFC3339),
	})
	if code := f.postEditStatus(t, "trim", id, map[string]string{
		"trim_start": editWindowBase.Add(2 * time.Minute).Format(time.RFC3339),
	}); code != http.StatusBadRequest {
		t.Errorf("trim before the trimmed start: status %d, want 400", code)
	}

	f.postEdit(t, "split", id, map[string]string{"split_at": editWindowBase.Add(15 * time.Minute).Format(time.RFC3339)})
	if code := f.postEditStatus(t, "trim", id, map[string]string{
		"trim_end": editWindowBase.Add(20 * time.Minute).Format(time.RFC3339),
	}); code != http.StatusBadRequest {
		t.Errorf("trim of part 1 into part 2: status %d, want 400", code)
	}
	assertWindow(t, "part 1", f.windowState(t, id), editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute))
}
