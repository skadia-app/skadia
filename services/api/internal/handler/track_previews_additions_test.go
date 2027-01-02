package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type tourFixture struct {
	t    *testing.T
	pool *pgxpool.Pool
	h    *Handler
}

func newTourFixture(t *testing.T) *tourFixture {
	pool, sw := strict.Open(t)
	return &tourFixture{t: t, pool: testdb.Open(t), h: &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}}
}

func (f *tourFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *tourFixture) user() string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO users (id, username) VALUES ($1, $2)`, id, "tour-"+id)
	testdb.CleanupAccountsWithoutStreams(f.t, f.pool, id)
	f.t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `DELETE FROM activity_streams WHERE activity_id IN (SELECT id FROM activities WHERE user_id = $1)`, id); err != nil {
			f.t.Error(err)
		}
	})
	return id
}

// activity inserts an activity that begins that many hours after a fixed time.
// The columns are SQL assignments.
func (f *tourFixture) activity(user string, hour int, columns string) string {
	f.t.Helper()
	id := uuid.NewString()
	began := time.Date(2026, 5, 3, 0, 0, 0, 0, time.UTC).Add(time.Duration(hour) * time.Hour)
	f.exec(`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, has_gps) VALUES ($1, $2, 'cycling', $3, $3::timestamptz + interval '1 hour', true)`, id, user, began)
	if columns != "" {
		f.exec(`UPDATE activities SET `+columns+` WHERE id = $1`, id)
	}
	return id
}

func (f *tourFixture) track(id, line string) {
	f.t.Helper()
	f.exec(`INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox)
		SELECT $1, g, g, CASE WHEN ST_IsEmpty(g) THEN ST_MakeEnvelope(10, 50, 11, 51, 4326) ELSE ST_Expand(ST_Envelope(g), 1e-6) END
		FROM (SELECT ST_GeomFromText($2, 4326) AS g) s`, id, line)
}

func (f *tourFixture) call(handler http.HandlerFunc, user, method, body string, into any) string {
	f.t.Helper()
	ctx := contextWithTestUserID(dbaccount.As(f.t.Context(), user), user)
	r := httptest.NewRequestWithContext(ctx, method, "/", strings.NewReader(body))
	w := httptest.NewRecorder()
	handler(w, r)
	if w.Code != http.StatusOK {
		f.t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	raw := w.Body.String()
	if err := json.Unmarshal([]byte(raw), into); err != nil {
		f.t.Fatal(err)
	}
	return raw
}

// Previews have the line and the values without lifts only on request, and the
// line has the legs outside.
func TestGetTrackPreviews_LineAndNet(t *testing.T) {
	f := newTourFixture(t)
	user, other := f.user(), f.user()
	whole := f.activity(user, 0, "sport_type = 'multisport', elevation_gain_m = 700")
	for i, columns := range []string{"lift_count = 1, elevation_gain_m = 300, lift_ascent_m = 300", "is_virtual = true", "sport_type = 'running'"} {
		id := f.activity(user, i, columns)
		f.exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, id, whole)
		f.track(id, []string{"LINESTRING(10 50, 10.01 50)", "LINESTRING(20 50, 20.01 50)", "LINESTRING(10.05 50, 10.05 50.01)"}[i])
	}
	single := f.activity(user, 5, "distance_m = 1000")
	f.track(single, "LINESTRING(11 51, 11.01 51)")
	gym := f.activity(user, 6, "has_gps = false, is_indoor = true")
	foreign := f.activity(other, 7, "")
	f.track(foreign, "LINESTRING(12 52, 12.01 52)")
	ids := `"activity_ids":["` + strings.Join([]string{whole, single, gym, foreign}, `","`) + `"]`

	var plain model.TrackPreviewsResponse
	raw := f.call(f.h.GetTrackPreviews, user, http.MethodPost, `{`+ids+`}`, &plain)
	if len(plain.Items) != 3 || strings.Contains(raw, "track_geojson") || strings.Contains(raw, "without_lifts") {
		t.Fatalf("without a request: %s", raw)
	}
	var full model.TrackPreviewsResponse
	f.call(f.h.GetTrackPreviews, user, http.MethodPost, `{`+ids+`,"include_line":true,"include_net":true}`, &full)
	items := map[string]model.TrackPreviewItem{}
	for _, item := range full.Items {
		items[item.ID] = item
	}
	if len(items) != 3 {
		t.Fatalf("%d items", len(items))
	}
	for id, want := range map[string]string{
		whole:  `{"type":"MultiLineString","coordinates":[[[10,50],[10.01,50]],[[10.05,50],[10.05,50.01]]]}`,
		single: `{"type":"LineString","coordinates":[[11,51],[11.01,51]]}`,
	} {
		if got := items[id].TrackGeoJSON; got == nil || *got != want {
			t.Errorf("line %v, want %s", got, want)
		}
	}
	if items[gym].TrackGeoJSON != nil {
		t.Error("line of an activity without a track")
	}
	if net := items[whole].WithoutLifts; net == nil || !net.Deducted || net.LiftsDeducted != (model.LiftsDeducted{Ascent: true}) || *net.ElevationGainM != 400 || net.DistanceM != nil {
		t.Errorf("without lifts %+v", net)
	}
	if net := items[single].WithoutLifts; net == nil || net.Deducted || net.LiftsDeducted != (model.LiftsDeducted{}) || *net.DistanceM != 1000 {
		t.Errorf("activity without lifts %+v", net)
	}
}
