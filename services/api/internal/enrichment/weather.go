package enrichment

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// weatherParams are the hourly fields we request from Open-Meteo.
const weatherParams = "temperature_2m,apparent_temperature,relative_humidity_2m," +
	"wind_speed_10m,wind_gusts_10m,precipitation,weather_code,uv_index,freezing_level_height"

// WeatherRequest describes one weather API call.
type WeatherRequest struct {
	ReadingType string  // 'single'|'start'|'summit'|'midpoint'
	Label       *string // display label, nil for single reading
	Lat, Lng    float64
	ElevationM  float64   // actual elevation for lapse rate; 0 = let API use DEM
	At          time.Time // timestamp to look up (picks closest hour)
}

// openMeteoHourly is the JSON structure from both Open-Meteo APIs.
type openMeteoHourly struct {
	Time               []string   `json:"time"`
	Temperature2m      []*float64 `json:"temperature_2m"`
	ApparentTemp       []*float64 `json:"apparent_temperature"`
	RelativeHumidity2m []*int     `json:"relative_humidity_2m"`
	WindSpeed10m       []*float64 `json:"wind_speed_10m"`
	WindGusts10m       []*float64 `json:"wind_gusts_10m"`
	Precipitation      []*float64 `json:"precipitation"`
	WeatherCode        []*int     `json:"weather_code"`
	UVIndex            []*float64 `json:"uv_index"`
	FreezingLevel      []*float64 `json:"freezing_level_height"`
}

type openMeteoResponse struct {
	Hourly openMeteoHourly `json:"hourly"`
}

// WeatherLookup is one resolved request to the weather service: the source is
// chosen and every value has the form it is sent in. Two equal lookups send
// the same request.
type WeatherLookup struct {
	Endpoint, Model string
	Lat, Lng        string
	Date            string // UTC day
	Elevation       string // whole meters, empty when it is not sent
}

// ResolveWeatherLookup chooses the source for req as of now.
func ResolveWeatherLookup(req WeatherRequest, now time.Time) WeatherLookup {
	endpoint, modelID := selectWeatherModel(req.Lat, req.Lng, req.At, now)
	return newWeatherLookup(endpoint, modelID, req)
}

func newWeatherLookup(endpoint, modelID string, req WeatherRequest) WeatherLookup {
	l := WeatherLookup{
		Endpoint: endpoint,
		Model:    modelID,
		Lat:      strconv.FormatFloat(req.Lat, 'f', 4, 64),
		Lng:      strconv.FormatFloat(req.Lng, 'f', 4, 64),
		Date:     req.At.UTC().Format("2006-01-02"),
	}
	if req.ElevationM > 0 {
		l.Elevation = strconv.FormatFloat(req.ElevationM, 'f', 0, 64)
	}
	return l
}

// FetchWeatherReadings fetches 1–2 weather readings for an activity.
func FetchWeatherReadings(ctx context.Context, reqs []WeatherRequest) ([]model.WeatherReading, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	client := newWeatherClient()
	var readings []model.WeatherReading

	for _, req := range reqs {
		r, err := fetchSingle(ctx, client, ResolveWeatherLookup(req, time.Now()), req)
		if err != nil {
			return nil, fmt.Errorf("fetch weather (%s): %w", req.ReadingType, err)
		}
		readings = append(readings, *r)
	}
	return readings, nil
}

func newWeatherClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second}
}

func fetchSingle(ctx context.Context, client *http.Client, lookup WeatherLookup, req WeatherRequest) (*model.WeatherReading, error) {
	h, err := lookup.fetch(ctx, client)
	if err != nil {
		return nil, err
	}
	idx := closestHourIndex(h.Time, req.At, nil)
	if idx < 0 {
		return nil, fmt.Errorf("no hourly data (model=%s)", lookup.Model)
	}
	return h.reading(idx, lookup.Model, req)
}

// FetchWeatherHour sends lookup and returns the reading of the full hour next
// to at together with that hour. Only the full hours directly before and after
// at count, on the same UTC day and not after notAfter. Without one of them
// there is no reading, also if the answer holds other hours.
func FetchWeatherHour(ctx context.Context, lookup WeatherLookup, at, notAfter time.Time) (*model.WeatherReading, time.Time, error) {
	h, err := lookup.fetch(ctx, newWeatherClient())
	if err != nil {
		return nil, time.Time{}, err
	}
	at = at.UTC()
	before := at.Truncate(time.Hour)
	after := before
	if !before.Equal(at) {
		after = before.Add(time.Hour)
	}
	idx := closestHourIndex(h.Time, at, func(hour time.Time) bool {
		return (hour.Equal(before) || hour.Equal(after)) && hour.YearDay() == at.YearDay() && !hour.After(notAfter)
	})
	if idx < 0 {
		return nil, time.Time{}, fmt.Errorf("no data for the hour (model=%s)", lookup.Model)
	}
	hour, _ := parseWeatherHour(h.Time[idx])
	reading, err := h.reading(idx, lookup.Model, WeatherRequest{ReadingType: "single", At: hour})
	if err != nil {
		return nil, time.Time{}, err
	}
	reading.Lat, reading.Lng = nil, nil // The caller knows the place it asked for.
	return reading, hour, nil
}

