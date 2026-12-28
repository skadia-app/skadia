package database

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopMountingPositionInput(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	at, end := start.AddDate(0, 1, 0), start.AddDate(0, 2, 0)
	s := workshopSnapshot{
		takeover: &start,
		byTarget: map[workshop.Target]WorkshopItem{
			workshopPart("lever"): {Review: workshop.ReviewConfirmed},
			workshopPart("bar"):   {Review: workshop.ReviewConfirmed},
		},
	}
	change := WorkshopChange{
		Kind: workshopMounting, At: at, Target: WorkshopRef{Kind: workshop.PartTarget, ID: "lever"},
		Data: json.RawMessage(`{"mounting":{"start":"2026-01-02T00:00:00Z","parentId":"bar","until":"2026-03-02T00:00:00Z",
			"bikePosition":"shift_lever_right","positionReason":"precision"}}`),
	}
	m, err := s.statedMounting(change)
	if err != nil || m.Start != start || m.From != at || m.Until != end || m.Slot != "" || m.ParentID != "bar" ||
		m.BikePosition != workshop.BikeRight || m.PositionReason != "precision" {
		t.Fatalf("mounting %+v, %v", m, err)
	}
	delete(s.byTarget, workshopPart("bar"))
	if _, err := s.statedMounting(change); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("unavailable assembly: %v", err)
	}
}
