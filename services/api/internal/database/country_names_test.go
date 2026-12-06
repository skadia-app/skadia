package database

import "testing"

func TestCountryNameMatchesCode(t *testing.T) {
	tests := []struct {
		name, code string
		want       bool
	}{
		{"Deutschland", "DE", true},
		{"Germany", "de", true},
		{"Schweiz/Suisse/Svizzera/Svizra", "CH", true},
		{"Civitas Vaticana - Città del Vaticano", "VA", true},
		{"नेपाल", "NP", true},
		{"Perú", "PE", true},
		{"Griechenland", "GR", true},
		{"Deutschland", "AT", false},
		{"San Marino", "IT", false},
		{"Italia", "SM", false},
		{"", "DE", false},
		{"Deutschland", "", false},
		{"Deutschland", "DEU", false},
	}
	for _, tc := range tests {
		if got := CountryNameMatchesCode(tc.name, tc.code); got != tc.want {
			t.Errorf("CountryNameMatchesCode(%q, %q) = %v, want %v", tc.name, tc.code, got, tc.want)
		}
	}
}

func TestSameCountryName(t *testing.T) {
	if !SameCountryName(" Österreich ", "österreich") {
		t.Error("SameCountryName should ignore case and whitespace")
	}
	if SameCountryName("", "") {
		t.Error("SameCountryName(empty, empty) = true, want false")
	}
	if SameCountryName("Italia", "Italien") {
		t.Error("SameCountryName(Italia, Italien) = true, want false")
	}
}
