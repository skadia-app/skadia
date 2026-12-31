package tools

import (
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

const (
	weatherToolName = "query_weather_at_point_time"

	weatherKindStored   = "stored_activity_weather"
	weatherKindActivity = "activity_point_time"
	weatherKindDated    = "dated_place"
	weatherKindCurrent  = "current_place"

	weatherModeStored = "stored_only"
	weatherModeMixed  = "stored_then_fetch"
	weatherModeFetch  = "fetch_only"

	weatherListLimit = 5
)

var weatherSchema = json.RawMessage(`{"type":"object","properties":{"activity_id":{"type":"string","format":"uuid"},"at_time":{"type":"string","format":"date-time","description":"With offset or Z"},"offset_s":{"type":"number","minimum":0,"description":"Seconds since the activity started, pauses included"},"lat":{"type":"number","minimum":-90,"maximum":90},"lng":{"type":"number","minimum":-180,"maximum":180},"time":{"type":"string","format":"date-time","description":"Old name of at_time"},"query_kind":{"type":"string","enum":["stored_activity_weather","activity_point_time","current_place","dated_place"]},"mode":{"type":"string","enum":["stored_only","stored_then_fetch","fetch_only"]},"stored_only":{"type":"boolean"},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`)

// weatherRequest is a call in one of the four forms, with its effective mode.
type weatherRequest struct {
	Kind, Mode string
	ActivityID string
	// At is the requested time, zero with Offset, for a list and for now.
	At     time.Time
	Offset *time.Duration
	Lat    float64
	Lng    float64
	Limit  int
}

// targeted reports whether the call asks for one moment of an activity.
func (r weatherRequest) targeted() bool { return r.Kind == weatherKindActivity }

type weatherArgs struct {
	ActivityID *string      `json:"activity_id"`
	AtTime     *string      `json:"at_time"`
	OffsetS    *json.Number `json:"offset_s"`
	Lat        *json.Number `json:"lat"`
	Lng        *json.Number `json:"lng"`
	Time       *string      `json:"time"`
	QueryKind  *string      `json:"query_kind"`
	Mode       *string      `json:"mode"`
	StoredOnly *bool        `json:"stored_only"`
	Limit      *json.Number `json:"limit"`
}

// parseWeatherRequest turns arguments that passed the schema into one form.
// What does not fit exactly one form is an error the model can correct: a
// mixed or incomplete call must never become a request to the weather service.
func parseWeatherRequest(raw json.RawMessage) (weatherRequest, error) {
	var args weatherArgs
	if len(raw) > 0 && json.Unmarshal(raw, &args) != nil {
		return weatherRequest{}, agent.ToolInputError("arguments must be an object with valid values")
	}
	req, err := weatherForm(args)
	if err != nil {
		return weatherRequest{}, err
	}
	if args.QueryKind != nil && *args.QueryKind != req.Kind {
		return weatherRequest{}, agent.ToolInputError("query_kind does not match the other arguments")
	}
	if req.Mode, err = weatherMode(req.Kind, args); err != nil {
		return weatherRequest{}, err
	}
	req.Limit = weatherListLimit
	if args.Limit != nil {
		if req.Kind != weatherKindStored {
			return weatherRequest{}, agent.ToolInputError("limit is only for the list of stored weather")
		}
		limit, ok := new(big.Rat).SetString(args.Limit.String())
		if !ok || !limit.IsInt() || limit.Cmp(big.NewRat(1, 1)) < 0 || limit.Cmp(big.NewRat(20, 1)) > 0 {
			return weatherRequest{}, agent.ToolInputError("limit must be between 1 and 20")
		}
		req.Limit = int(limit.Num().Int64())
	}
	return req, nil
}

func weatherForm(args weatherArgs) (weatherRequest, error) {
	var req weatherRequest
	fail := func(reason agent.ToolInputError) (weatherRequest, error) { return weatherRequest{}, reason }
	if reason := req.setMoment(args); reason != "" {
		return fail(reason)
	}
	if (args.Lat == nil) != (args.Lng == nil) {
		return fail("lat and lng are only valid together")
	}
	if args.ActivityID != nil {
		if args.Lat != nil {
			return fail("use activity_id or lat and lng, not both")
		}
		_, id, ok := parseStrictUUID(*args.ActivityID)
		if !ok {
			return fail("activity_id must be a UUID")
		}
		req.ActivityID, req.Kind = id, weatherKindStored
		if !req.At.IsZero() || req.Offset != nil {
			req.Kind = weatherKindActivity
		}
		return req, nil
	}
	if req.Offset != nil {
		return fail("offset_s needs an activity_id")
	}
	if args.Lat == nil {
		return fail("activity_id, or lat and lng, is required")
	}
	var latOK, lngOK bool
	req.Lat, latOK = parseWeatherDegrees(*args.Lat, 90)
	req.Lng, lngOK = parseWeatherDegrees(*args.Lng, 180)
	if !latOK || !lngOK {
		return fail("lat or lng is out of range")
	}
	switch {
	case !req.At.IsZero():
		req.Kind = weatherKindDated
	case args.QueryKind != nil && *args.QueryKind == weatherKindCurrent:
		req.Kind = weatherKindCurrent
	default:
		return fail("a place needs at_time, or query_kind current_place for now")
	}
	return req, nil
}

// setMoment takes over the absolute time or the offset, whichever is given.
func (r *weatherRequest) setMoment(args weatherArgs) agent.ToolInputError {
	at := args.AtTime
	switch {
	case at != nil && args.Time != nil:
		return "use at_time or time, not both"
	case at == nil:
		at = args.Time
	}
	if at != nil && args.OffsetS != nil {
		return "use at_time or offset_s, not both"
	}
	if at != nil {
		var ok bool
		if r.At, ok = parseWeatherTime(*at); !ok {
			return "the time must be RFC 3339 with an offset or Z and at most microseconds"
		}
	}
	if args.OffsetS != nil {
		offset, ok := parseWeatherOffset(*args.OffsetS)
		if !ok {
			return "offset_s must be a number of seconds with at most microseconds"
		}
		r.Offset = &offset
	}
	return ""
}

// weatherMode never derives a request to the weather service from the form of
// a call: a place is only looked up with an explicit fetch_only.
func weatherMode(kind string, args weatherArgs) (string, error) {
	if args.Mode != nil && args.StoredOnly != nil {
		return "", agent.ToolInputError("use mode or stored_only, not both")
	}
	mode := weatherModeStored
	switch {
	case args.Mode != nil:
		mode = *args.Mode
	case args.StoredOnly != nil && !*args.StoredOnly:
		mode = weatherModeMixed
	}
	switch kind {
	case weatherKindStored:
		if mode != weatherModeStored {
			return "", agent.ToolInputError("external weather for an activity needs at_time or offset_s")
		}
	case weatherKindDated, weatherKindCurrent:
		if args.Mode == nil || mode != weatherModeFetch {
			return "", agent.ToolInputError("a place needs mode fetch_only, there is no stored weather for it")
		}
	}
	return mode, nil
}

var weatherTimePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6}0*)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$`)

func parseWeatherTime(raw string) (time.Time, bool) {
	if !weatherTimePattern.MatchString(raw) {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, raw)
	return at.UTC(), err == nil && !at.IsZero()
}

// parseWeatherOffset reads the decimal number as written. A float64 would
// round digits beyond a microsecond away instead of rejecting them.
func parseWeatherOffset(raw json.Number) (time.Duration, bool) {
	value, ok := new(big.Rat).SetString(raw.String())
	if !ok || value.Sign() < 0 {
		return 0, false
	}
	value.Mul(value, big.NewRat(int64(time.Second/time.Microsecond), 1))
	if !value.IsInt() || !value.Num().IsInt64() || value.Num().Int64() > math.MaxInt64/int64(time.Microsecond) {
		return 0, false
	}
	return time.Duration(value.Num().Int64()) * time.Microsecond, true
}

func parseWeatherDegrees(raw json.Number, limit float64) (float64, bool) {
	value, err := strconv.ParseFloat(raw.String(), 64)
	// The schema compared the number as written; this only guards other callers.
	return value, err == nil && math.Abs(value) <= limit
}
