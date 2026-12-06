package handler

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestValueCheckInputChanged(t *testing.T) {
	sub := "road"
	existing := model.Activity{SportType: "cycling", SubType: &sub}
	other, yes, no := "trail", true, false
	cases := []struct {
		name   string
		update model.ActivityUpdate
		want   bool
	}{
		{"empty", model.ActivityUpdate{}, false},
		{"same sport", model.ActivityUpdate{SportType: &existing.SportType}, false},
		{"sport", model.ActivityUpdate{SportType: &other}, true},
		{"sub type", model.ActivityUpdate{SubType: &other}, true},
		{"same sub type", model.ActivityUpdate{SubType: &sub}, false},
		{"indoor", model.ActivityUpdate{IsIndoor: &yes}, true},
		{"indoor unchanged", model.ActivityUpdate{IsIndoor: &no}, false},
		{"virtual", model.ActivityUpdate{IsVirtual: &yes}, true},
	}
	for _, c := range cases {
		if got := valueCheckInputChanged(c.update, existing); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
