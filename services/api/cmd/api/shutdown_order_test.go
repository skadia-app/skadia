package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func recordShutdown(drained bool) (*[]string, servingShutdown) {
	var steps []string
	return &steps, servingShutdown{
		stopHTTP: func(context.Context) error {
			steps = append(steps, "http")
			return nil
		},
		beginClosing: func(context.Context) { steps = append(steps, "begin") },
		drainJobs: func(time.Duration) bool {
			steps = append(steps, "drain")
			return drained
		},
		cancelQueries: func() { steps = append(steps, "cancel-queries") },
		finishClosing: func(_ context.Context, d bool) {
			if d {
				steps = append(steps, "finish-drained")
			} else {
				steps = append(steps, "finish")
			}
		},
	}
}

// The HTTP listener closes before the engine starts closing, so no handler
// can start a job whose worker row is deleted afterwards.
func TestStopServing_ClosesHTTPBeforeTheEngine(t *testing.T) {
	steps, s := recordShutdown(true)
	if !stopServing(s) {
		t.Fatal("stopServing reported not drained")
	}
	if want := []string{"http", "begin", "drain", "finish-drained"}; !slices.Equal(*steps, want) {
		t.Fatalf("steps = %v, want %v", *steps, want)
	}
}

func TestStopServing_CancelsQueriesWhenNotDrained(t *testing.T) {
	steps, s := recordShutdown(false)
	if stopServing(s) {
		t.Fatal("stopServing reported drained")
	}
	if want := []string{"http", "begin", "drain", "cancel-queries", "finish"}; !slices.Equal(*steps, want) {
		t.Fatalf("steps = %v, want %v", *steps, want)
	}
}

// main stops the API listener only through stopServing.
func TestMainStopsServingThroughStopServing(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	text := string(source)
	if !strings.Contains(text, "stopServing(servingShutdown{") || !strings.Contains(text, "stopHTTP:     srv.Shutdown,") {
		t.Fatal("main does not stop the API listener through stopServing")
	}
	if strings.Contains(text, "srv.Shutdown(") {
		t.Fatal("main calls srv.Shutdown outside stopServing")
	}
}
