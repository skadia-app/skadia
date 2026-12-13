package model

import "testing"

func TestNormalizeHexColor(t *testing.T) {
	valid := map[string]string{
		"#6366F1":   "#6366F1",
		"#a1b2c3":   "#a1b2c3",
		"#fff":      "#ffffff",
		"#F0a":      "#FF00aa",
		" #123456 ": "#123456",
	}
	for in, want := range valid {
		got, ok := NormalizeHexColor(in)
		if !ok || got != want {
			t.Errorf("NormalizeHexColor(%q) = %q, %v; want %q, true", in, got, ok, want)
		}
	}
	invalid := []string{
		"",
		"red",
		"#12",
		"#1234",
		"#12345",
		"#1234567",
		"#11223344",
		"123456",
		"#12345g",
		"#123;x",
		"#123456;background-image:url(https://example.invalid/x)",
		"red;background:url(x)",
		"rgb(1,2,3)",
		"var(--x)",
		"#１２３",
	}
	for _, in := range invalid {
		if got, ok := NormalizeHexColor(in); ok {
			t.Errorf("NormalizeHexColor(%q) = %q, true; want rejected", in, got)
		}
	}
}
