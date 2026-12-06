package database

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestResolveBackfillCountry(t *testing.T) {
	nz := &CountryBoundary{Name: "Testland A", Code: "NZ"}
	tests := []struct {
		name     string
		existing *string
		local    *CountryBoundary
		wantName string
		wantCode string
		wantOK   bool
	}{
		{"no local country", nil, nil, "", "", false},
		{"empty point takes local pair", nil, nz, "Testland A", "NZ", true},
		{"empty point takes local name without code", strPtr(" "), &CountryBoundary{Name: "Enclave E"}, "Enclave E", "", true},
		{"same name receives code", strPtr("testland a"), nz, "testland a", "NZ", true},
		{"name of the code in another language", strPtr("Neuseeland"), nz, "Neuseeland", "NZ", true},
		{"other country keeps its name without code", strPtr("Australia"), nz, "", "", false},
		{"no local code for an existing name", strPtr("Enclave E"), &CountryBoundary{Name: "Enclave E"}, "", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name, code, ok := resolveBackfillCountry(tc.existing, tc.local)
			if name != tc.wantName || code != tc.wantCode || ok != tc.wantOK {
				t.Fatalf("resolveBackfillCountry() = (%q, %q, %v), want (%q, %q, %v)",
					name, code, ok, tc.wantName, tc.wantCode, tc.wantOK)
			}
		})
	}
}

type countryBackfillActivity struct {
	virtual          bool
	start, end       *[2]float64 // lng, lat
	location         *[2]float64
	startCountry     *string
	startCountryCode *string
	track            string
}

func insertCountryBackfillActivity(t *testing.T, ctx context.Context, tx pgx.Tx, userID string, a countryBackfillActivity) string {
	t.Helper()
	id := uuid.NewString()
	point := func(p *[2]float64) any {
		if p == nil {
			return nil
		}
		return []float64{p[0], p[1]}
	}
	var locLng, locLat any
	if a.location != nil {
		locLng, locLat = a.location[0], a.location[1]
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, sport_type, started_at, is_virtual,
			start_location, end_location, location_lng, location_lat,
			start_country, start_country_code
		)
		VALUES (
			$1, $2, 'cycling', $3, $4,
			CASE WHEN $5::float8[] IS NULL THEN NULL ELSE ST_SetSRID(ST_MakePoint(($5::float8[])[1], ($5::float8[])[2]), 4326) END,
			CASE WHEN $6::float8[] IS NULL THEN NULL ELSE ST_SetSRID(ST_MakePoint(($6::float8[])[1], ($6::float8[])[2]), 4326) END,
			$7, $8, $9, $10
		)`,
		id, userID, time.Now().UTC(), a.virtual, point(a.start), point(a.end), locLng, locLat,
		a.startCountry, a.startCountryCode,
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if a.track != "" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_tracks (activity_id, track_full)
			VALUES ($1, ST_GeomFromText($2, 4326))`, id, a.track); err != nil {
			t.Fatalf("insert track: %v", err)
		}
	}
	return id
}

func insertCountryBackfillUser(t *testing.T, ctx context.Context, tx pgx.Tx) string {
	t.Helper()
	userID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, "ctrybf_"+userID[:8], "ctrybf_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return userID
}

type activityCountryFields struct {
	startCountry, startCode, endCountry, endCode, locCountry, locCode *string
	visited                                                           []string
}

