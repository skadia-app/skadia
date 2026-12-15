package main

import (
	"testing"
	"time"
)

func TestAPIWriteTimeoutDefaultSupportsLongLocalLLMStreams(t *testing.T) {
	if got := newAPIServer("", nil).WriteTimeout; got != 10*time.Minute {
		t.Fatalf("API write timeout = %s, want 10m", got)
	}
}
