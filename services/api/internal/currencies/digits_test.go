package currencies

import (
	"strings"
	"testing"
)

func TestDigits(t *testing.T) {
	for code, want := range map[string]int{"EUR": 2, "CHF": 2, "JPY": 0, "ISK": 0, "KWD": 3, "TND": 3, "VES": 2} {
		if got := Digits(code); got != want {
			t.Errorf("%s has %d decimal places, want %d", code, got, want)
		}
	}
	for code := range strings.FieldsSeq(wholeOnly + " " + thousandth) {
		if !Known(code) {
			t.Errorf("%s is no known currency", code)
		}
	}
}
