package rules

import (
	"strings"
	"testing"
)

func TestTitleFragmentBoundaries(t *testing.T) {
	for _, tc := range []struct{ field, current, part, want string }{
		{"prepend_title", "Radweg", "Rad", "Rad Radweg"},
		{"prepend_title", "Rad: Tour", "Rad", "Rad: Tour"},
		{"prepend_title", "[Rad]Tour", "[Rad]", "[Rad]Tour"},
		{"append_title", "Stadtrad", "rad", "Stadtrad rad"},
		{"append_title", "Tour|Rad", "Rad", "Tour|Rad"},
		{"append_title", "Tour/Rad", "/Rad", "Tour/Rad"},
		{"append_title", "Rad", "Rad", "Rad"},
	} {
		edit := TextEdit{Text: tc.part}
		got, _ := edit.Resolve(tc.field, tc.current, false)
		if got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
		if again, reason := edit.Resolve(tc.field, got, false); again != got || reason != "unchanged" {
			t.Fatalf("repeated %q: %q %s", got, again, reason)
		}
	}
	for _, field := range []string{"prepend_title", "append_title"} {
		edit := TextEdit{Text: "Ride"}
		got, _ := edit.Resolve(field, strings.Repeat("ü", 255), false)
		if len([]rune(got)) != 255 {
			t.Fatal(got)
		}
		if again, _ := edit.Resolve(field, got, false); again != got {
			t.Fatal("unstable truncation")
		}
	}
}