func loadActivityCountryFields(t *testing.T, ctx context.Context, tx pgx.Tx, id string) activityCountryFields {
	t.Helper()
	var f activityCountryFields
	if err := tx.QueryRow(ctx, `
		SELECT start_country, start_country_code, end_country, end_country_code,
		       location_country, location_country_code, visited_country_codes
		FROM activities WHERE id = $1`, id).Scan(
		&f.startCountry, &f.startCode, &f.endCountry, &f.endCode, &f.locCountry, &f.locCode, &f.visited,
	); err != nil {
		t.Fatalf("load activity: %v", err)
	}
	return f
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestBackfillActivityCountries(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	cols := probeColumns(t, ctx, tx)
	userID := insertCountryBackfillUser(t, ctx, tx)
	otherUser := insertCountryBackfillUser(t, ctx, tx)

	gps := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{
		start: &[2]float64{168, -45}, end: &[2]float64{179.5, -40}, track: trackAcrossFixtures,
	})
	translated := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{
		start: &[2]float64{168, -45}, startCountry: strPtr("Neuseeland"),
	})
	mismatch := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{
		start: &[2]float64{168, -45}, startCountry: strPtr("Australia"),
	})
	virtual := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{
		virtual: true, start: &[2]float64{168, -45},
	})
	manual := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{
		location: &[2]float64{170.5, -41.5},
	})

	run := func(owner, id string) bool {
		t.Helper()
		changed, err := backfillActivityCountries(ctx, tx, cols, owner, id)
		if err != nil {
			t.Fatalf("backfill %s: %v", id, err)
		}
		return changed
	}

	// Another user's ID never touches the activity.
	if run(otherUser, gps) {
		t.Fatal("backfill changed an activity of another user")
	}
	if f := loadActivityCountryFields(t, ctx, tx, gps); f.startCode != nil || len(f.visited) != 0 {
		t.Fatalf("activity changed through another user: %+v", f)
	}

	if !run(userID, gps) {
		t.Fatal("gps activity: changed = false, want true")
	}
	f := loadActivityCountryFields(t, ctx, tx, gps)
	if deref(f.startCountry) != "Testland A" || deref(f.startCode) != "NZ" ||
		deref(f.endCountry) != "Testland B" || deref(f.endCode) != "PE" {
		t.Fatalf("gps activity points = start %s/%s end %s/%s", deref(f.startCountry), deref(f.startCode), deref(f.endCountry), deref(f.endCode))
	}
	if want := []string{"NZ", "PE"}; !slices.Equal(f.visited, want) {
		t.Fatalf("gps activity visited = %v, want %v", f.visited, want)
	}
	// Idempotent: nothing left to change.
	if run(userID, gps) {
		t.Fatal("second run changed the gps activity again")
	}

	run(userID, translated)
	if f := loadActivityCountryFields(t, ctx, tx, translated); deref(f.startCountry) != "Neuseeland" || deref(f.startCode) != "NZ" {
		t.Fatalf("translated name: start %s/%s, want Neuseeland/NZ", deref(f.startCountry), deref(f.startCode))
	}

	if run(userID, mismatch) {
		t.Fatal("mismatching name: changed = true, want false")
	}
	if f := loadActivityCountryFields(t, ctx, tx, mismatch); deref(f.startCountry) != "Australia" || f.startCode != nil {
		t.Fatalf("mismatching name: start %s/%s, want Australia/<nil>", deref(f.startCountry), deref(f.startCode))
	}

	if run(userID, virtual) {
		t.Fatal("virtual activity: changed = true, want false")
	}

	run(userID, manual)
	if f := loadActivityCountryFields(t, ctx, tx, manual); deref(f.locCountry) != "Enclave E" || f.locCode != nil {
		t.Fatalf("manual location: %s/%s, want Enclave E/<nil>", deref(f.locCountry), deref(f.locCode))
	}
}

func TestListActivityCountryBackfillCandidates(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	cols := probeColumns(t, ctx, tx)
	userID := insertCountryBackfillUser(t, ctx, tx)

	missing := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{
		start: &[2]float64{168, -45}, track: trackAcrossFixtures,
	})
	noLocation := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{})
	virtual := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{
		virtual: true, start: &[2]float64{168, -45},
	})
	codeOnly := insertCountryBackfillActivity(t, ctx, tx, userID, countryBackfillActivity{
		startCountry: strPtr("Schweiz"), startCountryCode: strPtr("CH"),
	})
	ours := map[string]bool{missing: true, noLocation: true, virtual: true, codeOnly: true}

	listOurs := func(force bool) []string {
		t.Helper()
		var got []string
		after := ""
		for {
			batch, err := listActivityCountryBackfillCandidates(ctx, tx, after, 2, force)
			if err != nil {
				t.Fatalf("list candidates: %v", err)
			}
			if len(batch) == 0 {
				break
			}
			for _, c := range batch {
				if ours[c.ID] {
					if c.UserID != userID {
						t.Fatalf("candidate %s has user %s, want %s", c.ID, c.UserID, userID)
					}
					got = append(got, c.ID)
				}
				after = c.ID
			}
		}
		slices.Sort(got)
		return got
	}

	want := []string{missing, codeOnly}
	slices.Sort(want)
	if got := listOurs(false); !slices.Equal(got, want) {
		t.Fatalf("candidates = %v, want %v (missing point code, code without visited list)", got, want)
	}

	// After the backfill both converge and are no longer selected.
	for _, id := range want {
		if _, err := backfillActivityCountries(ctx, tx, cols, userID, id); err != nil {
			t.Fatalf("backfill %s: %v", id, err)
		}
	}
	if got := listOurs(false); len(got) != 0 {
		t.Fatalf("candidates after backfill = %v, want none", got)
	}
	// force selects every activity with a point or track again.
	if got := listOurs(true); !slices.Contains(got, missing) || slices.Contains(got, noLocation) || slices.Contains(got, virtual) {
		t.Fatalf("force candidates = %v, want %s but not %s or %s", got, missing, noLocation, virtual)
	}
}
