package tasks

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/skadia-app/skadia/services/api/internal/observability"
)

func instanceFailureEngine(now func() time.Time) *Engine {
	return &Engine{
		now:           now,
		metrics:       observability.NewTaskMetrics(prometheus.NewRegistry()),
		instFailRowAt: make(map[string]time.Time),
	}
}

func instanceFailureCount(t *testing.T, e *Engine, key string) float64 {
	t.Helper()
	var m dto.Metric
	if err := e.metrics.InstanceRunFailures.WithLabelValues(key).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

func TestInstanceFailureUsesPanicClassification(t *testing.T) {
	e := instanceFailureEngine(time.Now)
	def := &Definition{Key: "fixture.panic", Run: func(context.Context, RunContext) error {
		panic("synthetic maintenance panic")
	}}
	var recorded []string
	e.runInstanceWithRecorder(context.Background(), def, func(text string) error {
		recorded = append(recorded, text)
		return nil
	})
	if !slices.Equal(recorded, []string{"panic"}) {
		t.Fatalf("recorded failures = %q, want [panic]", recorded)
	}
}

func TestInstanceFailureRetriesRecordingAndThrottlesSuccess(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := instanceFailureEngine(func() time.Time { return now })
	def := &Definition{Key: "fixture.failed", Run: func(context.Context, RunContext) error {
		return errors.New("synthetic maintenance failure")
	}}
	var attempted, recorded []string
	record := func(text string) error {
		attempted = append(attempted, text)
		if len(attempted) == 1 {
			return errors.New("synthetic persistence failure")
		}
		recorded = append(recorded, text)
		return nil
	}
	run := func() { e.runInstanceWithRecorder(context.Background(), def, record) }
	run()
	now = now.Add(time.Second)
	run()
	if !slices.Equal(recorded, []string{"synthetic maintenance failure"}) || len(attempted) != 2 {
		t.Fatalf("attempted = %q, recorded = %q, want one saved failure after two attempts", attempted, recorded)
	}
	now = now.Add(time.Hour - time.Nanosecond)
	run()
	if len(attempted) != 2 {
		t.Fatalf("attempted = %q, want throttle until a full hour after success", attempted)
	}
	now = now.Add(time.Nanosecond)
	run()
	if len(attempted) != 3 || len(recorded) != 2 {
		t.Fatalf("attempted = %q, recorded = %q, want a new failure after a full hour", attempted, recorded)
	}
	if n := instanceFailureCount(t, e, def.Key); n != 4 {
		t.Fatalf("failed run metric = %v, want 4 (including throttled runs)", n)
	}
}

func TestInstanceFailureDoesNotRecordSuccessOrSkip(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "skip", err: &SkippedError{Reason: "synthetic skip"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := instanceFailureEngine(time.Now)
			def := &Definition{Key: "fixture." + tc.name, Run: func(context.Context, RunContext) error { return tc.err }}
			e.runInstanceWithRecorder(context.Background(), def, func(text string) error {
				t.Fatalf("unexpected recorded failure %q", text)
				return nil
			})
			if n := instanceFailureCount(t, e, def.Key); n != 0 {
				t.Fatalf("failed run metric = %v, want 0", n)
			}
		})
	}
}
