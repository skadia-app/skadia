//go:build live

package geonotice

import (
	"context"
	"testing"
	"time"
)

// The weekly map workflow must read the real stock with the same profile,
// license, geometry and time checks as a full load.
func TestDWDLive(t *testing.T) {
	s := WeatherWarnings()[0]
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	snap, err := s.Snapshot.Fetch(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := (reservation{}).validate(snap, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.snapshotStock(snap); err != nil {
		t.Fatal(err)
	}
}
