package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// Clients translate what a merge refuses or leaves out, so every answer
// carries a code beside its English text.
func TestFusionMergeAnswersCarryCodes(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	t.Cleanup(shutdown.Reset)
	ctx := t.Context()
	meta := insertMinimalActivity(t, h.DB, user)
	other := insertMinimalActivity(t, h.DB, user)
	gear := insertTestGearForFusion(t, h, user, "Turned Into A Part")
	assignTestPrimaryGear(t, h, user, meta, gear)
	if _, err := pool.Exec(ctx, `UPDATE gear SET review_status = 'converted' WHERE id = $1`, gear); err != nil {
		t.Fatal(err)
	}
	group := mergeTestGroup(t, h.DB, user, []string{meta, other})
	merge := func() *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.FusionMerge(rr, httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false), http.MethodPost, "/api/v1/fusion-merge",
			strings.NewReader(mustJSON(FusionMergeRequest{GroupID: group, Sources: []string{meta, other}, FieldMap: map[string]string{"hr": meta}, GearSource: &meta}))))
		return rr
	}
	refused := func(want string) {
		t.Helper()
		rr := merge()
		var problem struct{ Code, Detail string }
		if err := json.Unmarshal(rr.Body.Bytes(), &problem); err != nil {
			t.Fatal(err)
		}
		if rr.Code != http.StatusConflict || problem.Code != want || problem.Detail == "" {
			t.Fatalf("merge = %d %s, want 409 with code %s", rr.Code, rr.Body.String(), want)
		}
	}

	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx) //nolint:errcheck
	if err := database.LockWorkshopAssignmentsTx(ctx, lock, user); err != nil {
		t.Fatal(err)
	}
	refused("workshop_busy")
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	rr := merge()
	var merged fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &merged); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusCreated || len(merged.WarningDetails) != 1 || len(merged.Warnings) != 1 {
		t.Fatalf("merge with unavailable gear = %d %s, want one warning", rr.Code, rr.Body.String())
	}
	if w := merged.WarningDetails[0]; w.Code != "gear_unavailable" || w.Params["gear_id"] != gear || w.Message != merged.Warnings[0] {
		t.Fatalf("warning = %+v, want gear_unavailable for %s", w, gear)
	}

	shutdown.Reset() // the work after the commit holds a member of the group
	refused(fusionCodeAlreadyMerged)
}