func (l WeatherLookup) fetch(ctx context.Context, client *http.Client) (openMeteoHourly, error) {
	params := url.Values{}
	params.Set("latitude", l.Lat)
	params.Set("longitude", l.Lng)
	params.Set("start_date", l.Date)
	params.Set("end_date", l.Date)
	params.Set("hourly", weatherParams)
	if l.Endpoint == forecastEndpoint {
		params.Set("model", l.Model)
	}
	params.Set("wind_speed_unit", "ms")
	params.Set("timezone", "UTC")
	if l.Elevation != "" {
		params.Set("elevation", l.Elevation)
	}

	apiURL := l.Endpoint + "?" + params.Encode()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return openMeteoHourly{}, outbound.WithoutURL(err)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		// The error repeats the address with the coordinates, and callers log it.
		return openMeteoHourly{}, outbound.WithoutURL(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return openMeteoHourly{}, fmt.Errorf("open-meteo status %d (model=%s)", resp.StatusCode, l.Model)
	}

	var data openMeteoResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&data); err != nil {
		return openMeteoHourly{}, fmt.Errorf("decode response: %w", outbound.WithoutURL(err))
	}
	return data.Hourly, nil
}

// reading returns the values at idx, and never one of another hour.
func (h openMeteoHourly) reading(idx int, modelID string, req WeatherRequest) (*model.WeatherReading, error) {
	reading := model.WeatherReading{
		ReadingType:     req.ReadingType,
		Label:           req.Label,
		RecordedAt:      req.At,
		Lat:             &req.Lat,
		Lng:             &req.Lng,
		Model:           &modelID,
		TempC:           hourlyValue(h.Temperature2m, idx),
		ApparentTempC:   hourlyValue(h.ApparentTemp, idx),
		Humidity:        hourlyValue(h.RelativeHumidity2m, idx),
		WindSpeedMS:     hourlyValue(h.WindSpeed10m, idx),
		WindGustsMS:     hourlyValue(h.WindGusts10m, idx),
		PrecipitationMM: hourlyValue(h.Precipitation, idx),
		UVIndex:         hourlyValue(h.UVIndex, idx),
		FreezingLevelM:  hourlyValue(h.FreezingLevel, idx),
	}
	if code := hourlyValue(h.WeatherCode, idx); code != nil {
		condition, tags := mapWeatherCode(*code)
		reading.Condition = &condition
		reading.Tags = tags
	}
	if reading.TempC == nil && reading.ApparentTempC == nil && reading.Humidity == nil &&
		reading.WindSpeedMS == nil && reading.WindGustsMS == nil && reading.PrecipitationMM == nil &&
		reading.UVIndex == nil && reading.FreezingLevelM == nil && reading.Condition == nil {
		return nil, fmt.Errorf("no hourly measurements (model=%s)", modelID)
	}
	if req.ElevationM > 0 {
		e := req.ElevationM
		reading.ElevationM = &e
	}
	if reading.TempC != nil {
		v := math.Round(*reading.TempC*10) / 10
		reading.TempC = &v
	}
	if reading.ApparentTempC != nil {
		v := math.Round(*reading.ApparentTempC*10) / 10
		reading.ApparentTempC = &v
	}
	return &reading, nil
}

// closestHourIndex finds the index in hourly time strings closest to t. With
// allowed, only the hours it accepts count. The first of two equally close
// hours wins.
func closestHourIndex(times []string, t time.Time, allowed func(time.Time) bool) int {
	target := t.UTC()
	best, bestDiff := -1, time.Duration(math.MaxInt64)
	for i, ts := range times {
		parsed, err := parseWeatherHour(ts)
		if err != nil || (allowed != nil && !allowed(parsed)) {
			continue
		}
		d := target.Sub(parsed)
		if d < 0 {
			d = -d
		}
		if d < bestDiff {
			bestDiff = d
			best = i
		}
	}
	return best
}

func parseWeatherHour(raw string) (time.Time, error) {
	return time.Parse("2006-01-02T15:04", raw)
}

func hourlyValue[T any](arr []*T, idx int) *T {
	if idx < 0 || idx >= len(arr) {
		return nil
	}
	return arr[idx]
}

