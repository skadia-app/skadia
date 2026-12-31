package garminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const (
	testKey   = "synthetic-key-1"
	testToken = "synthetic.token.1"
)

// open starts a session with a server that issues testToken and answers all
// other requests with handle.
func open(t *testing.T, handle http.HandlerFunc) *Session {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/personalapitoken-service/personal-api/personal-api-key/token" {
			if got := r.Header.Get("Authorization"); got != "Bearer "+testToken || r.Method != http.MethodGet {
				t.Errorf("%s %s with %q", r.Method, r.URL.Path, got)
			}
			handle(w, r)
			return
		}
		if body, _ := io.ReadAll(r.Body); r.Method != http.MethodPost || r.Header.Get("Authorization") != "ApiKey "+testKey || len(body) > 0 {
			t.Errorf("exchange: %s with %q and %d bytes", r.Method, r.Header.Get("Authorization"), len(body))
		}
		_, _ = io.WriteString(w, testToken+"\n")
	}))
	t.Cleanup(server.Close)
	s, err := newClient(server.URL, server.Client().Transport).Open(t.Context(), " "+testKey+"\n")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func answering(answer string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) }
}

// operation is one request of the API for the days 2026-03-01 to 2026-03-07.
type operation struct {
	name, path, query string
	list              bool
	run               func(context.Context, *Session) (any, error)
}

// as keeps a missing object apart from a nil interface.
func as[T any](object *T, err error) (any, error) {
	if object == nil {
		return nil, err
	}
	return object, err
}

func asList[T any](list []T, err error) (any, error) { return list, err }

func operations() []operation {
	first, last := time.Date(2026, 3, 1, 23, 30, 0, 0, time.FixedZone("", 7200)), time.Date(2026, 3, 7, 0, 0, 0, 0, time.UTC)
	const period = "startDate=2026-03-01&endDate=2026-03-07"
	return []operation{
		{"activity types", "/activity-service/activity/activityTypes/simple", "", true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.ActivityTypes(ctx)) }},
		{"activity", "/activity-service/activity/9007199254740993", "", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.Activity(ctx, 9007199254740993)) }},
		{"workouts", "/activity-service/activity/5/workouts", "", true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.ActivityWorkouts(ctx, 5)) }},
		{"wellness activities", "/wellnessactivity-service/activity/summary/range/2026-03-01/2026-03-07", "", true,
			func(ctx context.Context, s *Session) (any, error) {
				return asList(s.WellnessActivities(ctx, first, last))
			}},
		{"daily summaries", "/usersummary-service/v2/dailysummaries", period, false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.DailySummaries(ctx, first, last)) }},
		{"day summary", "/usersummary-service/usersummary/daily", "calendarDate=2026-03-01", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.DaySummary(ctx, first)) }},
		{"steps", "/usersummary-service/stats/steps/daily/2026-03-01/2026-03-07", "", true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.Steps(ctx, first, last)) }},
		{"stress", "/usersummary-service/stats/stress/daily/2026-03-01/2026-03-07", "", true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.Stress(ctx, first, last)) }},
		{"hydration", "/usersummary-service/stats/hydration/daily/2026-03-01/2026-03-07", "", true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.Hydration(ctx, first, last)) }},
		{"sleep", "/sleep-service/sleep/dailySleep", "date=2026-03-01", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.Sleep(ctx, first)) }},
		{"sleep summaries", "/sleep-service/sleep/dailySleepSummariesByDate", period, true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.SleepSummaries(ctx, first, last)) }},
		{"HRV", "/hrv-service/hrv/2026-03-01", "", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.HRV(ctx, first)) }},
		{"HRV summaries", "/hrv-service/hrv/daily/2026-03-01/2026-03-07", "", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.HRVSummaries(ctx, first, last)) }},
		{"heart rate", "/wellness-service/wellness/dailyHeartRate", "date=2026-03-01", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.HeartRate(ctx, first)) }},
		{"body battery", "/wellness-service/wellness/bodyBattery/reports/daily", period + "&chunks=4", true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.BodyBattery(ctx, first, last, 4)) }},
		{"SpO2", "/wellness-service/wellness/daily/spo2acclimation/2026-03-01", "", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.SpO2(ctx, first)) }},
		{"VO2max", "/metrics-service/metrics/maxmet/daily/2026-03-01/2026-03-07", "sport=RUNNING&sport=CYCLING", true,
			func(ctx context.Context, s *Session) (any, error) {
				return asList(s.VO2Max(ctx, first, last, "RUNNING", "CYCLING"))
			}},
		{"fitness age", "/fitnessage-service/fitnessage/v2/2026-03-01", "fullHistoryScan=false", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.FitnessAge(ctx, first, true)) }},
		{"heart rate zones", "/biometric-service/heartRateZones/v2", "generateDefaults=false", true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.HeartRateZones(ctx, false)) }},
		{"weights", "/weight-service/weight/all/2026-03-01/2026-03-07", "", true,
			func(ctx context.Context, s *Session) (any, error) { return asList(s.Weights(ctx, first, last)) }},
		{"weight range", "/weight-service/weight/range/2026-03-01/2026-03-07", "includeAll=true", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.WeightRange(ctx, first, last, true)) }},
		{"weight goals", "/goal-service/goal/user/effective/weightgoal/2026-03-01/2026-03-07", "", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.WeightGoals(ctx, first, last)) }},
		{"settings", "/userprofile-service/userprofile/settings", "", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.Settings(ctx)) }},
		{"nutrition", "/nutrition-service/food/logs/2026-03-01", "includeGoals=false&includeNutrition=true&includeMedia=false&mealId=3", false,
			func(ctx context.Context, s *Session) (any, error) {
				return as(s.Nutrition(ctx, first, NutritionOptions{WithoutGoals: true, WithoutMedia: true, MealID: new(int64(3))}))
			}},
		{"cycle", "/periodichealth-service/menstrualcycle/summary/2026-03-01", "", false,
			func(ctx context.Context, s *Session) (any, error) { return as(s.Cycle(ctx, first)) }},
		{"cycle day", "/periodichealth-service/menstrualcycle/dayview/2026-03-01", "todayDate=2026-03-07&reducedResponse=false&skipbm=true&includeAnalysis=true", false,
			func(ctx context.Context, s *Session) (any, error) {
				return as(s.CycleDay(ctx, first, CycleDayOptions{Today: last, WithoutBabyMovements: true, WithAnalysis: true}))
			}},
	}
}

