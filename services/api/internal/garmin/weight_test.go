package garmin

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
)

func platformWeight(at string, grams float64) garminapi.DateWeight {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		panic(err)
	}
	return garminapi.DateWeight{TimestampGMT: new(float64(t.UnixMilli())), Weight: &grams}
}

func TestWeightOfThePlatform(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	w := platformWeight("2026-06-15T00:00:00Z", 71500)
	w.Bmi, w.BodyFat = new(22.5), new(0.0)
	day, err := Weight("account", w, "2026-06-16T08:00:00", loc)
	if err != nil {
		t.Fatal(err)
	}
	if day.Origin.MeasurementKey != "date:2026-06-15" || day.MeasuredAtUTC.Format(time.RFC3339) != "2026-06-15T16:00:00Z" ||
		day.Origin.ExportState != "2026-06-16T08:00:00" || day.WeightG != 71500 || *day.BMI != 22.5 || day.BodyFatPct != nil || day.SourceType != "garmin" {
		t.Errorf("only the day is known: %+v", day)
	}
	exact, err := Weight("account", platformWeight("2026-06-15T00:00:01Z", 71500), "", loc)
	if err != nil || exact.Origin.MeasurementKey != "instant:2026-06-15T00:00:01Z" || !exact.Origin.LegacyAt.IsZero() {
		t.Errorf("exact time: %+v %v", exact, err)
	}
	if got, err := Weight("account", platformWeight("2026-06-15T00:00:00Z", 0), "", loc); got != nil || err != nil {
		t.Errorf("without a weight: %+v %v", got, err)
	}
	if _, err := Weight("account", garminapi.DateWeight{Weight: new(71500.0)}, "", loc); err == nil {
		t.Error("a weight without a time is accepted")
	}
}

// The same measurements in archives and in the list of the platform stay single
// in every order, and the newer state counts.
func TestWeightOfArchiveAndPlatform(t *testing.T) {
	seed := testdb.Open(t)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	type reading struct {
		from  string // platform, archive, scale or epoch, which is an archive with other notations
		at    string
		grams float64
		state string
		zone  string // of the account from now on
	}
	for name, tc := range map[string]struct {
		in   []reading
		want []string
	}{
		"only the day": {[]reading{
			{"archive", "2026-06-15T00:00:00", 71500, "2026-06-16", ""}, {"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", ""},
		}, []string{"2026-06-15 71500"}},
		"named three times": {[]reading{
			{"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", ""}, {"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", ""},
			{"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", ""}, {"archive", "2026-06-15T00:00:00", 71500, "2026-06-16", ""},
		}, []string{"2026-06-15 71500"}},
		"corrected later": {[]reading{
			{"archive", "2026-06-15T00:00:00", 75100, "2026-06-16", ""}, {"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", ""},
			{"platform", "2026-06-15T00:00:00Z", 75100, "2026-06-16T08:00:00", ""},
		}, []string{"2026-06-15 71500"}},
		"corrected in an archive": {[]reading{
			{"platform", "2026-06-15T00:00:00Z", 75100, "2026-06-17T08:00:00", ""}, {"archive", "2026-06-15T00:00:00", 71500, "2026-06-18", ""},
		}, []string{"2026-06-15 71500"}},
		"zone of the account changed": {[]reading{
			{"archive", "2026-06-15T00:00:00", 71500, "2026-06-16", "Pacific/Kiritimati"}, {"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", "Pacific/Honolulu"},
			{"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-18T08:00:00", "Europe/Berlin"},
		}, []string{"2026-06-15 71500"}},
		"every source and notation": {[]reading{
			{"scale", "2026-06-15T00:00:00", 71500, "2026-06-16", ""}, {"epoch", "2026-06-15T00:00:00", 71500, "2026-06-16", ""},
			{"archive", "2026-06-15T00:00:00", 71500, "2026-06-16", ""}, {"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", ""},
		}, []string{"2026-06-15 71500"}},
		"corrected, in another notation": {[]reading{
			{"epoch", "2026-06-15T00:00:00", 75100, "2026-06-16", ""}, {"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", ""},
			{"scale", "2026-06-15T00:00:00", 75100, "2026-06-16", "Europe/Berlin"},
		}, []string{"2026-06-15 71500"}},
		"exact time and the day": {[]reading{
			{"archive", "2026-06-15T05:30:00", 71200, "2026-06-16", ""}, {"platform", "2026-06-15T05:30:00Z", 71200, "2026-06-17T08:00:00", ""},
			{"platform", "2026-06-15T00:00:00Z", 71500, "2026-06-17T08:00:00", ""}, {"platform", "2026-06-15T18:30:00Z", 71200, "2026-06-17T08:00:00", ""},
		}, []string{"2026-06-15 71200", "2026-06-15 71200", "2026-06-15 71500"}},
	} {
		t.Run(name, func(t *testing.T) {
			reversed := slices.Clone(tc.in)
			slices.Reverse(reversed)
			for _, in := range [][]reading{tc.in, reversed} {
				uid := uuid.NewString()
				if _, err := seed.Exec(t.Context(), `INSERT INTO users(id, username, timezone, registration_source) VALUES($1, $2, 'America/New_York', 'test')`,
					uid, "weight_"+uid); err != nil {
					t.Fatal(err)
				}
				ctx := dbaccount.As(t.Context(), uid)
				zone := "America/New_York"
				for range 2 {
					for _, r := range in {
						if r.zone != "" {
							zone = r.zone
						}
						loc, err := time.LoadLocation(zone)
						if err != nil {
							t.Fatal(err)
						}
						entry, err := Weight(uid, platformWeight(strings.TrimSuffix(r.at, "Z")+"Z", r.grams), r.state, loc)
						if r.from != "platform" {
							raw := garminWeight{TimestampGMT: json.RawMessage(fmt.Sprintf("%q", r.at+".0")), SourceType: "MANUAL"}
							switch r.from {
							case "scale":
								raw.SourceType = "INDEX_SCALE"
							case "epoch":
								raw.TimestampGMT = json.RawMessage(fmt.Sprintf("%.0f", *platformWeight(r.at+"Z", 0).TimestampGMT))
							}
							var m exportMeasurement
							m, err = raw.measurement(loc)
							entry = weightEntry(uid, r.state, m, r.grams, 0, 0)
						}
						if err != nil {
							t.Fatal(err)
						}
						if err := db.UpsertHealthWeightEntry(ctx, entry); err != nil {
							t.Fatal(err)
						}
					}
				}
				var got []string
				if err := seed.QueryRow(t.Context(), `SELECT array_agg(health_local_day(measured_at_utc, metric_meta, source_type, $2) || ' ' || weight_g ORDER BY weight_g)
					FROM health_weight_entries WHERE user_id = $1`, uid, zone).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Errorf("first %s: got %q, want %q", in[0].from, got, tc.want)
				}
			}
		})
	}
}