// mapWeatherCode maps an Open-Meteo WMO code to a human-readable condition and tags.
func mapWeatherCode(code int) (string, []string) {
	switch {
	case code == 0:
		return "klar", []string{"sonnig"}
	case code == 1:
		return "überwiegend klar", []string{"sonnig"}
	case code == 2:
		return "teilweise bewölkt", []string{"bewölkt"}
	case code == 3:
		return "bedeckt", []string{"bewölkt"}
	case code == 45:
		return "Nebel", []string{"nebel"}
	case code == 48:
		return "Nebel", []string{"nebel"}
	case code >= 51 && code <= 55:
		return "Nieselregen", []string{"regen"}
	case code >= 56 && code <= 57:
		return "gefrierender Nieselregen", []string{"regen"}
	case code >= 61 && code <= 65:
		return "Regen", []string{"regen"}
	case code >= 66 && code <= 67:
		return "gefrierender Regen", []string{"regen"}
	case code >= 71 && code <= 75:
		return "Schneefall", []string{"schnee"}
	case code == 77:
		return "Schneegriesel", []string{"schnee"}
	case code >= 80 && code <= 82:
		return "Regenschauer", []string{"regen"}
	case code >= 85 && code <= 86:
		return "Schneeschauer", []string{"schnee"}
	case code == 95:
		return "Gewitter", []string{"gewitter", "regen"}
	case code == 96:
		return "Gewitter mit leichtem Hagel", []string{"gewitter", "regen"}
	case code == 99:
		return "Gewitter mit starkem Hagel", []string{"gewitter", "regen"}
	default:
		return "unbekannt", nil
	}
}

// WeatherConditionLabels returns every condition label mapWeatherCode can
// produce. Stored conditions outside this set did not come from enrichment.
func WeatherConditionLabels() []string {
	seen := map[string]bool{}
	var labels []string
	for code := 0; code <= 99; code++ {
		label, _ := mapWeatherCode(code)
		if !seen[label] {
			seen[label] = true
			labels = append(labels, label)
		}
	}
	return labels
}

// BuildWeatherRequests constructs the 1–2 WeatherRequest values for an activity.
// When summit/midpoint lat/lng are provided (non-zero), they are used;
// otherwise falls back to start coordinates.
func BuildWeatherRequests(
	startLat, startLng float64,
	startedAt time.Time,
	elapsedSec int,
	minElevM, maxElevM *float64,
	summitLat, summitLng *float64, summitAlt float64,
	midLat, midLng, midMeanAlt float64,
	summitAt *time.Time, midAt *time.Time,
	prefs model.WeatherPrefs,
) []WeatherRequest {
	var minAlt, maxAlt float64
	if minElevM != nil {
		minAlt = *minElevM
	}
	if maxElevM != nil {
		maxAlt = *maxElevM
	}
	c := DetermineWeatherCase(elapsedSec, minAlt, maxAlt, prefs)

	startElevM := minAlt
	if minElevM == nil {
		startElevM = (minAlt + maxAlt) / 2
	}

	switch c {
	case CaseSingle:
		midTime := startedAt.Add(time.Duration(elapsedSec/2) * time.Second)
		meanElev := (minAlt + maxAlt) / 2
		lat, lng := startLat, startLng
		elev := meanElev
		if midLat != 0 || midLng != 0 {
			lat, lng, elev = midLat, midLng, midMeanAlt
		}
		if midAt != nil {
			midTime = *midAt
		}
		return []WeatherRequest{{
			ReadingType: "single",
			Lat:         lat, Lng: lng,
			ElevationM: elev,
			At:         midTime,
		}}

	case CaseMountain:
		label1 := fmt.Sprintf("▽ Start (%.0fm)", minAlt)
		label2 := fmt.Sprintf("▲ Berg (%.0fm)", maxAlt)
		sumLat, sumLng, sumAlt := startLat, startLng, maxAlt
		sumTime := startedAt.Add(time.Duration(elapsedSec/2) * time.Second)
		if summitLat != nil {
			sumLat, sumLng, sumAlt = *summitLat, *summitLng, summitAlt
		}
		if summitAt != nil {
			sumTime = *summitAt
		}
		return []WeatherRequest{
			{ReadingType: "start", Label: &label1, Lat: startLat, Lng: startLng, ElevationM: startElevM, At: startedAt},
			{ReadingType: "summit", Label: &label2, Lat: sumLat, Lng: sumLng, ElevationM: sumAlt, At: sumTime},
		}

	case CaseLong:
		label1 := "▲ Start"
		label2 := "⌀ Durchschnitt"
		midTime := startedAt.Add(time.Duration(elapsedSec/2) * time.Second)
		meanElev := (minAlt + maxAlt) / 2
		mLat, mLng, mElev := startLat, startLng, meanElev
		if midLat != 0 || midLng != 0 {
			mLat, mLng, mElev = midLat, midLng, midMeanAlt
		}
		if midAt != nil {
			midTime = *midAt
		}
		return []WeatherRequest{
			{ReadingType: "start", Label: &label1, Lat: startLat, Lng: startLng, ElevationM: startElevM, At: startedAt},
			{ReadingType: "midpoint", Label: &label2, Lat: mLat, Lng: mLng, ElevationM: mElev, At: midTime},
		}
	}
	return nil
}

// NeedsStreamRefinement reports whether an activity's weather should be re-fetched
// once streams are available.
func NeedsStreamRefinement(hasGPS bool, minElevM, maxElevM float64, elapsedSec int) bool {
	if !hasGPS || (minElevM == 0 && maxElevM == 0) {
		return false
	}
	c := DetermineWeatherCase(elapsedSec, minElevM, maxElevM, model.DefaultWeatherPrefs())
	return c == CaseMountain || c == CaseLong
}