// Path and query of every operation, and an answer with a value in every field,
// without data, and with nothing but null. The search and the file have their
// own tests.
func TestOperations(t *testing.T) {
	all := operations()
	if len(all) != 26 {
		t.Fatalf("%d operations, want all 28 but the search and the file", len(all))
	}
	for _, op := range all {
		t.Run(op.name, func(t *testing.T) {
			var answer string
			status := http.StatusOK
			s := open(t, func(w http.ResponseWriter, r *http.Request) {
				want, _ := url.ParseQuery(op.query)
				if r.URL.Path != op.path || !reflect.DeepEqual(r.URL.Query(), want) {
					t.Errorf("asked for %s?%s, want %s?%s", r.URL.Path, r.URL.RawQuery, op.path, op.query)
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, answer)
			})

			answer = "{}"
			if op.list {
				answer = "[{}]"
			}
			// The type of the result, from an answer with one value.
			full := filled(resultType(op.name), 0)
			raw, err := json.Marshal(full.Interface())
			if err != nil {
				t.Fatal(err)
			}
			answer = string(raw)
			got, err := op.run(t.Context(), s)
			if err != nil {
				t.Fatal(err)
			}
			if again, _ := json.Marshal(got); !bytes.Equal(again, raw) {
				t.Errorf("read back\n%s\nwant\n%s", again, raw)
			}

			answer = "{}"
			if op.list {
				answer = "[]"
			}
			wantNone(t, "empty", op, s)
			if !op.list {
				answer = nullAnswer(full)
				wantNone(t, "only null", op, s)
			}
			answer, status = "", http.StatusNoContent
			wantNone(t, "no content", op, s)

			answer, status = "[]", http.StatusOK
			if op.list {
				answer = "{}"
			}
			for _, wrong := range []string{answer, "null", "", "7", "<html>" + testToken + "</html>", answer[:1]} {
				answer = wrong
				if _, err := op.run(t.Context(), s); !errors.Is(err, ErrUnexpected) {
					t.Errorf("answer %q: %v, want ErrUnexpected", wrong, err)
				}
			}
		})
	}
}

func wantNone(t *testing.T, step string, op operation, s *Session) {
	t.Helper()
	got, err := op.run(t.Context(), s)
	if v := reflect.ValueOf(got); err != nil || got != nil && (v.Kind() != reflect.Slice || v.Len() > 0) {
		t.Errorf("%s: %v, %v, want no data", step, got, err)
	}
}

