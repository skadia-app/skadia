package enrichment

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMapWeatherCodeUmlauts tests that weather codes return correct German umlauts
func TestMapWeatherCodeUmlauts(t *testing.T) {
	tests := []struct {
		code        int
		expectedTag string
		description string
	}{
		// Sunny conditions
		{0, "sonnig", "clear sky"},
		{1, "sonnig", "mostly clear"},

		// Cloudy conditions - CRITICAL: Umlauts must be correct
		{2, "bewölkt", "partly cloudy (must have ö)"},
		{3, "bewölkt", "overcast (must have ö)"},

		// Fog
		{45, "nebel", "foggy"},
		{48, "nebel", "foggy with rime"},

		// Rain variants
		{51, "regen", "light drizzle"},
		{61, "regen", "slight rain"},
		{63, "regen", "moderate rain"},

		// Snow variants
		{71, "schnee", "slight snow"},
		{73, "schnee", "moderate snow"},
		{77, "schnee", "snow grains"},

		// Showers
		{80, "regen", "rain showers"},
		{85, "schnee", "snow showers"},

		// Thunderstorm
		{95, "gewitter", "thunderstorm"},
		{99, "gewitter", "thunderstorm with hail"},
	}

	for _, tt := range tests {
		_, tags := mapWeatherCode(tt.code)
		if len(tags) == 0 {
			t.Errorf("%s (code %d): should return tags", tt.description, tt.code)
			continue
		}

		found := slices.Contains(tags, tt.expectedTag)
		if !found {
			t.Errorf("%s (code %d): expected tag '%s' not found in %v", tt.description, tt.code, tt.expectedTag, tags)
		}
	}
}

// TestMapWeatherCodeNoAsciiBrokenUmlauts tests that no broken ASCII umlauts are used
func TestMapWeatherCodeNoAsciiBrokenUmlauts(t *testing.T) {
	for code := 0; code <= 99; code++ {
		condition, tags := mapWeatherCode(code)
		if strings.Contains(strings.ToLower(condition), "ueberwiegend") {
			t.Errorf("code %d: found broken umlaut 'ueberwiegend' in condition '%s', should use 'überwiegend'", code, condition)
		}
		for _, tag := range tags {
			if strings.Contains(tag, "bewoelkt") {
				t.Errorf("code %d: found broken umlaut 'bewoelkt' in tag '%s', should use 'bewölkt'", code, tag)
			}
		}
	}
}

// TestWeatherTagConsistency tests that weather tags are consistent across all conditions
func TestWeatherTagConsistency(t *testing.T) {
	validTags := map[string]bool{
		"sonnig":   true,
		"bewölkt":  true,
		"regen":    true,
		"schnee":   true,
		"nebel":    true,
		"gewitter": true,
	}

	for code := 0; code <= 99; code++ {
		_, tags := mapWeatherCode(code)
		for _, tag := range tags {
			if !validTags[tag] {
				t.Errorf("code %d: unexpected tag '%s'", code, tag)
			}
		}
	}
}

