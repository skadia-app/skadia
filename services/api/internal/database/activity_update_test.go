package database

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func activityEditTestDB(t *testing.T) (*DB, string, string) {
	t.Helper()
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users (id, username, email, registration_source)
		VALUES ($1, $2, $3, 'test')`, userID, "edit-"+userID[:8], userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID) })
	a, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		StartedAt: time.Date(2032, 3, 4, 5, 6, 7, 0, time.UTC), SportType: "running",
	})
	if err != nil {
		t.Fatal(err)
	}
	return db, userID, a.ID
}

func TestActivityEditPartialSportAndMetadata(t *testing.T) {
	db, user, id := activityEditTestDB(t)
	ctx := context.Background()
	before, after, err := db.UpdateActivityWithSnapshot(ctx, id, user, &model.ActivityUpdate{
		SubType: new("treadmill"), IsIndoor: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if before.SubType != nil || before.IsIndoor || after.SubType == nil || *after.SubType != "treadmill" ||
		!after.IsIndoor || !after.SportTypeIsManual {
		t.Fatal("subtype edit should preserve the before image and apply the indoor sport modifier")
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// Metadata edits only apply modifiers implied by the tuple. Returning
	// to the parsed sport clears the manual flag in the caller's transaction.
	_, err = db.UpdateActivityMetadataTx(ctx, tx, id, user, &model.ActivityUpdate{
		SubType: new("generic"), IsVirtual: new(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := getActivity(ctx, tx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.SportType != "running" || a.SubType != nil || a.SportTypeIsManual || a.IsVirtual {
		t.Fatal("metadata edit should restore the parsed tuple without changing unrelated modifiers")
	}
}

func TestActivityEditVirtualHeatmapAndGear(t *testing.T) {
	db, user, id := activityEditTestDB(t)
	ctx := context.Background()
	gearID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear (id, user_id, name, type, scope)
		VALUES ($1, $2, 'Test bike', 'bike', 'bike')`, gearID, user); err != nil {
		t.Fatal(err)
	}
	rawGear, err := json.Marshal(gearID)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(update model.ActivityUpdate) *model.Activity {
		t.Helper()
		a, err := db.UpdateActivity(ctx, id, user, &update)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := apply(model.ActivityUpdate{IsVirtual: new(true), GearID: rawGear})
	if !a.IsVirtual || !a.Counting.Excluded("heatmap") || a.GearID == nil || *a.GearID != gearID {
		t.Fatal("expected virtual activity to be excluded from the heatmap and assigned gear")
	}
	_, err = db.UpdateActivity(ctx, id, user, &model.ActivityUpdate{Counting: model.Counting{"heatmap": true}, GearID: json.RawMessage("null")})
	if !errors.Is(err, ErrVirtualHeatmapRequired) {
		t.Fatalf("virtual heatmap edit: %v", err)
	}
	a = apply(model.ActivityUpdate{IsVirtual: new(false), Counting: model.Counting{"heatmap": false}})
	if a.IsVirtual || !a.Counting.Excluded("heatmap") || a.GearID == nil || *a.GearID != gearID {
		t.Fatal("explicit heatmap exclusion and unchanged assignment should survive clearing virtual")
	}
	if a := apply(model.ActivityUpdate{GearID: json.RawMessage("null")}); a.GearID != nil {
		t.Fatal("explicit null did not clear the gear assignment")
	}
}

func TestActivityEditOmittedAndEmptyTags(t *testing.T) {
	const name = "Test label"
	for _, tc := range []struct {
		name            string
		initiallyLinked bool
		tags            []string
		linked          bool
	}{
		{"add once", false, []string{"", name, name}, true},
		{"omit", true, nil, true},
		{"clear", true, []string{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, user, id := activityEditTestDB(t)
			ctx := context.Background()
			tag, err := db.CreateTag(ctx, user, name, "#2468AC", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			applyAndCheck := func(update model.ActivityUpdate, wantLinked bool) {
				t.Helper()
				a, err := db.UpdateActivity(ctx, id, user, &update)
				if err != nil {
					t.Fatal(err)
				}
				var linked bool
				if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (
				SELECT FROM activity_tags WHERE activity_id = $1 AND tag_id = $2)`, id, tag.ID).Scan(&linked); err != nil {
					t.Fatal(err)
				}
				if linked != wantLinked || (wantLinked && (len(a.Tags) != 1 || a.Tags[0] != tag.Name)) ||
					(!wantLinked && len(a.Tags) != 0) {
					t.Fatalf("tags %v, linked %t, want linked %t", a.Tags, linked, wantLinked)
				}
			}
			if tc.initiallyLinked {
				applyAndCheck(model.ActivityUpdate{Tags: []string{tag.Name}}, true)
			}
			applyAndCheck(model.ActivityUpdate{Title: &tc.name, Tags: tc.tags}, tc.linked)
		})
	}
}

func TestActivityEditMetadataMissingSportRow(t *testing.T) {
	db, user, _ := activityEditTestDB(t)
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// A subtype alone needs the current sport. A missing row must not
	// turn into a validation error for an empty sport.
	_, err = db.UpdateActivityMetadataTx(ctx, tx, uuid.NewString(), user, &model.ActivityUpdate{SubType: new("treadmill")})
	if !errors.Is(err, ErrActivityNotFound) {
		t.Fatalf("missing activity: got %v, want ErrActivityNotFound", err)
	}
}

type activitySportReadErrorRow struct{ err error }

func (r activitySportReadErrorRow) Scan(...any) error { return r.err }

type activitySportReadErrorTx struct {
	pgx.Tx
	err error
}

func (tx activitySportReadErrorTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	// Fail only the sport lookup so a later metadata reload cannot mask a lost error.
	if strings.Contains(sql, "parsed_sport_type") {
		return activitySportReadErrorRow{tx.err}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func TestActivityEditMetadataSportReadError(t *testing.T) {
	db, user, id := activityEditTestDB(t)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	want := errors.New("sport lookup failed")
	failing := activitySportReadErrorTx{Tx: tx, err: want}
	_, err = db.UpdateActivityMetadataTx(ctx, failing, id, user, &model.ActivityUpdate{SubType: new("treadmill")})
	if !errors.Is(err, want) {
		t.Fatalf("sport lookup: got %v, want wrapped %v", err, want)
	}
}
