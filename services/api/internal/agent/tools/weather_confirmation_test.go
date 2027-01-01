package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// weatherService stands in for the external service on this machine. The
// temperature is the hour of the day; the wind is missing.
type weatherService struct {
	sent   []url.Values
	models []string
	status int
	hours  []string
}

func startWeatherService(t *testing.T) *weatherService {
	t.Helper()
	s := &weatherService{status: http.StatusOK}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		s.sent = append(s.sent, query)
		w.WriteHeader(s.status)
		hours := s.hours
		if hours == nil {
			for hour := range 24 {
				hours = append(hours, fmt.Sprintf("%02d", hour))
			}
		}
		var times, temps []string
		for _, hour := range hours {
			times = append(times, `"`+query.Get("start_date")+`T`+hour+`:00"`)
			temps = append(temps, strings.TrimPrefix(hour, "0"))
		}
		fmt.Fprintf(w, `{"hourly":{"time":[%s],"temperature_2m":[%s]}}`, strings.Join(times, ","), strings.ReplaceAll(strings.Join(temps, ","), ",,", ",0,"))
	}))
	t.Cleanup(server.Close)
	replaceWeatherFetch(t, func(ctx context.Context, lookup enrichment.WeatherLookup, at, notAfter time.Time) (*model.WeatherReading, time.Time, error) {
		s.models = append(s.models, lookup.Model)
		lookup.Endpoint = server.URL
		return enrichment.FetchWeatherHour(ctx, lookup, at, notAfter)
	})
	return s
}

func setWeatherClock(t *testing.T, now time.Time) {
	t.Helper()
	original := weatherNow
	t.Cleanup(func() { weatherNow = original })
	weatherNow = func() time.Time { return now }
}

func confirmLiveWeather(t *testing.T, limit string) {
	t.Helper()
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "manual_confirm")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED", "true")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_LIMIT_PER_HOUR", limit)
}

// used returns how often the account used a quota.
func (f weatherFixture) used(t *testing.T, key string) int {
	t.Helper()
	var used int
	if err := f.setup.QueryRow(t.Context(), `SELECT COALESCE(SUM(count), 0) FROM agent_rate_limits WHERE user_id = $1 AND bucket_key LIKE $2`, f.user, "%"+key+"%").Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}

func (f weatherFixture) ask(t *testing.T, access agent.AccessLoader, args string) *ReadQuestion {
	t.Helper()
	reg := NewRegistry()
	registerWorking(reg, QueryWeatherAtPointTimeTool())
	outcome, err := NewGateway(reg, &Deps{DB: f.db, Access: access}).Read(t.Context(), ReadRequest{
		Access: agent.Assistant(),
		UserID: f.user, ToolName: weatherToolName, Args: json.RawMessage(args), CanAsk: true,
	})
	if err != nil || outcome.Question == nil {
		t.Fatalf("no question: %+v, %v", outcome.Result, err)
	}
	return outcome.Question
}

func approveWeather(t *testing.T, question *ReadQuestion) (map[string]any, string) {
	t.Helper()
	outcome, err := question.Approve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return outcome.Result.Result.(map[string]any), outcome.Result.Outcome
}