// TestMapWeatherCodeReturnsCorrectConditions tests that conditions and tags align
func TestMapWeatherCodeReturnsCorrectConditions(t *testing.T) {
	tests := []struct {
		code              int
		expectedCondition string
		expectedAnyTag    string
	}{
		{0, "klar", "sonnig"},
		{1, "überwiegend klar", "sonnig"},
		{2, "teilweise bewölkt", "bewölkt"},
		{3, "bedeckt", "bewölkt"},
		{45, "Nebel", "nebel"},
		{48, "Nebel", "nebel"},
		{51, "Nieselregen", "regen"},
		{55, "Nieselregen", "regen"},
		{56, "gefrierender Nieselregen", "regen"},
		{57, "gefrierender Nieselregen", "regen"},
		{61, "Regen", "regen"},
		{65, "Regen", "regen"},
		{66, "gefrierender Regen", "regen"},
		{67, "gefrierender Regen", "regen"},
		{71, "Schneefall", "schnee"},
		{75, "Schneefall", "schnee"},
		{77, "Schneegriesel", "schnee"},
		{80, "Regenschauer", "regen"},
		{82, "Regenschauer", "regen"},
		{85, "Schneeschauer", "schnee"},
		{86, "Schneeschauer", "schnee"},
		{95, "Gewitter", "gewitter"},
		{96, "Gewitter mit leichtem Hagel", "gewitter"},
		{99, "Gewitter mit starkem Hagel", "gewitter"},
		{-1, "unbekannt", ""},
	}

	for _, tt := range tests {
		condition, tags := mapWeatherCode(tt.code)
		if condition != tt.expectedCondition {
			t.Errorf("code %d: expected condition '%s', got '%s'", tt.code, tt.expectedCondition, condition)
		}

		if tt.expectedAnyTag == "" {
			if len(tags) != 0 {
				t.Errorf("code %d: expected no tags, got %v", tt.code, tags)
			}
			continue
		}

		if len(tags) == 0 {
			t.Errorf("code %d: should return at least one tag", tt.code)
			continue
		}

		found := slices.Contains(tags, tt.expectedAnyTag)
		if !found {
			t.Errorf("code %d: expected tag '%s' not found in %v", tt.code, tt.expectedAnyTag, tags)
		}
	}
}

func TestWeatherConditionLabelsCoverEveryMappedCode(t *testing.T) {
	labels := WeatherConditionLabels()
	for code := 0; code <= 99; code++ {
		label, _ := mapWeatherCode(code)
		if !slices.Contains(labels, label) {
			t.Errorf("label %q of code %d missing from WeatherConditionLabels", label, code)
		}
	}
	if unknown, _ := mapWeatherCode(-1); !slices.Contains(labels, unknown) {
		t.Errorf("fallback label %q missing from WeatherConditionLabels", unknown)
	}
}

func TestWeatherReadingNullableHourlyValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hourly":{
			"time":["2030-01-03T08:00","2030-01-03T09:00","2030-01-03T10:00","2030-01-03T11:00"],
			"temperature_2m":[null,0,8], "relative_humidity_2m":[null,0,null,null],
			"weather_code":[null,0,null,0], "wind_speed_10m":[null,0,null,null],
			"apparent_temperature":[null,0,null,null], "wind_gusts_10m":[null,0,null,null],
			"precipitation":[null,0,null,null], "freezing_level_height":[null,0,null,null], "uv_index":[null,0,null,null]
		}}`))
	}))
	defer server.Close()
	for _, tc := range []struct {
		name string
		hour int
	}{
		{"empty hour", 8}, {"zero values", 9}, {"temperature only", 10}, {"code beyond temperature series", 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := WeatherRequest{ReadingType: "single", At: time.Date(2030, 1, 3, tc.hour, 0, 0, 0, time.UTC)}
			r, err := fetchSingle(t.Context(), server.Client(), server.URL, "test", req)
			if tc.hour == 8 {
				if err == nil || r != nil {
					t.Fatalf("expected no usable data, got %+v, %v", r, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.hour == 10 {
				if r.TempC == nil || *r.TempC != 8 || r.ApparentTempC != nil || r.Humidity != nil || r.WindSpeedMS != nil || r.WindGustsMS != nil ||
					r.PrecipitationMM != nil || r.FreezingLevelM != nil || r.UVIndex != nil || r.Condition != nil || len(r.Tags) != 0 {
					t.Fatalf("unexpected data for temperature only: %+v", r)
				}
				return
			}
			if r.Condition == nil || *r.Condition != "klar" || !slices.Equal(r.Tags, []string{"sonnig"}) {
				t.Fatalf("clear sky code lost: %+v", r)
			}
			if tc.hour == 11 {
				if r.TempC != nil {
					t.Fatalf("unexpected temperature: %+v", r)
				}
				return
			}
			if r.TempC == nil || *r.TempC != 0 || r.Humidity == nil || *r.Humidity != 0 || r.PrecipitationMM == nil || *r.PrecipitationMM != 0 {
				t.Fatalf("real zero measurements lost: %+v", r)
			}
		})
	}
}
