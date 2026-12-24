package database

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A part deleted between the check of its owner and the insert is missing,
// not a failure.
func TestCreateServiceIntervalOnDeletedPart(t *testing.T) {
	db := mapLayerTestDB(t)
	_, err := db.createLegacyServiceInterval(t.Context(), uuid.NewString(), &model.GearServiceIntervalCreate{Name: "Clean", MetricKey: "distance_m", IntervalValue: 1})
	if !errors.Is(err, ErrComponentNotFound) {
		t.Fatalf("error %v, want %v", err, ErrComponentNotFound)
	}
}

// TestServiceIntervalCRUD exercises create/list/update/delete for service intervals
// and verifies ownership enforcement.
func TestServiceIntervalCRUD(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()

	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "CRUD Bike")
	componentID := insertComponentForUsageTest(t, db, gearID, "Kette")

	// --- Create ---
	isRecurring := true
	created, err := db.CreateServiceInterval(ctx, componentID, &model.GearServiceIntervalCreate{
		Name:          "Ölwechsel",
		MetricKey:     "distance_m",
		IntervalValue: 2000,
		IsRecurring:   &isRecurring,
	})
	if err != nil {
		t.Fatalf("CreateServiceInterval: %v", err)
	}
	if created == nil {
		t.Fatal("CreateServiceInterval returned nil")
	}
	if created.Name != "Ölwechsel" {
		t.Fatalf("name = %q, want Ölwechsel", created.Name)
	}
	if created.MetricKey != "distance_m" {
		t.Fatalf("metric_key = %q, want distance_m", created.MetricKey)
	}
	if created.IntervalValue != 2000 {
		t.Fatalf("interval_value = %v, want 2000", created.IntervalValue)
	}

	// --- List ---
	intervals, err := db.ListServiceIntervals(ctx, userID, componentID)
	if err != nil {
		t.Fatalf("ListServiceIntervals: %v", err)
	}
	if len(intervals) != 1 {
		t.Fatalf("len = %d, want 1", len(intervals))
	}
	if intervals[0].ID != created.ID {
		t.Fatalf("id mismatch: got %q want %q", intervals[0].ID, created.ID)
	}

	// The use since the last service is the one the reminders evaluate.
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET total_distance_m=1900 WHERE id=$1`, componentID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_service_intervals SET last_service_metric_value=100 WHERE id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	alerts, err := db.GetMaintenanceAlerts(ctx, userID, "")
	if err != nil || len(alerts) != 1 {
		t.Fatalf("alerts %+v: %v", alerts, err)
	}
	if intervals, err = db.ListServiceIntervals(ctx, userID, componentID); err != nil ||
		intervals[0].CurrentValue == nil || *intervals[0].CurrentValue != 1800 || alerts[0].CurrentValue != 1800 {
		t.Fatalf("progress %+v, alerts %+v: %v", intervals, alerts, err)
	}

	// --- Update ---
	newValue := 3000.0
	updated, err := db.UpdateServiceInterval(ctx, userID, created.ID, &model.GearServiceIntervalUpdate{
		IntervalValue: &newValue,
	})
	if err != nil {
		t.Fatalf("UpdateServiceInterval: %v", err)
	}
	if updated == nil {
		t.Fatal("UpdateServiceInterval returned nil")
	}
	if updated.IntervalValue != 3000 {
		t.Fatalf("interval_value after update = %v, want 3000", updated.IntervalValue)
	}

	// --- Ownership check ---
	otherUserID := insertTestUser(t, db)
	if got, err := db.UpdateServiceInterval(ctx, otherUserID, created.ID, &model.GearServiceIntervalUpdate{IntervalValue: &newValue}); got != nil || err != nil {
		t.Fatalf("update for the wrong user: %+v %v", got, err)
	}
	if err := db.DeleteServiceInterval(ctx, otherUserID, created.ID); !errors.Is(err, ErrServiceEventNotFound) {
		t.Fatalf("delete for the wrong user: %v", err)
	}

	// --- Delete ---
	if err := db.DeleteServiceInterval(ctx, userID, created.ID); err != nil {
		t.Fatalf("DeleteServiceInterval: %v", err)
	}
	intervals, err = db.ListServiceIntervals(ctx, userID, componentID)
	if err != nil {
		t.Fatalf("ListServiceIntervals after delete: %v", err)
	}
	if len(intervals) != 0 {
		t.Fatalf("expected 0 intervals after delete, got %d", len(intervals))
	}
}

// TestServiceIntervalCreateUnsupportedMetric verifies that an invalid metric_key is rejected.
func TestServiceIntervalCreateUnsupportedMetric(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()

	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Bad Metric Bike")
	componentID := insertComponentForUsageTest(t, db, gearID, "Rahmen")

	_, err := db.CreateServiceInterval(ctx, componentID, &model.GearServiceIntervalCreate{
		Name:          "Ungültiger Test",
		MetricKey:     "net_ascent_m", // valid usage metric but not a service metric
		IntervalValue: 100,
	})
	if err == nil {
		t.Fatal("expected error for unsupported service metric, got nil")
	}
}
