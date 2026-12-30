package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// seedLegacyFusion recreates a stored fusion without a recording group.
// Leave the cleanup trigger enabled, as it is when importing older data.
func seedLegacyFusion(t *testing.T, db *database.DB, owner, merged string, sources ...string) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := legacyFusionLinks(t, tx, owner, merged, hrAndPowerFields(sources), sources); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	db.StartCountingRefresh(ctx, owner)
}

// hrAndPowerFields takes heart rate from the first recording and power from the
// second.
func hrAndPowerFields(sources []string) map[string]string {
	return map[string]string{"hr": sources[0], "power": sources[1]}
}

// legacyFusionLinks stores the links as a merge without a group wrote them: an
// entry per chosen field, and "_" for a source that no field names.
func legacyFusionLinks(t *testing.T, tx pgx.Tx, owner, merged string, fields map[string]string, sources []string) error {
	t.Helper()
	ctx := t.Context()
	if _, err := tx.Exec(ctx, `UPDATE activities SET parent_id=$1 WHERE id=ANY($2::uuid[]) AND user_id=$3`, merged, sources, owner); err != nil {
		return err
	}
	return database.InsertFusionMemberships(ctx, tx, deriveFusionMemberships(merged, owner, fields, sources))
}

// forBothFusionKinds runs test for a stored fusion without a recording group
// and for one that a merge within a group makes.
func forBothFusionKinds(t *testing.T, test func(t *testing.T, grouped bool)) {
	t.Helper()
	t.Run("without a group", func(t *testing.T) { test(t, false) })
	t.Run("within a group", func(t *testing.T) { test(t, true) })
}

// mergeWithinGroup merges two recordings of the group through the endpoint,
// takes heart rate from the first and power from the second, and returns the
// result after ending the work that follows the commit, which else holds a
// member of the group against the next change.
func mergeWithinGroup(t *testing.T, h *Handler, owner, group, hr, power string) string {
	t.Helper()
	body := mustJSON(map[string]any{"group_id": group, "sources": []string{hr, power}, "field_map": map[string]string{"hr": hr, "power": power}})
	req := httptest.NewRequestWithContext(withUserAndAdmin(t.Context(), owner, false), http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, req)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || rr.Code != http.StatusCreated || created.ID == "" {
		t.Fatalf("merge: %d %s", rr.Code, rr.Body)
	}
	shutdown.Reset()
	return created.ID
}

// fuseForRevert fuses the two recordings, within a new group of both if grouped.
func fuseForRevert(t *testing.T, h *Handler, owner string, grouped bool, a, b string) (merged, group string) {
	t.Helper()
	if !grouped {
		merged = insertMinimalActivity(t, h.DB, owner)
		seedLegacyFusion(t, h.DB, owner, merged, a, b)
		return merged, ""
	}
	base := time.Date(2024, 11, 1, 9, 0, 0, 0, time.UTC)
	setFusionTestWindows(t, h.DB, base, a, b)
	lat, lng := new(47.6), new(11.6)
	insertStreams(t, h.DB, a, []model.StreamPoint{{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(135))}})
	insertStreams(t, h.DB, b, []model.StreamPoint{{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(215))}})
	group = mergeTestGroup(t, h.DB, owner, []string{a, b})
	return mergeWithinGroup(t, h, owner, group, a, b), group
}

// expectPlainGroup expects the group to hold exactly these recordings, one of
// them as its primary and the others as secondary.
func expectPlainGroup(t *testing.T, pool *pgxpool.Pool, group string, recordings ...string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT m.activity_id::text, m.activity_id = g.primary_activity_id, a.is_group_secondary
		FROM recording_groups g
		JOIN recording_group_members m ON m.group_id = g.id
		JOIN activities a ON a.id = m.activity_id
		WHERE g.id = $1`, group)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var members []string
	primaries := 0
	for rows.Next() {
		var id string
		var primary, secondary bool
		if err := rows.Scan(&id, &primary, &secondary); err != nil {
			t.Fatal(err)
		}
		if primary == secondary {
			t.Errorf("member %s: primary %v, secondary %v", id, primary, secondary)
		}
		if primary {
			primaries++
		}
		members = append(members, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(members)
	want := slices.Clone(recordings)
	slices.Sort(want)
	if !slices.Equal(members, want) || primaries != 1 {
		t.Errorf("members %v with %d primaries, want %v with one", members, primaries, want)
	}
}
