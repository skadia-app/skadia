package importer

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const tier2GoldenHint = "the comparison of two recordings gives another result. " +
	"If that is intended, raise Tier2CompareVersion and update this value; otherwise stored results stay in use although a new comparison would differ"

// straightTrack runs east from xM for n points every stepM metres, yM metres
// north of the reference point.
func straightTrack(xM, yM, stepM float64, n int) []LatLng {
	track := make([]LatLng, n)
	for i := range track {
		track[i] = metresToLatLng(xM+float64(i)*stepM, yM)
	}
	return track
}

// Fixed tracks and their results. Each case depends on one rule.
func TestTier2CompareVersion_Golden(t *testing.T) {
	if Tier2CompareVersion != 1 {
		t.Errorf("Tier2CompareVersion = %d: update the values of this test for the new version", Tier2CompareVersion)
	}
	curve := newRouteCurve(20000, routeHeading)
	rng := rand.New(rand.NewPCG(3, 4))
	// More points than are queried, partly outside the radius.
	noisy := sampleTrack(curve, 0, 20000, 7, 0, 70, rng)
	sparse := sampleTrack(curve, 0, 15000, 45, 0, 0, rng)
	legs := gpsRoute{points: append(straightTrack(0, 0, 40, 10), straightTrack(760, 0, 40, 10)...)}
	inTheGap := straightTrack(370, 0, 40, 10)
	split := legs
	split.breaks = []int{10}
	for _, tc := range []struct {
		name string
		a, b gpsRoute
		want string
	}{
		{"noise and sampling", gpsRoute{points: noisy}, gpsRoute{points: sparse}, "57.67 100.00"},
		{"inside the radius", gpsRoute{points: straightTrack(0, 49, 20, 50)}, gpsRoute{points: straightTrack(0, 0, 20, 50)}, "100.00 100.00"},
		{"outside the radius", gpsRoute{points: straightTrack(0, 51, 20, 50)}, gpsRoute{points: straightTrack(0, 0, 20, 50)}, "0.00 0.00"},
		{"gap below the limit", gpsRoute{points: straightTrack(0, 0, 499, 12)}, gpsRoute{points: straightTrack(0, 0, 50, 110)}, "100.00 100.00"},
		{"gap above the limit", gpsRoute{points: straightTrack(0, 0, 501, 12)}, gpsRoute{points: straightTrack(0, 0, 50, 110)}, "91.67 19.09"},
		{"one recording", legs, gpsRoute{points: inTheGap}, "15.00 100.00"},
		{"two legs", split, gpsRoute{points: inTheGap}, "15.00 30.00"},
	} {
		aInB, bInA := routeCoverage(tc.a, tc.b, tier2RadiusM)
		if got := fmt.Sprintf("%.2f %.2f", aInB, bInA); got != tc.want {
			t.Errorf("%s: coverage %s, want %s: %s", tc.name, got, tc.want, tier2GoldenHint)
		}
	}

	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertImporterPhotoTestUser(t, pool)
	start := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	insert := func(n int, offset time.Duration, sport string, parent *string, track []LatLng) string {
		t.Helper()
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", 293000+n) // the order counts
		if _, err := pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, parent_id, started_at, ended_at, has_gps, distance_m, avg_heart_rate)
			VALUES ($1, $2, $3, $4, $5::timestamptz, $5::timestamptz + interval '1 hour', true, 1000, $6)`,
			id, userID, sport, parent, start.Add(offset), 100*(n%2)); err != nil {
			t.Fatal(err)
		}
		points := make([]model.StreamPoint, len(track))
		for i := range track {
			points[i] = model.StreamPoint{Time: start.Add(offset + time.Duration(i)*time.Second), Lat: &track[i].Lat, Lng: &track[i].Lng}
		}
		if len(points) > 0 {
			if err := db.ReplaceStreams(ctx, id, points); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	full := insert(1, 0, "cycling", nil, noisy)
	part := insert(2, 90*time.Second, "cycling", nil, sparse)
	short := insert(3, 0, "cycling", nil, straightTrack(0, 0, 20, tier2MinPoints-1))
	enough := insert(4, 0, "cycling", nil, straightTrack(0, 0, 20, 10))
	multi := insert(5, 0, "multisport", nil, nil)
	insert(7, 0, "cycling", &multi, legs.points[:10])
	insert(8, time.Minute, "running", &multi, legs.points[10:])
	along := insert(9, 0, "cycling", nil, straightTrack(0, 0, 40, 29))
	between := insert(10, 0, "cycling", nil, inTheGap)
	for _, tc := range []struct {
		name, a, b string
		threshold  float64
		want       string
	}{
		{"both directions", full, part, 60, "57.67 2 1 90"},
		{"too few points", short, enough, 60, "no match"},
		{"enough points", enough, enough, 60, "100.00 1 1 0"},
		{"legs", multi, along, 60, "75.86 2 2 0"},
		{"at the threshold", multi, between, 30, "15.00 2 1 0"},
		{"below the threshold", multi, between, 31, "no match"},
	} {
		for _, ids := range [][2]string{{tc.a, tc.b}, {tc.b, tc.a}} {
			c, err := NewTier2Comparer(db, userID, tc.threshold).Compare(ctx, ids[0], ids[1])
			if err != nil {
				t.Fatal(err)
			}
			got := "no match"
			if c != nil {
				if ids[0] != tc.a {
					c.FieldRichnessA, c.FieldRichnessB = c.FieldRichnessB, c.FieldRichnessA
				}
				got = fmt.Sprintf("%.2f %d %d %.0f", c.OverlapPercent, c.FieldRichnessA, c.FieldRichnessB, c.TimeDiffSec)
			}
			if got != tc.want {
				t.Errorf("%s: %s, want %s: %s", tc.name, got, tc.want, tier2GoldenHint)
			}
		}
	}
}

// The fingerprint of a pair changes with exactly the values that change
// countFields. Every field of the activity is tried, so a new one in
// countFields has to be added to database.fusionSideInputsSQL.
func TestFusionFingerprintFollowsCountFields(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertImporterPhotoTestUser(t, pool)
	start := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	id := uuid.NewString()
	for _, id := range []string{id, uuid.NewString()} {
		if _, err := pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, has_gps)
			VALUES ($1, $2, 'cycling', $3::timestamptz, $3::timestamptz + interval '1 hour', true)`, id, userID, start); err != nil {
			t.Fatal(err)
		}
	}
	fingerprint := func() string {
		t.Helper()
		pass, err := db.LoadFusionPass(ctx, userID, Tier2CompareVersion)
		if err != nil || len(pass.Pairs) != 1 {
			t.Fatalf("pairs = %v, %v, want one", pass.Pairs, err)
		}
		return pass.Pairs[0].Fingerprint
	}
	unset := fingerprint()
	values := []float64{-3, 0, 0.4, 5, 40}
	counted := 0
	typ := reflect.TypeFor[model.Activity]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		if field.Type.Kind() != reflect.Pointer {
			continue
		}
		kind := field.Type.Elem().Kind()
		if kind != reflect.Float64 && kind != reflect.Int && kind != reflect.Int64 {
			continue
		}
		count := func(value float64) int {
			var a model.Activity
			v := reflect.New(field.Type.Elem())
			if kind == reflect.Float64 {
				v.Elem().SetFloat(value)
			} else {
				v.Elem().SetInt(int64(value))
			}
			reflect.ValueOf(&a).Elem().Field(i).Set(v)
			return countFields(&a)
		}
		if count(5) == 0 {
			continue
		}
		counted++
		column, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		for _, value := range values {
			if kind != reflect.Float64 && value != math.Trunc(value) {
				continue
			}
			if _, err := pool.Exec(ctx, `UPDATE activities SET `+column+` = $2::float8 WHERE id = $1`, id, value); err != nil {
				t.Fatalf("%s = %v: %v", column, value, err)
			}
			if changed, want := fingerprint() != unset, count(value) != 0; changed != want {
				t.Errorf("%s = %v changes the fingerprint: %v, the count: %v; keep countFields and database.fusionSideInputsSQL in step", column, value, changed, want)
			}
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET `+column+` = NULL WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	if counted != 8 {
		t.Errorf("countFields counts %d fields on their own, the fingerprint covers 8", counted)
	}
}