// Earlier versions stored some of the weights of which only the day is known at
// midnight, under the key of an exact time.
func TestWeightStoredByEarlierVersions(t *testing.T) {
	seed := testdb.Open(t)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	day := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	earlier := exportMeasurement{instant: day, key: instantKey(day)}
	byAccount := func(source string) string {
		return fmt.Sprintf(`UPDATE health_weight_entries SET source_type = '%[1]s', metric_meta = metric_meta || '{"weight_g":{"source":"%[1]s"}}' WHERE user_id = $1`, source)
	}
	const withoutProvenance = `UPDATE health_weight_entries SET metric_meta = NULL WHERE user_id = $1`
	type entry struct {
		at    exportMeasurement
		grams float64
		state string
	}
	for name, tc := range map[string]struct {
		stored []entry
		edit   string // done to the stored rows
		want   []string
	}{
		"older state":              {[]entry{{earlier, 75100, "2026-06-16"}}, "", []string{"12:00 71500 date"}},
		"newer state":              {[]entry{{earlier, 75100, "2026-06-20"}}, "", []string{"12:00 75100 date"}},
		"next to the other key":    {[]entry{{earlier, 75100, "2026-06-20"}, {weightMeasurement(day, newYork), 73300, "2026-06-16"}}, "", []string{"12:00 75100 date"}},
		"other key is newer":       {[]entry{{earlier, 73300, "2026-06-16"}, {weightMeasurement(day, newYork), 75100, "2026-06-20"}}, "", []string{"12:00 75100 date"}},
		"a real time":              {[]entry{{weightMeasurement(day.Add(time.Second), newYork), 71500, "2026-06-16"}}, "", []string{"02:00 71500 instant", "12:00 71500 date"}},
		"confirmed by the account": {[]entry{{earlier, 75100, "2026-06-16"}}, byAccount("manual_override"), []string{"02:00 75100 instant"}},
		"entered by the account":   {[]entry{{earlier, 75100, "2026-06-16"}}, byAccount("manual"), []string{"02:00 75100 instant"}},
		// Stored at noon of an earlier zone of the account.
		"confirmed under the other key": {[]entry{{weightMeasurement(day, newYork), 75100, "2026-06-16"}}, byAccount("manual_override"), []string{"18:00 75100 date"}},
		"confirmed at a real time":      {[]entry{{weightMeasurement(day.Add(time.Second), newYork), 75100, "2026-06-16"}}, byAccount("manual_override"), []string{"02:00 75100 instant", "12:00 71500 date"}},
		"without provenance":            {[]entry{{earlier, 75100, "2026-06-16"}}, withoutProvenance, []string{"12:00 71500 date"}},
		"real time, without provenance": {[]entry{{weightMeasurement(day.Add(time.Second), newYork), 71500, "2026-06-16"}}, withoutProvenance, []string{"02:00 71500", "12:00 71500 date"}},
	} {
		t.Run(name, func(t *testing.T) {
			uid := uuid.NewString()
			if _, err := seed.Exec(t.Context(), `INSERT INTO users(id, username, timezone, registration_source) VALUES($1, $2, 'Europe/Berlin', 'test')`, uid, "weight_"+uid); err != nil {
				t.Fatal(err)
			}
			ctx := dbaccount.As(t.Context(), uid)
			for _, e := range tc.stored {
				if err := db.UpsertHealthWeightEntry(ctx, weightEntry(uid, e.state, exportMeasurement{instant: e.at.instant, key: e.at.key}, e.grams, 0, 0)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.edit != "" {
				if _, err := seed.Exec(t.Context(), tc.edit, uid); err != nil {
					t.Fatal(err)
				}
			}
			berlin, err := time.LoadLocation("Europe/Berlin")
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				w, err := Weight(uid, platformWeight("2026-06-15T00:00:00Z", 71500), "2026-06-17T08:00:00", berlin)
				if err != nil {
					t.Fatal(err)
				}
				// Nothing is stored next to what the account says.
				if err := db.UpsertHealthWeightEntry(ctx, w); err != nil && (!errors.Is(err, database.ErrHealthConflict) || len(tc.want) != 1) {
					t.Fatal(err)
				}
			}
			var got []string
			if err := seed.QueryRow(t.Context(), `SELECT array_agg(to_char(measured_at_utc AT TIME ZONE 'Europe/Berlin', 'HH24:MI') || ' ' || weight_g || COALESCE(' ' || split_part(metric_meta->>'key', ':', 1), '') ORDER BY measured_at_utc)
				FROM health_weight_entries WHERE user_id = $1`, uid).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