// The answer to the question covers what was shown and nothing else. What
// changed in the meantime ends it before anything is sent.
func TestWeatherAfterConfirmation(t *testing.T) {
	track := [][4]any{{1200, 47.123456, 11.2, 650.4}, {1800, 47.3, 11.3, 700}}
	at := `"offset_s":1200`
	now := weatherTestStart.Add(48 * time.Hour)
	for _, tc := range []struct {
		name, args string
		// change runs while the question is open.
		change          func(t *testing.T, f weatherFixture, id string)
		detail, outcome string
		sent            int
	}{
		{"nothing changed", at + `,"mode":"fetch_only"`, nil, "ok", agent.OutcomeSucceeded, 1},
		{"mixed mode, still nothing stored", at + `,"mode":"stored_then_fetch"`, nil, "ok", agent.OutcomeSucceeded, 1},
		{"position changed below the sent digits", at + `,"mode":"fetch_only"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `UPDATE activity_streams SET lat = lat + 0.00001 WHERE activity_id = $1`, id)
		}, "ok", agent.OutcomeSucceeded, 1},
		{"position changed", at + `,"mode":"fetch_only"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `UPDATE activity_streams SET lat = lat + 0.01 WHERE activity_id = $1`, id)
		}, "confirmation_outdated", agent.OutcomeBlocked, 0},
		{"altitude changed", at + `,"mode":"fetch_only"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `UPDATE activity_streams SET altitude_m = altitude_m + 10 WHERE activity_id = $1`, id)
		}, "confirmation_outdated", agent.OutcomeBlocked, 0},
		{"start moved, same point, other moment", at + `,"mode":"fetch_only"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `UPDATE activities SET started_at = started_at + interval '10 seconds' WHERE id = $1`, id)
		}, "confirmation_outdated", agent.OutcomeBlocked, 0},
		{"start moved, same absolute moment", `"at_time":"2026-05-12T08:20:00Z","mode":"fetch_only"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `UPDATE activities SET started_at = started_at + interval '10 seconds' WHERE id = $1`, id)
		}, "ok", agent.OutcomeSucceeded, 1},
		{"source changed with the age", at + `,"mode":"fetch_only"`, func(t *testing.T, _ weatherFixture, _ string) {
			setWeatherClock(t, weatherTestStart.Add(121*24*time.Hour))
		}, "confirmation_outdated", agent.OutcomeBlocked, 0},
		{"deleted", at + `,"mode":"fetch_only"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `DELETE FROM activities WHERE id = $1`, id)
		}, "activity_not_found", agent.OutcomeSucceeded, 0},
		{"stored value arrived, all else changed", at + `,"mode":"stored_then_fetch"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `INSERT INTO activity_weather (activity_id, reading_type, recorded_at, temp_c) VALUES ($1, 'single', $2, 3)`, id, weatherTestStart)
			f.exec(t, `UPDATE activity_streams SET lat = lat + 1 WHERE activity_id = $1`, id)
			f.exec(t, `UPDATE agent_rate_limits SET count = 1000 WHERE user_id = $1 AND bucket_key LIKE '%weather:live%'`, f.user)
			t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "blocked")
		}, "ok", agent.OutcomeSucceeded, 0},
		{"unusable stored row arrived", at + `,"mode":"stored_then_fetch"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `INSERT INTO activity_weather (activity_id, reading_type) VALUES ($1, 'single')`, id)
		}, "no_weather_for_time", agent.OutcomeSucceeded, 0},
		{"stored value does not matter for fetch_only", at + `,"mode":"fetch_only"`, func(t *testing.T, f weatherFixture, id string) {
			f.exec(t, `INSERT INTO activity_weather (activity_id, reading_type, recorded_at, temp_c) VALUES ($1, 'single', $2, 3)`, id, weatherTestStart)
		}, "ok", agent.OutcomeSucceeded, 1},
		{"policy closed", at + `,"mode":"fetch_only"`, func(t *testing.T, _ weatherFixture, _ string) {
			t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "blocked")
		}, "skipped_by_privacy_policy", agent.OutcomeBlocked, 0},
		{"quota used up", at + `,"mode":"fetch_only"`, func(t *testing.T, f weatherFixture, id string) {
			if result, _ := approveWeather(t, f.ask(t, grantedAccess(), `{"activity_id":"`+id+`","offset_s":1200,"mode":"fetch_only"}`)); result["status"] != "ok" {
				t.Fatalf("other lookup = %v", result)
			}
		}, "rate_limited", agent.OutcomeBlocked, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			confirmLiveWeather(t, "1")
			setWeatherClock(t, now)
			service := startWeatherService(t)
			f := newWeatherFixture(t)
			id := f.activity(t, track)
			question := f.ask(t, grantedAccess(), `{"activity_id":"`+id+`",`+tc.args+`}`)
			if len(service.sent) != 0 || f.used(t, "weather:live") != 0 {
				t.Fatal("asking already used the service or its quota")
			}
			toolUses := 1
			if tc.change != nil {
				tc.change(t, f, id)
			}
			if tc.name == "quota used up" {
				toolUses = 2
			}
			result, outcome := approveWeather(t, question)
			if result["detail_status"] != tc.detail || outcome != tc.outcome || len(service.sent) != tc.sent {
				t.Fatalf("%v, %s with %d lookups; want %s, %s with %d", result, outcome, len(service.sent), tc.detail, tc.outcome, tc.sent)
			}
			if used := f.used(t, "weather:live"); used != tc.sent {
				t.Errorf("external quota used %d times for %d lookups", used, tc.sent)
			}
			if used := f.used(t, weatherToolName); used != toolUses {
				t.Errorf("tool quota used %d times, want %d", used, toolUses)
			}
			if _, err := question.Approve(t.Context()); !errors.Is(err, errReadQuestionAnswered) {
				t.Errorf("second answer: %v", err)
			}
			if tc.detail != "ok" {
				if rows := result["weather"].([]any); len(rows) != 0 {
					t.Errorf("weather without a hit: %v", rows)
				}
				return
			}
			row := result["weather"].([]any)[0].(map[string]any)
			if tc.sent == 0 {
				if row["source"] != weatherKindStored || row["temp_c"] != 3.0 {
					t.Errorf("stored value = %v", row)
				}
				return
			}
			if row["source"] != weatherSourceExternal || row["model_hour"] != "2026-05-12T08:00:00Z" || row["temp_c"] != 8.0 || row["seconds_from_target"] != 1200.0 || row["record_time"] != nil || row["wind_speed_ms"] != nil {
				t.Errorf("external value = %v", row)
			}
			sent := service.sent[0]
			if sent.Get("latitude") != fmt.Sprintf("%.4f", question.Preview["lat"]) || sent.Get("longitude") != "11.2000" || sent.Get("elevation") != "650" ||
				sent.Get("start_date") != "2026-05-12" || sent.Get("end_date") != "2026-05-12" || service.models[0] != question.Preview["model"] || strings.Contains(sent.Encode(), id) {
				t.Errorf("sent %v after showing %v", sent, question.Preview)
			}
		})
	}
}

