package tools

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// No test of this package reaches the weather service, also not by accident.
func init() {
	fetchWeatherHourFn = func(context.Context, enrichment.WeatherLookup, time.Time, time.Time) (*model.WeatherReading, time.Time, error) {
		return nil, time.Time{}, errors.New("tests must not look up weather")
	}
}

var weatherTestStart = time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)

type weatherTestReading struct {
	at        any // offset from the start in seconds, nil for no time
	kind      string
	lat, lng  any
	temp      any
	condition any
}

type weatherFixture struct {
	setup *pgxpool.Pool
	db    *database.DB
	user  string
}

// newWeatherFixture seeds through the setup pool and runs the tool through
// connections that check the account and the role.
func newWeatherFixture(t *testing.T) weatherFixture {
	t.Helper()
	f := weatherFixture{setup: testdb.Open(t), db: singleToolDB(t), user: uuid.NewString()}
	insertWeatherToolUser(t, f.setup, f.user)
	return f
}

func (f weatherFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.setup.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// activity adds one hour from weatherTestStart. points are second, latitude,
// longitude and altitude.
func (f weatherFixture) activity(t *testing.T, points [][4]any, readings ...weatherTestReading) string {
	t.Helper()
	id := uuid.NewString()
	f.exec(t, `INSERT INTO activities (id, user_id, title, sport_type, started_at, ended_at, file_hash, has_gps)
		VALUES ($1, $2, 'Synthetic ride', 'cycling', $3, $4, $5, $6)`,
		id, f.user, weatherTestStart, weatherTestStart.Add(time.Hour), uuid.NewString(), len(points) > 0)
	for _, p := range points {
		f.exec(t, `INSERT INTO activity_streams (activity_id, time, lat, lng, altitude_m) VALUES ($1, $2, $3, $4, $5)`,
			id, weatherTestStart.Add(time.Duration(p[0].(int))*time.Second), p[1], p[2], p[3])
	}
	for _, r := range readings {
		var at any
		if seconds, ok := r.at.(int); ok {
			at = weatherTestStart.Add(time.Duration(seconds) * time.Second)
		}
		f.exec(t, `INSERT INTO activity_weather (activity_id, reading_type, recorded_at, lat, lng, temp_c, condition)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, r.kind, at, r.lat, r.lng, r.temp, r.condition)
	}
	return id
}

func (f weatherFixture) read(t *testing.T, user, args string) (map[string]any, agent.ToolRuntimeResult, error) {
	t.Helper()
	reg := NewRegistry()
	registerWorking(reg, QueryWeatherAtPointTimeTool())
	outcome, err := NewGateway(reg, &Deps{DB: f.db, Access: grantedAccess()}).Read(t.Context(), ReadRequest{
		Access: agent.Assistant(),
		UserID: user, ToolName: weatherToolName, Args: json.RawMessage(args),
	})
	if err != nil {
		return nil, outcome.Result, err
	}
	return outcome.Result.Result.(map[string]any), outcome.Result, nil
}

func weatherTemps(result map[string]any) []float64 {
	temps := []float64{}
	for _, item := range result["weather"].([]any) {
		temps = append(temps, item.(map[string]any)["temp_c"].(float64))
	}
	return temps
}

func equalTemps(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// weatherSend is one lookup that would have left the installation.
type weatherSend struct {
	Lookup       enrichment.WeatherLookup
	At, NotAfter time.Time
}

func countWeatherFetches(t *testing.T) *[]weatherSend {
	t.Helper()
	sent := &[]weatherSend{}
	replaceWeatherFetch(t, func(_ context.Context, lookup enrichment.WeatherLookup, at, notAfter time.Time) (*model.WeatherReading, time.Time, error) {
		*sent = append(*sent, weatherSend{lookup, at, notAfter})
		return &model.WeatherReading{TempC: new(21.5)}, at.Truncate(time.Hour), nil
	})
	return sent
}

func replaceWeatherFetch(t *testing.T, fetch func(context.Context, enrichment.WeatherLookup, time.Time, time.Time) (*model.WeatherReading, time.Time, error)) {
	t.Helper()
	original := fetchWeatherHourFn
	t.Cleanup(func() { fetchWeatherHourFn = original })
	fetchWeatherHourFn = fetch
}

func allowLiveWeather(t *testing.T) {
	t.Helper()
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "allowed")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED", "true")
}

func TestStoredWeatherAtOneMoment(t *testing.T) {
	f := newWeatherFixture(t)
	const place = 47.1
	points := [][4]any{{10, place, 11.2, 650}, {30, 47.2, 11.2, 660}, {3600, 47.3, 11.2, nil}}
	for _, tc := range []struct {
		name, at string
		readings []weatherTestReading
		temps    []float64
		detail   string
	}{
		{"closest in time", `"offset_s":1200`, []weatherTestReading{{0, "start", place, 11.2, 1, nil}, {1500, "summit", nil, nil, 2, nil}}, []float64{2}, "ok"},
		{"then closest to the point", `"offset_s":20`, []weatherTestReading{{0, "a", nil, nil, 1, nil}, {0, "b", 47.4, 11.2, 2, nil}, {40, "c", place, 11.2, 3, nil}}, []float64{3}, "ok"},
		{"then the earlier one", `"offset_s":20`, []weatherTestReading{{40, "a", place, 11.2, 1, nil}, {0, "b", place, 11.2, 2, nil}}, []float64{2}, "ok"},
		{"then by type", `"offset_s":20`, []weatherTestReading{{40, "b", nil, nil, 1, nil}, {40, "a", nil, nil, 2, nil}}, []float64{2}, "ok"},
		{"at the start", `"offset_s":0`, []weatherTestReading{{0, "start", nil, nil, 0, nil}}, []float64{0}, "ok"},
		{"at the end", `"at_time":"2026-05-12T11:00:00+02:00"`, []weatherTestReading{{3600, "single", nil, nil, 4, nil}}, []float64{4}, "ok"},
		{"a row without values is no answer", `"offset_s":20`, []weatherTestReading{{20, "single", place, 11.2, nil, " "}, {900, "x", nil, nil, 5, nil}}, []float64{5}, "ok"},
		{"neither is one that is not a number", `"offset_s":20`, []weatherTestReading{{20, "single", place, 11.2, math.NaN(), nil}}, []float64{}, "no_weather_for_time"},
		{"nor one without a time", `"offset_s":20`, []weatherTestReading{{nil, "single", place, 11.2, 7, nil}}, []float64{}, "no_weather_for_time"},
		{"nor one outside the activity", `"offset_s":20`, []weatherTestReading{{-60, "single", place, 11.2, 7, nil}}, []float64{}, "no_weather_for_time"},
		{"nothing stored", `"offset_s":20`, nil, []float64{}, "no_stored_weather"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := f.activity(t, points, tc.readings...)
			result, status, err := f.read(t, f.user, `{"activity_id":"`+id+`",`+tc.at+`}`)
			if err != nil {
				t.Fatal(err)
			}
			if temps := weatherTemps(result); !equalTemps(temps, tc.temps) || result["detail_status"] != tc.detail {
				t.Fatalf("temperatures %v with %v, want %v with %s", temps, result["detail_status"], tc.temps, tc.detail)
			}
			if status.Outcome != agent.OutcomeSucceeded || (len(tc.temps) == 0) != (result["status"] == "not_found") {
				t.Errorf("status = %v, outcome = %s", result["status"], status.Outcome)
			}
		})
	}

	// The times stay apart: the requested one, the point's and the record's.
	id := f.activity(t, points, weatherTestReading{0, "start", place, 11.2, 1, nil})
	result, _, err := f.read(t, f.user, `{"activity_id":"`+id+`","offset_s":20}`)
	if err != nil {
		t.Fatal(err)
	}
	row := result["weather"].([]any)[0].(map[string]any)
	point := result["track_point"].(map[string]any)
	if result["target_time"] != "2026-05-12T08:00:20Z" || point["time"] != "2026-05-12T08:00:10Z" || point["seconds_from_target"] != 10.0 || point["lat"] != place ||
		row["record_time"] != "2026-05-12T08:00:00Z" || row["seconds_from_target"] != 20.0 || row["source"] != weatherKindStored || row["distance_from_point_m"] != 0.0 {
		t.Errorf("result = %v", result)
	}
	if limits := result["rate_limit"].(map[string]any); limits["consumed"] != false {
		t.Errorf("a stored value used the external quota: %v", limits)
	}
}

func TestStoredWeatherList(t *testing.T) {
	f := newWeatherFixture(t)
	id := f.activity(t, [][4]any{{600, 47.1, 11.2, 650}},
		weatherTestReading{1800, "midpoint", nil, nil, 3, nil}, weatherTestReading{0, "start", nil, nil, 1, nil}, weatherTestReading{1800, "a", nil, nil, 2, nil},
		weatherTestReading{nil, "single", 47.1, 11.2, 9, nil}, weatherTestReading{3601, "single", nil, nil, 8, nil}, weatherTestReading{60, "single", nil, nil, nil, nil})
	result, _, err := f.read(t, f.user, `{"activity_id":"`+id+`"}`)
	if err != nil || !equalTemps(weatherTemps(result), []float64{1, 2, 3}) || result["undated_count"] != 1.0 || result["total"] != 3.0 {
		t.Fatalf("list = %v, %v", result, err)
	}
	if result["track_point"] != nil || result["target_time"] != nil || result["activity_end"] != nil {
		t.Errorf("a list has no single point or time: %v", result)
	}
	result, _, err = f.read(t, f.user, `{"activity_id":"`+id+`","limit":2}`)
	if err != nil || !equalTemps(weatherTemps(result), []float64{1, 2}) || result["count"] != 2.0 || result["total"] != 3.0 {
		t.Fatalf("limited list = %v, %v", result, err)
	}

	unusable := f.activity(t, nil, weatherTestReading{nil, "single", nil, nil, 9, nil}, weatherTestReading{3601, "single", nil, nil, 8, nil})
	result, _, err = f.read(t, f.user, `{"activity_id":"`+unusable+`"}`)
	if err != nil || result["status"] != "not_found" || result["detail_status"] != "no_usable_stored_weather" || result["undated_count"] != 1.0 {
		t.Errorf("list without a usable row = %v, %v", result, err)
	}

	// Cut to the last half hour, the activity shows nothing from before.
	f.exec(t, `UPDATE activities SET started_at = started_at + interval '30 minutes' WHERE id = $1`, id)
	result, _, err = f.read(t, f.user, `{"activity_id":"`+id+`"}`)
	if err != nil || !equalTemps(weatherTemps(result), []float64{2, 3}) {
		t.Errorf("shown part = %v, %v", result, err)
	}
	for _, at := range []string{`"at_time":"2026-05-12T08:29:59Z"`, `"at_time":"2026-05-12T09:00:01Z"`, `"offset_s":1801`} {
		_, _, err := f.read(t, f.user, `{"activity_id":"`+id+`",`+at+`,"mode":"fetch_only"}`)
		if _, ok := errors.AsType[agent.ToolInputError](err); !ok {
			t.Errorf("%s outside the activity: %v, want an input error", at, err)
		}
	}

	// Without an end the track ends the activity, without a track nothing does.
	f.exec(t, `UPDATE activities SET ended_at = NULL WHERE id = $1`, id)
	result, _, err = f.read(t, f.user, `{"activity_id":"`+id+`"}`)
	if err != nil || result["activity_end"] != "unknown" || !equalTemps(weatherTemps(result), []float64{2, 3, 8}) {
		t.Errorf("open end = %v, %v", result, err)
	}
	result, _, err = f.read(t, f.user, `{"activity_id":"`+id+`","offset_s":0}`)
	if err != nil || result["detail_status"] != "activity_end_unknown" || len(result["weather"].([]any)) != 0 {
		t.Errorf("one moment with an open end = %v, %v", result, err)
	}
	f.exec(t, `INSERT INTO activity_streams (activity_id, time) VALUES ($1, $2)`, id, weatherTestStart.Add(40*time.Minute))
	result, _, err = f.read(t, f.user, `{"activity_id":"`+id+`"}`)
	if err != nil || result["activity_end"] != nil || !equalTemps(weatherTemps(result), []float64{2, 3}) {
		t.Errorf("end of the track = %v, %v", result, err)
	}
	if _, _, err = f.read(t, f.user, `{"activity_id":"`+id+`","offset_s":601}`); err == nil {
		t.Error("a moment after the end of the track was accepted")
	}
}

// The activity of another account looks like one that does not exist, and
// neither turns into a lookup.
func TestWeatherOfAnotherAccount(t *testing.T) {
	allowLiveWeather(t)
	sent := countWeatherFetches(t)
	f := newWeatherFixture(t)
	id := f.activity(t, [][4]any{{600, 47.1, 11.2, 650}}, weatherTestReading{600, "single", 47.1, 11.2, 5, nil})
	other := uuid.NewString()
	insertWeatherToolUser(t, f.setup, other)
	for _, extra := range []string{``, `,"offset_s":600`, `,"offset_s":600,"mode":"stored_then_fetch"`, `,"offset_s":600,"mode":"fetch_only"`, `,"at_time":"2020-01-01T00:00:00Z","mode":"fetch_only"`} {
		foreign, _, err := f.read(t, other, `{"activity_id":"`+id+`"`+extra+`}`)
		if err != nil {
			t.Fatal(err)
		}
		missing, _, err := f.read(t, other, `{"activity_id":"`+uuid.NewString()+`"`+extra+`}`)
		if err != nil {
			t.Fatal(err)
		}
		delete(foreign, "tool_rate_limit")
		delete(missing, "tool_rate_limit")
		a, _ := json.Marshal(foreign)
		b, _ := json.Marshal(missing)
		if string(a) != string(b) || foreign["detail_status"] != "activity_not_found" {
			t.Errorf("%s: %s, for an unknown activity %s", extra, a, b)
		}
	}
	if len(*sent) != 0 {
		t.Errorf("lookups = %v", *sent)
	}
}

// Each mode asks the service exactly when it may.
func TestWeatherModesAndTrackPoint(t *testing.T) {
	allowLiveWeather(t)
	f := newWeatherFixture(t)
	track := [][4]any{{10, 47.1, 11.2, 650.4}, {30, 47.2, 11.3, 700}}
	stored := weatherTestReading{0, "start", nil, nil, 1, nil}
	for _, tc := range []struct {
		name, args string
		points     [][4]any
		readings   []weatherTestReading
		detail     string
		sent       int
	}{
		{"stored only", `"offset_s":20`, track, nil, "no_stored_weather", 0},
		{"mixed with a stored value", `"offset_s":20,"mode":"stored_then_fetch"`, track, []weatherTestReading{stored}, "ok", 0},
		{"mixed with an unusable row", `"offset_s":20,"mode":"stored_then_fetch"`, track, []weatherTestReading{{0, "start", nil, nil, nil, nil}}, "no_weather_for_time", 0},
		{"mixed with nothing stored", `"offset_s":20,"mode":"stored_then_fetch"`, track, nil, "ok", 1},
		{"old name of mixed", `"offset_s":20,"stored_only":false`, track, nil, "ok", 1},
		{"fetch only ignores stored values", `"offset_s":20,"mode":"fetch_only"`, track, []weatherTestReading{stored}, "ok", 1},
		{"no positions", `"offset_s":20,"mode":"fetch_only"`, nil, nil, "no_point_for_time", 0},
		{"no complete position", `"offset_s":20,"mode":"fetch_only"`, [][4]any{{10, 47.1, nil, 1}, {20, 95.0, 11.2, 1}, {30, nil, 11.2, 1}}, nil, "no_point_for_time", 0},
		{"two positions at one time", `"offset_s":20,"mode":"fetch_only"`, [][4]any{{10, 47.1, 11.2, 650}, {10, 47.1, 11.4, 650}}, nil, "ambiguous_point", 0},
		{"two altitudes at one time", `"offset_s":20,"mode":"fetch_only"`, [][4]any{{10, 47.1, 11.2, 650}, {10, 47.1, 11.2, 651}}, nil, "ambiguous_point", 0},
		{"one altitude is known", `"offset_s":20,"mode":"fetch_only"`, [][4]any{{10, 47.1, 11.2, nil}, {10, 47.1, 11.2, 650.4}, {30, 47.5, 11.2, 1}, {30, 47.6, 11.2, 1}}, nil, "ok", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := countWeatherFetches(t)
			id := f.activity(t, tc.points, tc.readings...)
			result, status, err := f.read(t, f.user, `{"activity_id":"`+id+`",`+tc.args+`}`)
			if err != nil || result["detail_status"] != tc.detail || len(*sent) != tc.sent || status.Outcome != agent.OutcomeSucceeded {
				t.Fatalf("result = %v, %v with %d lookups; want %s with %d", result, err, len(*sent), tc.detail, tc.sent)
			}
			if tc.sent == 0 {
				return
			}
			// The place of the earlier of two equally close points, at the
			// requested time.
			got := (*sent)[0]
			if got.Lookup.Lat != "47.1000" || got.Lookup.Lng != "11.2000" || got.Lookup.Elevation != "650" || got.Lookup.Date != "2026-05-12" || !got.At.Equal(weatherTestStart.Add(20*time.Second)) {
				t.Errorf("lookup = %+v", got)
			}
		})
	}

	// A cut activity uses a point it still shows, not a closer one before it.
	sent := countWeatherFetches(t)
	id := f.activity(t, [][4]any{{1790, 47.1, 11.2, 1}, {2400, 47.2, 11.3, 1}})
	f.exec(t, `UPDATE activities SET started_at = started_at + interval '30 minutes' WHERE id = $1`, id)
	if _, _, err := f.read(t, f.user, `{"activity_id":"`+id+`","offset_s":0,"mode":"fetch_only"}`); err != nil || len(*sent) != 1 || (*sent)[0].Lookup.Lat != "47.2000" {
		t.Errorf("point of the cut activity: %+v, %v", *sent, err)
	}
	f.exec(t, `UPDATE activities SET has_gps = false WHERE id = $1`, id)
	if result, _, err := f.read(t, f.user, `{"activity_id":"`+id+`","offset_s":0,"mode":"fetch_only"}`); err != nil || result["detail_status"] != "no_point_for_time" {
		t.Errorf("without a shown position: %v, %v", result, err)
	}
}

func TestWeatherPlaceNeedsOpenPolicy(t *testing.T) {
	for _, tc := range []struct{ policy, provider, detail string }{
		{"", "", "live_weather_disabled"}, {"blocked", "true", "skipped_by_privacy_policy"},
		{"allowed", "", "live_weather_unconfigured"}, {"manual_confirm", "", "live_weather_unconfigured"},
	} {
		t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", tc.policy)
		t.Setenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED", tc.provider)
		got, err := QueryWeatherAtPointTimeTool().ExecuteRead(t.Context(), nil, "user", json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`))
		if err != nil {
			t.Fatal(err)
		}
		m := requireWeatherToolMap(t, got)
		if m["status"] != "unavailable" || m["detail_status"] != tc.detail || m["query_kind"] != weatherKindDated || m["rate_limit"].(map[string]any)["status"] != "not_consumed" {
			t.Errorf("%s: %v", tc.policy, m)
		}
	}
	_, err := QueryWeatherAtPointTimeTool().ExecuteRead(t.Context(), nil, "user", json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"9999-01-01T00:00:00Z"}`))
	if _, ok := errors.AsType[agent.ToolInputError](err); !ok {
		t.Errorf("a time in the future: %v, want an input error", err)
	}
}

func TestLiveWeatherQuotaIsTakenOnce(t *testing.T) {
	cfg := liveWeatherConfig{Policy: "allowed", ProviderEnabled: true, LimitPerHour: 1}
	// The process-wide limiter refuses hours before the latest hour it has
	// seen, so use the current time rather than a fixed past date.
	now := time.Now().UTC()
	userID := uuid.NewString()
	first := consumeLiveWeatherQuota(context.Background(), nil, userID, cfg, now)
	if first["status"] != "available" || first["consumed"] != true || first["remaining"] != 0 {
		t.Fatalf("first quota = %#v, want consumed available with remaining 0", first)
	}
	second := consumeLiveWeatherQuota(context.Background(), nil, userID, cfg, now)
	if second["status"] != "rate_limited" || second["consumed"] != false || second["blocking_reason"] != "rate_limited" {
		t.Fatalf("second quota = %#v, want rate_limited without consumption", second)
	}
}