// resultType is what the method behind an operation returns.
func resultType(name string) reflect.Type {
	return map[string]reflect.Type{
		"activity types": reflect.TypeFor[[]SimpleActivityType](), "activity": reflect.TypeFor[ActivityDetail](),
		"workouts": reflect.TypeFor[[]ActivityWorkout](), "wellness activities": reflect.TypeFor[[]WellnessActivitySummary](),
		"daily summaries": reflect.TypeFor[DailySummaries](), "day summary": reflect.TypeFor[DaySummary](),
		"steps": reflect.TypeFor[[]DailySteps](), "stress": reflect.TypeFor[[]DailyStress](), "hydration": reflect.TypeFor[[]DailyHydration](),
		"sleep": reflect.TypeFor[DailySleep](), "sleep summaries": reflect.TypeFor[[]DailySleep](),
		"HRV": reflect.TypeFor[HRVChart](), "HRV summaries": reflect.TypeFor[HRVDailySummary](),
		"heart rate": reflect.TypeFor[DailyHeartRate](), "body battery": reflect.TypeFor[[]BodyBatteryDailyReport](),
		"SpO2": reflect.TypeFor[DailySpO2](), "VO2max": reflect.TypeFor[[]MaxMet](), "fitness age": reflect.TypeFor[FitnessAge](),
		"heart rate zones": reflect.TypeFor[[]HeartRateZones](), "weights": reflect.TypeFor[[]DateWeight](),
		"weight range": reflect.TypeFor[WeightRange](), "weight goals": reflect.TypeFor[WeightGoals](),
		"settings": reflect.TypeFor[UserSettings](), "nutrition": reflect.TypeFor[DailyNutrition](),
		"cycle": reflect.TypeFor[CycleSummary](), "cycle day": reflect.TypeFor[CycleDay](),
	}[name]
}

// filled returns a value of a type with something in every field.
func filled(typ reflect.Type, depth int) reflect.Value {
	v := reflect.New(typ).Elem()
	if typ == reflect.TypeFor[json.RawMessage]() {
		v.SetBytes([]byte("1.5"))
		return v
	}
	if depth > 12 { // types that contain themselves
		return v
	}
	switch typ.Kind() {
	case reflect.Struct:
		for i := range typ.NumField() {
			v.Field(i).Set(filled(typ.Field(i).Type, depth+1))
		}
	case reflect.Pointer:
		v.Set(reflect.New(typ.Elem()))
		v.Elem().Set(filled(typ.Elem(), depth+1))
	case reflect.Slice:
		v.Set(reflect.Append(v, filled(typ.Elem(), depth+1)))
	case reflect.Map:
		v.Set(reflect.MakeMap(typ))
		v.SetMapIndex(reflect.ValueOf("key"), filled(typ.Elem(), depth+1))
	case reflect.Int64:
		v.SetInt(9007199254740993) // not exact as a float64
	case reflect.Float64:
		v.SetFloat(1.25)
	case reflect.String:
		v.SetString("text")
	}
	return v
}

func nullAnswer(full reflect.Value) string {
	raw, _ := json.Marshal(full.Interface())
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		fields[name] = nil
	}
	raw, _ = json.Marshal(fields)
	return string(raw)
}

func TestValues(t *testing.T) {
	var answer string
	s := open(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) })

	answer = `{"activityId": 9007199254740993, "activityName": null, "isMultiSportParent": false, "unknown": {"a": [1]},
		"parentId": "text", "activityTypeDTO": 5, "splitSummaries": [{"distance": 1.5, "duration": "text"}, "text"], "eventTypeDTO": {"typeId": 1.5, "typeKey": "race"}, "metadataDTO": {"childIds": [1, null], "lapCount": 0}, "summaryDTO": {"startTimeGMT": "2026-03-01T08:00:00.0", "distance": null}}`
	a, err := s.Activity(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case *a.ActivityID != 9007199254740993:
		t.Errorf("ID %d", *a.ActivityID)
	case a.ParentID != nil || a.Summary.Distance != nil:
		t.Error("a value of another type or null is not missing")
	case a.Metadata.LapCount == nil || *a.Metadata.LapCount != 0 || a.IsMultiSportParent == nil:
		t.Error("0 or false counts as missing")
	case len(a.Metadata.ChildIDs) != 2 || a.Metadata.ChildIDs[1] != nil:
		t.Error("null in a list is not missing")
	case a.ActivityType != nil || a.EventType.TypeID != nil || a.EventType.TypeKey != "race":
		t.Error("another type inside or instead of an object")
	case len(a.SplitSummaries) != 2 || *a.SplitSummaries[0].Distance != 1.5 || a.SplitSummaries[0].Duration != nil:
		t.Error("another type in a list")
	case a.Summary.StartTimeGMT != "2026-03-01T08:00:00.0":
		t.Errorf("start %q after a value of another type", a.Summary.StartTimeGMT)
	}

	answer = `{"isMultiSportParent": false}`
	if a, err := s.Activity(t.Context(), 1); err != nil || a == nil {
		t.Errorf("only false: %v, %v, want an answer", a, err)
	}
	answer = `{"summaryDTO": {"distance": null}, "splitSummaries": [], "metadataDTO": {"childIds": [null]}}`
	if a, err := s.Activity(t.Context(), 1); err != nil || a != nil {
		t.Errorf("nested null: %v, %v, want nothing", a, err)
	}
}

