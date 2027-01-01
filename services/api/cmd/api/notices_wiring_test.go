package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geonotice"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// localNotices is a source of one invented notice.
type localNotices struct{}

func (localNotices) Signal(context.Context, time.Time) (string, error) { return "local", nil }

func (localNotices) Load(context.Context, time.Time) ([]geonotice.Entry, error) {
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	return []geonotice.Entry{{
		ID:        "synthetic-notice",
		License:   geonotice.License{Name: "CC0 1.0", URI: "https://creativecommons.org/publicdomain/zero/1.0/"},
		Publisher: geonotice.Party{ID: "1", Name: "Synthetic publisher"},
		Notice: &geonotice.Notice{
			Kind: geonotice.KindClosure, Reason: geonotice.ReasonOther, Activities: []string{geonotice.ActivityAccess},
			Names: map[string]string{"en": "Synthetic closure"}, Descriptions: map[string]string{},
			From: start, Until: start.AddDate(200, 0, 0), Zone: "UTC", UpdatedAt: start,
			Areas: []geonotice.Area{{Geometry: orb.Point{11, 47}, Symbol: orb.Point{11, 47}}},
		},
	}}, nil
}

// localNoticeTasks replaces geoNoticeTasks in a server that a test starts:
// the tasks ask no service, and run only when the test starts them.
func localNoticeTasks(maps *pgxpool.Pool) []tasks.Definition {
	var defs []tasks.Definition
	for _, s := range geoNoticeSources() {
		s.Feed = localNotices{}
		def := s.Task(maps)
		def.Builtin.RunAtStart = false
		defs = append(defs, def)
	}
	return defs
}

func TestGeoNoticeTasks(t *testing.T) {
	cat := tasks.NewCatalog()
	for _, def := range geoNoticeTasks(nil) {
		cat.Register(def)
		if def.Hidden || def.Builtin == nil || !def.Builtin.RunAtStart || def.Builtin.Required || def.Builtin.Timing.IntervalSeconds != 3600 {
			t.Errorf("%s: want a visible hourly task that runs at start and that admins can switch off: %+v", def.Key, def.Builtin)
		}
		var wait time.Duration
		for _, d := range def.Retry {
			wait += d
		}
		if wait < 3*time.Hour {
			t.Errorf("%s: the retries end after %s, before a maintenance of a source is over", def.Key, wait)
		}
	}
	if len(cat.All()) == 0 {
		t.Error("no source has a task")
	}
}
