package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestGetActivityReprocessInfoReturnsStoredSportState pins that the reprocess
// info carries the stored sport tuple, the parsed reference tuple and the
// modifier flags (electric, indoor, virtual, commute), so a re-parse without
// a sport can keep them.
func TestGetActivityReprocessInfoReturnsStoredSportState(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "rpi-"+userID[:8], "rpi-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	now := time.Now().UTC().Truncate(time.Second)
	typedID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, sub_type, parsed_sport_type, parsed_sub_type,
			started_at, ended_at, is_indoor, is_electric, is_virtual, is_commute, has_gps,
			original_file_format, original_filename)
		VALUES ($1, $2, 'typed', 'cycling', 'mountain', 'cycling', 'mountain',
			$3, $4, false, true, true, true, true, 'gpx', 'synthetic.gpx')
	`, typedID, userID, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("insert typed activity: %v", err)
	}
	bareID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, started_at, ended_at,
			is_indoor, is_electric, is_virtual, is_commute, has_gps)
		VALUES ($1, $2, 'bare', 'running', $3, $4, true, false, false, false, false)
	`, bareID, userID, now.Add(2*time.Hour), now.Add(3*time.Hour)); err != nil {
		t.Fatalf("insert bare activity: %v", err)
	}

	db := &DB{Pool: pool}

	info, err := db.GetActivityReprocessInfo(ctx, typedID)
	if err != nil || info == nil {
		t.Fatalf("GetActivityReprocessInfo(typed) = %v, %v", info, err)
	}
	if info.SportType != "cycling" || info.SubType != "mountain" {
		t.Errorf("stored tuple = (%q, %q), want (cycling, mountain)", info.SportType, info.SubType)
	}
	if info.ParsedSportType != "cycling" || info.ParsedSubType != "mountain" {
		t.Errorf("parsed tuple = (%q, %q), want (cycling, mountain)", info.ParsedSportType, info.ParsedSubType)
	}
	if !info.IsElectric || !info.IsVirtual || info.IsIndoor || !info.IsCommute {
		t.Errorf("modifiers electric=%v virtual=%v indoor=%v commute=%v, want true true false true",
			info.IsElectric, info.IsVirtual, info.IsIndoor, info.IsCommute)
	}
	if info.FileFormat != "gpx" || info.OriginalFilename != "synthetic.gpx" || info.UserID != userID {
		t.Errorf("file info = (%q, %q, %q), want (gpx, synthetic.gpx, %s)", info.FileFormat, info.OriginalFilename, info.UserID, userID)
	}

	bare, err := db.GetActivityReprocessInfo(ctx, bareID)
	if err != nil || bare == nil {
		t.Fatalf("GetActivityReprocessInfo(bare) = %v, %v", bare, err)
	}
	if bare.SportType != "running" || bare.SubType != "" || bare.ParsedSportType != "" || bare.ParsedSubType != "" {
		t.Errorf("bare tuples = (%q, %q) / (%q, %q), want (running, \"\") / (\"\", \"\")",
			bare.SportType, bare.SubType, bare.ParsedSportType, bare.ParsedSubType)
	}
	if !bare.IsIndoor || bare.IsCommute {
		t.Errorf("bare indoor=%v commute=%v, want true false", bare.IsIndoor, bare.IsCommute)
	}

	// A leg is linked through its recording.
	if info.PlatformLinked || bare.PlatformLinked {
		t.Error("activities without a service ID count as linked")
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET garmin_activity_id = 970001, sport_type = 'multisport', sub_type = NULL WHERE id = $1`, typedID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, typedID, bareID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{typedID, bareID} {
		if info, err := db.GetActivityReprocessInfo(ctx, id); err != nil || !info.PlatformLinked {
			t.Errorf("GetActivityReprocessInfo(%s) = %+v, %v, want it linked", id, info, err)
		}
	}
}