func TestPeriods(t *testing.T) {
	asked := 0
	s := open(t, func(w http.ResponseWriter, r *http.Request) {
		asked++
		if strings.Contains(r.URL.Path, "dailysummaries") || strings.Contains(r.URL.Path, "/range/") && strings.Contains(r.URL.Path, "weight") {
			_, _ = io.WriteString(w, "{}")
			return
		}
		_, _ = io.WriteString(w, "[]")
	})
	first := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		most int
		run  func(last time.Time) error
	}{
		{"daily summaries", 365, func(last time.Time) error { _, err := s.DailySummaries(t.Context(), first, last); return err }},
		{"steps", 28, func(last time.Time) error { _, err := s.Steps(t.Context(), first, last); return err }},
		{"stress", 28, func(last time.Time) error { _, err := s.Stress(t.Context(), first, last); return err }},
		{"hydration", 31, func(last time.Time) error { _, err := s.Hydration(t.Context(), first, last); return err }},
		{"sleep", 31, func(last time.Time) error { _, err := s.SleepSummaries(t.Context(), first, last); return err }},
		{"body battery", 31, func(last time.Time) error { _, err := s.BodyBattery(t.Context(), first, last, 0); return err }},
		{"weights", 364, func(last time.Time) error { _, err := s.Weights(t.Context(), first, last); return err }},
		{"weight range", 0, func(last time.Time) error { _, err := s.WeightRange(t.Context(), first, last, false); return err }},
	} {
		if err := tc.run(first.AddDate(0, 0, -1)); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: end before the start: %v", tc.name, err)
		}
		if err := tc.run(first); err != nil {
			t.Errorf("%s: one day: %v", tc.name, err)
		}
		if tc.most == 0 {
			if err := tc.run(first.AddDate(9, 0, 0)); err != nil {
				t.Errorf("%s: nine years: %v", tc.name, err)
			}
			continue
		}
		if err := tc.run(first.AddDate(0, 0, tc.most-1)); err != nil {
			t.Errorf("%s: %d days: %v", tc.name, tc.most, err)
		}
		before := asked
		if err := tc.run(first.AddDate(0, 0, tc.most)); !errors.Is(err, ErrInvalidRequest) || asked != before {
			t.Errorf("%s: a day more: %v, asked %t", tc.name, err, asked != before)
		}
	}
}

