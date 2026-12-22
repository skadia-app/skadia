package strava

import "testing"

func TestParseBool(t *testing.T) {
	tests := []struct {
		input string
		want  bool
		ok    bool
	}{
		{input: "true", want: true, ok: true},
		{input: "FALSE", want: false, ok: true},
		{input: "1.0", want: true, ok: true},
		{input: "0.0", want: false, ok: true},
		{input: "1,0", want: true, ok: true},
		{input: "0,0", want: false, ok: true},
		{input: "2.0", want: false, ok: false},
		{input: "ja", want: true, ok: true},
		{input: "nein", want: false, ok: true},
		{input: "", want: false, ok: false},
		{input: "maybe", want: false, ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, ok := parseBool(tt.input)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("parseBool(%q) = (%v, %v), want (%v, %v)", tt.input, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestParseNumber(t *testing.T) {
	tests := []struct {
		input string
		want  float64
		ok    bool
	}{
		{input: "0,125", want: 0.125, ok: true},
		{input: "-0,125", want: -0.125, ok: true},
		{input: "0,250", want: 0.25, ok: true},
		{input: "1000,125", want: 1000.125, ok: true},
		{input: "10,52", want: 10.52, ok: true},
		{input: "1,384", want: 1384, ok: true},
		{input: "-1,384", want: -1384, ok: true},
		{input: "1,234,567", want: 1234567, ok: true},
		{input: "1.234,56", want: 1234.56, ok: true},
		{input: "1,234.56", want: 1234.56, ok: true},
		{input: "4045.7", want: 4045.7, ok: true},
		{input: "", want: 0, ok: false},
		{input: "--", want: 0, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, ok := parseNumber(tt.input)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("parseNumber(%q) = (%v, %v), want (%v, %v)", tt.input, got, ok, tt.want, tt.ok)
			}
		})
	}
}
