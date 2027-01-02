package main

import (
	"context"
	"slices"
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

func (localNotices) Load(context.Context, time.Time, string) (geonotice.Loaded, error) {
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	return geonotice.Loaded{Entries: []geonotice.Entry{{
		ID:        "synthetic-notice",
		License:   geonotice.License{Name: "CC0 1.0", URI: "https://creativecommons.org/publicdomain/zero/1.0/"},
		Publisher: geonotice.Party{ID: "1", Name: "Synthetic publisher"},
		Notice: &geonotice.Notice{
			Kind: geonotice.KindClosure, Reason: geonotice.ReasonOther, Activities: []string{geonotice.ActivityAccess},
			Names: map[string]string{"en": "Synthetic closure"}, Descriptions: map[string]string{},
			From: start, Until: start.AddDate(200, 0, 0), Zone: "UTC", UpdatedAt: start,
			Areas: []geonotice.Area{{Geometry: orb.Point{11, 47}, Symbol: orb.Point{11, 47}}},
		},
	}}}, nil
}

// localReports is a source of one invented avalanche report.
type localReports struct{ terms geonotice.Terms }

func (localReports) Signal(context.Context, time.Time) (string, error) { return "local", nil }

func (l localReports) Load(context.Context, time.Time, string) (geonotice.Loaded, error) {
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	service := l.terms.Publishers[0]
	return geonotice.Loaded{Entries: []geonotice.Entry{{
		ID: service.ID + "/synthetic", License: l.terms.Licenses[0].License, Publisher: geonotice.Party{ID: service.ID, Name: service.Name},
		Notice: &geonotice.Notice{
			Kind: geonotice.KindAvalanche, Reason: geonotice.ReasonOther, Activities: []string{geonotice.ActivitySnow},
			Names: map[string]string{"en": "Synthetic report"}, Descriptions: map[string]string{},
			From: start, Until: start.AddDate(200, 0, 0), Zone: "UTC", UpdatedAt: start,
			Areas: []geonotice.Area{{
				Geometry: orb.Polygon{{{11, 47}, {12, 47}, {12, 48}, {11, 47}}}, Symbol: orb.Point{11.6, 47.2},
				Region: service.ID + "-synthetic", Names: map[string]string{"en": "Synthetic region"},
			}},
			Report: &geonotice.Report{Ratings: []geonotice.Rating{{Level: 2}}, Problems: []geonotice.Problem{}},
		},
	}}}, nil
}

type localWarnings struct{ terms geonotice.Terms }

func (l localWarnings) Fetch(context.Context, string) (geonotice.Snapshot, error) {
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	return geonotice.Snapshot{Produced: time.Now().UTC(), Entries: []geonotice.Entry{{
		ID: "synthetic-warning", License: l.terms.Licenses[0].License, Publisher: geonotice.Party{ID: l.terms.Key, Name: l.terms.Name},
		Notice: &geonotice.Notice{Kind: geonotice.KindWeather, Reason: geonotice.ReasonOther, Activities: []string{},
			Names: map[string]string{}, Descriptions: map[string]string{}, From: start, Until: start.AddDate(200, 0, 0), Zone: "UTC", UpdatedAt: start,
			Weather: &geonotice.Warning{Level: 2, Severity: "Moderate", Event: "Synthetic wind", Published: start, Language: "en"},
			Areas:   []geonotice.Area{{Geometry: orb.Polygon{{{11, 47}, {12, 47}, {12, 48}, {11, 47}}}, Elevation: &geonotice.Elevation{}}},
		},
	}}}, nil
}

// localNoticeTasks replaces geoNoticeTasks in a server that a test starts:
// the tasks ask no service, and run only when the test starts them.
func localNoticeTasks(maps *pgxpool.Pool) []tasks.Definition {
	var defs []tasks.Definition
	for _, s := range geoNoticeSources() {
		s.Feed = localNotices{}
		if s.Layer == geonotice.LayerAvalanche {
			s.Feed = localReports{s.Terms}
		}
		if s.Layer == geonotice.LayerWeather {
			s.Snapshot = localWarnings{s.Terms}
		}
		def := s.Task(maps)
		def.Builtin.RunAtStart = false
		defs = append(defs, def)
	}
	return defs
}

func TestGeoNoticeTasks(t *testing.T) {
	cat := tasks.NewCatalog()
	defs := geoNoticeTasks(nil)
	for i, source := range geoNoticeSources() {
		def := defs[i]
		cat.Register(def)
		// A source lasts longer than an evening, a report does not.
		every, least := time.Hour, 3*time.Hour
		if source.Layer == geonotice.LayerAvalanche {
			every, least = 15*time.Minute, 2*time.Hour
		}
		if source.Layer == geonotice.LayerWeather {
			every, least = 3*time.Minute, 9*time.Minute
		}
		if def.Hidden || def.Builtin == nil || !def.Builtin.RunAtStart || def.Builtin.Required || def.Builtin.Timing.IntervalSeconds != int(every.Seconds()) {
			t.Errorf("%s: want a visible task that runs at start and every %s and that admins can switch off: %+v", def.Key, every, def.Builtin)
		}
		if source.Layer == geonotice.LayerAvalanche && slices.Max(def.Retry) > every {
			t.Errorf("%s: a failure makes the next attempt wait for %s", def.Key, slices.Max(def.Retry))
		}
		var wait time.Duration
		for _, d := range def.Retry {
			wait += d
		}
		if wait < least {
			t.Errorf("%s: the retries end after %s, before a maintenance of a source is over", def.Key, wait)
		}
	}
	if len(cat.All()) != 6 {
		t.Errorf("%d sources have a task", len(cat.All()))
	}
}
