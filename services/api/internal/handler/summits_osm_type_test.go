package handler

import "testing"

func TestParseSummitOSMType(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "", true}, // no parameter: any type (clients that only send the id)
		{"unknown", "unknown", true},
		{"N", "N", true},
		{"W", "W", true},
		{"R", "R", true},
		{"n", "", false},
		{"node", "", false},
		{"X", "", false},
	} {
		got, ok := parseSummitOSMType(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseSummitOSMType(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