func TestWeatherConfirmationShowsWhatIsSent(t *testing.T) {
	confirmLiveWeather(t, "10")
	now := time.Date(2031, 2, 2, 14, 45, 0, 0, time.UTC)
	setWeatherClock(t, now)
	service := startWeatherService(t)
	f := newWeatherFixture(t)

	// Now keeps the time of the call, and no hour after it counts.
	question := f.ask(t, grantedAccess(), `{"lat":0,"lng":0,"query_kind":"current_place","mode":"fetch_only"}`)
	want := map[string]any{
		"kind": "external_read", "purpose": liveWeatherPurpose, "provider": liveWeatherProvider, "model": "ecmwf_ifs_hres",
		"lat": 0.0, "lng": 0.0, "time": "2031-02-02T14:45:00Z", "query_kind": weatherKindCurrent,
	}
	if got, expected := fmt.Sprint(question.Preview), fmt.Sprint(want); got != expected || !strings.Contains(question.Summary, "current") {
		t.Errorf("%s with %s, want %s", question.Summary, got, expected)
	}
	setWeatherClock(t, now.Add(10*time.Hour))
	result, _ := approveWeather(t, question)
	if row := result["weather"].([]any)[0].(map[string]any); row["model_hour"] != "2031-02-02T14:00:00Z" || result["target_time"] != "2031-02-02T14:45:00Z" || service.sent[0].Get("start_date") != "2031-02-02" || service.sent[0].Has("elevation") {
		t.Errorf("result = %v after sending %v", result, service.sent[0])
	}
	setWeatherClock(t, now)

	// A local time shortly after midnight is the day before in UTC.
	question = f.ask(t, grantedAccess(), `{"lat":47.123456,"lng":11.2,"at_time":"2031-02-02T00:01:00+02:00","mode":"fetch_only"}`)
	if question.Preview["time"] != "2031-02-01T22:01:00Z" || question.Preview["lat"] != 47.1235 || !strings.Contains(question.Summary, "past") {
		t.Errorf("%s with %v", question.Summary, question.Preview)
	}
	result, _ = approveWeather(t, question)
	if row := result["weather"].([]any)[0].(map[string]any); row["model_hour"] != "2031-02-01T22:00:00Z" || row["lat"] != 47.1235 || service.sent[1].Get("start_date") != "2031-02-01" {
		t.Errorf("result = %v after sending %v", result, service.sent[1])
	}

	// A failed attempt used the quota once and is not repeated.
	for _, broken := range []*weatherService{{status: http.StatusInternalServerError}, {status: http.StatusOK, hours: []string{"02", "20"}}} {
		used, sends := f.used(t, "weather:live"), len(service.sent)
		service.status, service.hours = broken.status, broken.hours
		result, outcome := approveWeather(t, f.ask(t, grantedAccess(), `{"lat":47.1,"lng":11.2,"at_time":"2031-02-01T10:20:00Z","mode":"fetch_only"}`))
		if result["detail_status"] != "live_weather_unreachable" || outcome != agent.OutcomeFailed || len(service.sent) != sends+1 || f.used(t, "weather:live") != used+1 {
			t.Errorf("broken service: %v, %s, %d lookups", result, outcome, len(service.sent)-sends)
		}
	}
}

func TestWeatherConfirmationRefused(t *testing.T) {
	confirmLiveWeather(t, "10")
	service := startWeatherService(t)
	f := newWeatherFixture(t)
	args := `{"lat":47.1,"lng":11.2,"at_time":"2026-05-12T08:20:00Z","mode":"fetch_only"}`

	access := &changingAccess{settings: defaultSettings()}
	question := f.ask(t, access.load, args)
	access.revoke(agent.ScopeActivities)
	if _, err := question.Approve(t.Context()); err == nil {
		t.Error("the lookup ran without the right to activities")
	}
	for reason, outcome := range map[string]string{agent.ConfirmSourceTimeout: agent.OutcomeFailed, agent.ConfirmSourceCancelled: agent.OutcomeFailed, "user": agent.OutcomeDeclined} {
		if result, err := f.ask(t, grantedAccess(), args).Decline(reason); err != nil || result.Outcome != outcome {
			t.Errorf("%s: %s, %v", reason, result.Outcome, err)
		}
	}
	// Consent that names no lookup releases none.
	ctx := withExternalReadApproval(t.Context(), weatherToolName, liveWeatherPurpose, nil)
	got, err := QueryWeatherAtPointTimeTool().ExecuteRead(ctx, nil, f.user, json.RawMessage(args))
	if err != nil || requireWeatherToolMap(t, got)["detail_status"] != "confirmation_outdated" {
		t.Errorf("consent without a plan: %v, %v", got, err)
	}
	if len(service.sent) != 0 || f.used(t, "weather:live") != 0 {
		t.Errorf("%d lookups, quota used %d times", len(service.sent), f.used(t, "weather:live"))
	}
}
