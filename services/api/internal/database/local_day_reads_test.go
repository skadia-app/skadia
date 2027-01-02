package database

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func TestLocalDayReads(t *testing.T) {
	f := newVisibilityFixture(t)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), f.userID)
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	gear := insertGearForUsageTest(t, f.db, f.userID, "Bike")
	f.exec(t, "UPDATE gear SET is_retired=true,status='retired',retired_at='2025-12-31' WHERE id=$1", gear)
	f.day = day.Add(-time.Hour)
	east := f.activity(t, 1000)
	f.day = day.Add(time.Hour)
	west := f.activity(t, 2000)
	f.exec(t, "UPDATE activities SET timezone=CASE WHEN id=$1 THEN 'UTC+05:45' ELSE 'America/New_York' END, sport_type=CASE WHEN id=$1 THEN 'running' ELSE 'cycling' END WHERE user_id=$2", east, f.userID)
	rows, err := db.GetYearProgressionRolling(ctx, f.userID, "distance_m", 1, "day", OutingFilter{}, day, day.AddDate(0, 0, 1))
	if err != nil || len(rows) != 2 || rows[0].Value != 2000 || rows[1].Value != 1000 {
		t.Errorf("rolling = %+v, %v", rows, err)
	}
	bound := &SportStatsBound{Time: day, DateOnly: true}
	stats, err := db.GetSportTypeStats(ctx, f.userID, bound, bound)
	if err != nil || len(stats) != 1 || stats[0].SportType != "running" {
		t.Errorf("sports = %+v, %v", stats, err)
	}
	instant := &SportStatsBound{Time: day}
	stats, err = db.GetSportTypeStats(ctx, f.userID, instant, nil)
	if err != nil || len(stats) != 1 || stats[0].SportType != "cycling" {
		t.Errorf("sports after midnight UTC = %+v, %v", stats, err)
	}
	stats, err = db.GetSportTypeStats(ctx, f.userID, bound, instant)
	if err != nil || len(stats) != 1 || stats[0].SportType != "running" {
		t.Errorf("mixed bounds = %+v, %v", stats, err)
	}

	err = db.WithUserTx(ctx, f.userID, func(tx pgx.Tx) error {
		blocks, err := RuleGearBlocks(ctx, tx, f.userID, []string{east, west}, []string{gear}, nil)
		if err != nil {
			return err
		}
		for id, want := range map[string]GearBlock{east: GearRetired, west: ""} {
			candidate, err := readAutomaticCandidate(ctx, tx, f.userID, id, gear, false)
			if err != nil {
				return err
			}
			if got, ok := blocks[id][gear]; !ok || got != want || candidate.block(nil) != want {
				t.Errorf("preview %q, write %q, want %q", got, candidate.block(nil), want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRetirementDayOfLeg(t *testing.T) {
	f := newVisibilityFixture(t)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), f.userID)
	gear := insertGearForUsageTest(t, f.db, f.userID, "Bike")
	f.day = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	parent, leg, sibling := f.activity(t, 100), f.activity(t, 50), f.activity(t, 50)
	f.exec(t, "UPDATE activities SET sport_type='multisport', timezone=NULL WHERE id=$1", parent)
	f.exec(t, "UPDATE activities SET parent_id=$1, timezone=CASE WHEN id=$2 THEN 'Unknown/Zone' ELSE '-07:00' END WHERE id IN ($2,$3)", parent, leg, sibling)
	check := func(want GearBlock) {
		t.Helper()
		err := db.WithUserTx(ctx, f.userID, func(tx pgx.Tx) error {
			c, err := readAutomaticCandidate(ctx, tx, f.userID, leg, gear, false)
			if err == nil && c.block(nil) != want {
				t.Errorf("leg block = %q, want %q", c.block(nil), want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	f.exec(t, "UPDATE gear SET is_retired=true,status='retired',retired_at='2025-12-31' WHERE id=$1", gear)
	check("") // The sibling still has December 31.
	f.exec(t, "UPDATE activities SET timezone='UTC' WHERE id=$1", parent)
	check(GearRetired)
	f.exec(t, "UPDATE gear SET is_retired=NULL,retired_at=NULL WHERE id=$1", gear)
	check(GearRetired)
}