func TestFailures(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("followed a redirect") }))
	defer foreign.Close()
	status := func(code int, header ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for i := 0; i < len(header); i += 2 {
				w.Header().Set(header[i], header[i+1])
			}
			w.WriteHeader(code)
			// A server may repeat the request.
			_, _ = fmt.Fprintf(w, "%s %s", r.URL, r.Header.Get("Authorization"))
		}
	}
	for _, tc := range []struct {
		name   string
		handle http.HandlerFunc
		want   error
		wait   time.Duration
	}{
		{"rejected token", status(401), ErrRejected, 0},
		{"forbidden", status(403), ErrForbidden, 0},
		{"behind the end", status(400), ErrBadRequest, 0},
		{"not found", status(404), ErrNotFound, 0},
		{"server error", status(500), ErrServer, 0},
		{"gateway", status(504), ErrServer, 0},
		{"throttled", status(429), ErrThrottled, 0},
		{"throttled for seconds", status(429, "Retry-After", "7"), ErrThrottled, 7 * time.Second},
		{"throttled by a gateway", status(504, "Retry-After", "120"), ErrThrottled, 2 * time.Minute},
		{"throttled until", status(429, "Retry-After", time.Now().AddDate(0, 0, 3).UTC().Format(http.TimeFormat)), ErrThrottled, 24 * time.Hour},
		{"other status", status(418), ErrUnexpected, 0},
		{"accepted", status(202), ErrUnexpected, 0},
		{"redirect", status(302, "Location", foreign.URL+"/?t="+testToken), ErrUnexpected, 0},
		{"unreadable redirect", status(302, "Location", "http://a:port/?t="+testToken), ErrUnexpected, 0},
		{"broken off", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"activityId": 1`)
		}, ErrInterrupted, 0},
		{"no answer", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, ErrUnreachable, 0},
		{"announced too large", status(200, "Content-Length", fmt.Sprint(answerLimit+1)), ErrTooLarge, 0},
		{"too large", func(w http.ResponseWriter, _ *http.Request) {
			block := bytes.Repeat([]byte(" "), 1<<20)
			for range answerLimit>>20 + 1 {
				if _, err := w.Write(block); err != nil {
					return
				}
			}
		}, ErrTooLarge, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t, tc.handle)
			_, err := s.Activity(t.Context(), 1)
			if !errors.Is(err, tc.want) {
				t.Fatalf("%v, want %v", err, tc.want)
			}
			if throttled, ok := errors.AsType[*ThrottledError](err); ok != (tc.want == ErrThrottled) || ok && throttled.Wait != tc.wait {
				t.Errorf("%#v, want to wait %v", err, tc.wait)
			}
			wantNoSecret(t, fmt.Sprintf("%v %+v %#v", err, s, s))
			// Every kind can be told apart.
			for _, other := range []error{ErrInvalidRequest, ErrRejected, ErrForbidden, ErrThrottled, ErrBadRequest, ErrNotFound, ErrUnreachable, ErrTimeout, ErrServer, ErrUnexpected, ErrInterrupted, ErrTooLarge} {
				if other != tc.want && errors.Is(err, other) {
					t.Errorf("%v is %v too", err, other)
				}
			}
		})
	}
}

func wantNoSecret(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, "synthetic") {
		t.Errorf("shows a key or token: %s", text)
	}
}

func TestOpenFailures(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		status    int
		answer    string
		want      error
	}{
		{name: "no key", want: ErrRejected},
		{name: "two lines", key: testKey + "\nsecond", want: ErrRejected},
		{"rejected", testKey, 401, testKey, ErrRejected},
		{"forbidden", testKey, 403, testKey, ErrForbidden},
		{"server error", testKey, 500, testKey, ErrServer},
		{"empty token", testKey, 200, " \n", ErrUnexpected},
		{"page", testKey, 200, "<html> " + testKey, ErrUnexpected},
		{"no content", testKey, 204, "", ErrUnexpected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.status == 0 {
					t.Error("asked with an unusable key")
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer server.Close()
			s, err := newClient(server.URL, server.Client().Transport).Open(t.Context(), tc.key)
			if s != nil || !errors.Is(err, tc.want) {
				t.Fatalf("%v, %v, want %v", s, err, tc.want)
			}
			wantNoSecret(t, err.Error())
		})
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The end of the caller's context is told apart from Garmin's silence.
func TestTimeoutAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		silent := transportFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		stalled := transportFunc(func(r *http.Request) (*http.Response, error) {
			body, w := io.Pipe()
			go func() { <-r.Context().Done(); w.CloseWithError(r.Context().Err()) }()
			return &http.Response{StatusCode: http.StatusOK, Body: body, ContentLength: -1}, nil
		})
		for name, transport := range map[string]http.RoundTripper{"silent": silent, "stalled": stalled} {
			s := &Session{client: newClient(baseURL, transport), authorize: authorization("Bearer", testToken)}
			start := time.Now()
			if _, err := s.Activity(t.Context(), 1); !errors.Is(err, ErrTimeout) || time.Since(start) != answerTimeout {
				t.Errorf("%s: %v after %v", name, err, time.Since(start))
			}
			start = time.Now()
			if _, err := s.ActivityFile(t.Context(), 1, 100); !errors.Is(err, ErrTimeout) || time.Since(start) != fileTimeout {
				t.Errorf("%s file: %v after %v", name, err, time.Since(start))
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			if _, err := s.Activity(ctx, 1); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTimeout) {
				t.Errorf("%s: caller's limit: %v", name, err)
			}
			cancel()
			if _, err := s.Activity(ctx, 1); err == nil || errors.Is(err, ErrTimeout) {
				t.Errorf("%s: ended caller: %v", name, err)
			}
		}
	})
}

func TestOnlyGarminOverHTTPS(t *testing.T) {
	var asked *url.URL
	c := newClient(New().base, transportFunc(func(r *http.Request) (*http.Response, error) {
		asked = r.URL
		return nil, errors.New("closed")
	}))
	if _, err := c.Open(t.Context(), testKey); !errors.Is(err, ErrUnreachable) {
		t.Fatal(err)
	}
	if asked.Scheme != "https" || asked.Host != "personal.connectapi.garmin.com" {
		t.Errorf("asked %s://%s", asked.Scheme, asked.Host)
	}
}

// Names as in Garmin's description, not taken from the types.
func TestFieldNames(t *testing.T) {
	var answer string
	s := open(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) })
	date := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	answer = `[{"calendarDate": "2026-03-01", "totalSteps": 1000, "totalDistance": 800, "stepGoal": 0}]`
	if got, err := s.Steps(t.Context(), date, date); err != nil || len(got) != 1 || got[0].CalendarDate != "2026-03-01" ||
		*got[0].TotalSteps != 1000 || *got[0].TotalDistance != 800 || *got[0].StepGoal != 0 {
		t.Errorf("steps: %+v, %v", got, err)
	}
	answer = `{"hrvSummaries": [{"calendarDate": "2026-03-01", "weeklyAvg": 50, "lastNightAvg": 51, "status": "BALANCED", "baseline": {"balancedLow": 45, "balancedUpper": 55}}]}`
	if got, err := s.HRVSummaries(t.Context(), date, date); err != nil || got == nil || len(got.HRVSummaries) != 1 || *got.HRVSummaries[0].WeeklyAvg != 50 ||
		*got.HRVSummaries[0].LastNightAvg != 51 || got.HRVSummaries[0].Status != "BALANCED" || *got.HRVSummaries[0].Baseline.BalancedUpper != 55 {
		t.Errorf("HRV: %+v, %v", got, err)
	}
	answer = `[{"trainingMethod": "HR_MAX", "zone1Floor": 100, "zone5Floor": 180, "maxHeartRateUsed": 200, "sport": "DEFAULT"}]`
	if got, err := s.HeartRateZones(t.Context(), false); err != nil || len(got) != 1 || got[0].TrainingMethod != "HR_MAX" ||
		*got[0].Zone1Floor != 100 || *got[0].Zone5Floor != 180 || *got[0].MaxHeartRateUsed != 200 || got[0].Sport != "DEFAULT" {
		t.Errorf("zones: %+v, %v", got, err)
	}
	// The decoder accepts another case, also next to a value of another type.
	answer = `[{"CalendarDate": "2026-03-01", "TotalSteps": "text", "stepGoal": 5}]`
	if got, err := s.Steps(t.Context(), date, date); err != nil || len(got) != 1 || got[0].CalendarDate != "2026-03-01" || got[0].TotalSteps != nil || *got[0].StepGoal != 5 {
		t.Errorf("another case: %+v, %v", got, err)
	}
}

// Garmin answers with text where its description shows an object.
func TestDates(t *testing.T) {
	var answer string
	s := open(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) })
	for raw, want := range map[string]struct {
		date Date
		time Time
	}{
		`"text"`: {"text", "text"},
		`{"date": "2026-03-01T07:00:00Z", "localDate": "2026-03-01"}`: {"2026-03-01", "2026-03-01T07:00:00Z"},
		`{"date": "2026-03-01T07:00:00Z"}`:                            {"2026-03-01T07:00:00Z", "2026-03-01T07:00:00Z"},
		`{"localDate": "2026-03-01"}`:                                 {"2026-03-01", "2026-03-01"},
	} {
		answer = `{"calendarDate": ` + raw + `, "startTimestampGMT": ` + raw + `}`
		if got, err := s.HeartRate(t.Context(), time.Now()); err != nil || got == nil || got.CalendarDate != want.date || got.StartTimestampGMT != want.time {
			t.Errorf("%s: %+v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{`null`, `{}`, `5`, `[1]`} {
		answer = `{"calendarDate": ` + raw + `, "startTimestampGMT": ` + raw + `}`
		if got, err := s.HeartRate(t.Context(), time.Now()); err != nil || got != nil {
			t.Errorf("%s: %+v, %v, want nothing", raw, got, err)
		}
	}
	answer = `{"sleepStartTimestampGMT": 1772316000000}`
	if got, err := s.Sleep(t.Context(), time.Now()); err != nil || got == nil || *got.SleepStartTimestampGMT != 1772316000000 {
		t.Errorf("sleep: %+v, %v", got, err)
	}
}
