package handler

import (
	"context"
	"testing"
)

func TestSingleWorker(t *testing.T) {
	var w singleWorker
	inline := func(run func(ctx context.Context)) { run(context.Background()) }
	runs := 0
	work := func(context.Context) {
		runs++
		if runs > 3 {
			t.Fatal("the work does not end")
		}
		// The first run sees a request that it no longer handles itself.
		if runs == 1 && w.request(inline, func(context.Context) { t.Error("second worker started") }) {
			t.Error("a second worker was accepted")
		}
	}
	if !w.request(inline, work) || runs != 2 {
		t.Fatalf("%d runs, want the work repeated once for the late request", runs)
	}
	if !w.request(inline, work) || runs != 3 {
		t.Fatalf("%d runs, want a new worker after the first has ended", runs)
	}

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	runs = 0
	w.request(func(run func(ctx context.Context)) { run(stopped) }, work)
	if runs != 1 {
		t.Fatalf("%d runs, want no repetition while the process stops", runs)
	}
}
