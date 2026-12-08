package enrichment

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestWindowEnrichmentStream(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	// Rows at -20, -10, 0, 0, 10, ..., 100, 110, 120.
	var raw []EnrichmentStreamPoint
	for _, s := range []int{-20, -10, 0, 0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110, 120} {
		raw = append(raw, EnrichmentStreamPoint{Time: at(s)})
	}
	src := func(start, end int, open bool) model.EffectiveStreamSources {
		s := model.EffectiveStreamSources{ActivityID: "a", StartedAt: at(start)}
		if !open {
			e := at(end)
			s.EndedAt = &e
		}
		return s
	}
	for _, c := range []struct {
		name         string
		src          model.EffectiveStreamSources
		first, count int // expected subslice of raw
	}{
		{"window inside the rows", src(0, 100, false), 2, 12},
		{"window bounds between rows", src(5, 95, false), 4, 9},
		{"open end", src(0, 0, true), 2, 14},
		{"window covers every row", src(-60, 600, false), 0, 16},
		{"zero-length window", src(50, 50, false), 0, 16},
		{"window ends before its start", src(50, 10, false), 0, 16},
		{"window after every row", src(1000, 2000, false), 0, 16},
		{"window between two rows", src(11, 19, false), 0, 16},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := windowEnrichmentStream(raw, c.src)
			if len(got) != c.count || (c.count > 0 && &got[0] != &raw[c.first]) {
				t.Fatalf("got %d rows from %v, want %d from row %d", len(got), got[0].Time.Sub(t0), c.count, c.first)
			}
		})
	}
	if got := windowEnrichmentStream(nil, src(0, 100, false)); len(got) != 0 {
		t.Fatalf("empty stream: %d rows", len(got))
	}
}
