package database

import "testing"

func TestEscapeLikeLiteralText(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
	}{
		{"plain words", "Weekend tour", "Weekend tour"},
		{"underscore in a name", "sample_name", `sample\_name`},
		{"percent in a label", "Progress 100%", `Progress 100\%`},
		{"directory label", `Summer\Photos`, `Summer\\Photos`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EscapeLike(tc.text); got != tc.want {
				t.Errorf("literal search text = %q; want %q", got, tc.want)
			}
		})
	}
}
