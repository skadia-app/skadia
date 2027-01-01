package tools

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

const weatherTestID = "00000000-0000-4000-8000-0000000000a1"

func TestWeatherRequestForms(t *testing.T) {
	const id = `"activity_id":"` + weatherTestID + `"`
	at := time.Date(2031, 2, 1, 22, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		args, kind, mode string
		at               time.Time
		offset           time.Duration
	}{
		{`{` + id + `}`, weatherKindStored, weatherModeStored, time.Time{}, -1},
		{`{` + id + `,"stored_only":true,"limit":2e0}`, weatherKindStored, weatherModeStored, time.Time{}, -1},
		{`{` + id + `,"at_time":"2031-02-02T00:01:00+02:00"}`, weatherKindActivity, weatherModeStored, at, -1},
		{`{` + id + `,"time":"2031-02-01T22:01:00Z","stored_only":false}`, weatherKindActivity, weatherModeMixed, at, -1},
		{`{` + id + `,"offset_s":0,"query_kind":"activity_point_time","mode":"fetch_only"}`, weatherKindActivity, weatherModeFetch, time.Time{}, 0},
		{`{` + id + `,"offset_s":1200.000001,"mode":"stored_then_fetch"}`, weatherKindActivity, weatherModeMixed, time.Time{}, 1200*time.Second + time.Microsecond},
		{`{"lat":0,"lng":-0.0,"at_time":"2031-02-01T22:01:00.000000000Z","mode":"fetch_only"}`, weatherKindDated, weatherModeFetch, at, -1},
		{`{"lat":-90,"lng":180,"query_kind":"current_place","mode":"fetch_only"}`, weatherKindCurrent, weatherModeFetch, time.Time{}, -1},
	} {
		raw := json.RawMessage(tc.args)
		if err := validateArgs(weatherToolName, weatherInput, weatherSchema, raw); err != nil {
			t.Errorf("%s: %v", tc.args, err)
			continue
		}
		got, err := parseWeatherRequest(raw)
		if err != nil || got.Kind != tc.kind || got.Mode != tc.mode || !got.At.Equal(tc.at) {
			t.Errorf("%s = %+v, %v", tc.args, got, err)
		}
		if (got.Offset != nil) != (tc.offset >= 0) || (got.Offset != nil && *got.Offset != tc.offset) {
			t.Errorf("%s: offset = %v", tc.args, got.Offset)
		}
	}
	// The hour that repeats when summer time ends has two offsets.
	first, _ := parseWeatherTime("2031-10-26T02:30:00+02:00")
	second, _ := parseWeatherTime("2031-10-26T02:30:00+01:00")
	if second.Sub(first) != time.Hour {
		t.Errorf("repeated hour: %s and %s", first, second)
	}
}

// Whatever does not fit one form is corrected by the model, before any read
// and without repeating a value. None of it turns into an external lookup.
func TestWeatherRequestRejectsUnclearCalls(t *testing.T) {
	const id = `"activity_id":"` + weatherTestID + `"`
	const place = `"lat":12.3456,"lng":65.4321`
	const at = `"at_time":"2031-02-01T22:01:00Z"`
	for _, args := range []string{
		`{}`, `{"limit":3}`, `[]`, `{"activity_id":""}`, `{"activity_id":"` + strings.ReplaceAll(weatherTestID, "-", "") + `"}`, `{"activity_id":null}`,
		`{` + id + `,"at_time":""}`, `{` + id + `,` + at + `,"time":"2031-02-01T22:01:00Z"}`, `{` + id + `,` + at + `,"offset_s":3}`,
		`{` + id + `,` + place + `}`, `{` + id + `,` + place + `,` + at + `,"mode":"fetch_only"}`, `{` + id + `,"lat":12.3456}`,
		`{` + id + `,"offset_s":-1}`, `{` + id + `,"offset_s":0.0000001}`, `{` + id + `,"offset_s":1e30}`, `{` + id + `,"offset_s":"5"}`,
		`{` + id + `,"at_time":"2031-02-01T22:01:00"}`, `{` + id + `,"at_time":"2031-02-01T22:01:00.0000001Z"}`, `{` + id + `,"at_time":"2031-02-30T22:01:00Z"}`,
		`{` + id + `,"at_time":"2031-02-01"}`, `{` + id + `,"at_time":"2031-02-01T22:01:00,5Z"}`,
		`{` + id + `,"query_kind":"activity_point_time"}`, `{` + id + `,` + at + `,"query_kind":"stored_activity_weather"}`, `{` + id + `,` + at + `,"query_kind":"dated_place"}`,
		`{` + id + `,"mode":"fetch_only"}`, `{` + id + `,"stored_only":false}`, `{` + id + `,` + at + `,"limit":2}`,
		`{` + id + `,` + at + `,"mode":"stored_only","stored_only":true}`, `{` + id + `,"limit":0}`, `{` + id + `,"limit":21}`, `{` + id + `,"limit":1.5}`,
		`{` + place + `}`, `{` + place + `,"mode":"fetch_only"}`, `{` + place + `,` + at + `}`, `{` + place + `,` + at + `,"stored_only":false}`,
		`{` + place + `,` + at + `,"mode":"stored_then_fetch"}`, `{` + place + `,` + at + `,"mode":"stored_only"}`, `{` + place + `,"offset_s":5,"mode":"fetch_only"}`,
		`{` + place + `,` + at + `,"query_kind":"current_place","mode":"fetch_only"}`, `{` + place + `,"query_kind":"current_place"}`,
		`{"lat":12.3456,` + at + `,"mode":"fetch_only"}`, `{"lat":90.00000000000000000001,"lng":0,` + at + `,"mode":"fetch_only"}`,
		`{"lat":-91,"lng":0,` + at + `,"mode":"fetch_only"}`, `{"lat":0,"lng":-181,` + at + `,"mode":"fetch_only"}`, `{"offset_s":5}`, `{` + at + `}`,
		`{` + place + `,` + at + `,"mode":"fetch_only","confirmed":true}`, `{` + id + `,"extra":1}`,
	} {
		err := validateArgs(weatherToolName, weatherInput, weatherSchema, json.RawMessage(args))
		input, ok := errors.AsType[agent.ToolInputError](err)
		if !ok {
			t.Errorf("%s: %v, want an input error", args, err)
			continue
		}
		for _, value := range []string{"12.34", "65.43", "2031", weatherTestID} {
			if strings.Contains(input.Error(), value) {
				t.Errorf("%s: %q repeats a value", args, input)
			}
		}
	}
}
