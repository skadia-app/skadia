package handler

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestBestEffortGroupingInputChanged(t *testing.T) {
	before := model.Activity{SportType: "running", SubType: new("trail")}
	for _, tc := range []struct {
		name   string
		change func(*model.Activity)
		want   bool
	}{
		{"sport", func(a *model.Activity) { a.SportType = "cycling" }, true},
		{"subtype", func(a *model.Activity) { a.SubType = new("treadmill") }, true},
		{"indoor", func(a *model.Activity) { a.IsIndoor = true }, true},
		{"virtual", func(a *model.Activity) { a.IsVirtual = true }, true},
		{"electric", func(a *model.Activity) { a.IsElectric = true }, true},
		{"excluded", func(a *model.Activity) { a.Counting = model.Counting{"records": false} }, false},
		{"title", func(a *model.Activity) { a.Title = new("New title") }, false},
		{"equivalent", func(a *model.Activity) { a.SubType = new("trail") }, false},
	} {
		after := before
		tc.change(&after)
		if got := activitysync.BestEffortInputChanged(&before, &after); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
