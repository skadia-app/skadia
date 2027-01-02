package database

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/phototour"
)

// longestPhotoRecording bounds the search for the tours of a photo. The index
// only knows when an activity started, so without a bound each search would read
// all earlier activities of the account. Nothing that lasts longer is found.
const longestPhotoRecording = 366 * 24 * time.Hour

// photoActivitySQL are the columns of an activity a that scanPhotoActivity reads.
var photoActivitySQL = `a.id::text, ` + ActivityDisplayTitleSQL("a") + `, COALESCE(a.timezone, ''),
	a.started_at, ` + activitytime.StoredEndSQL + `, a.has_gps, a.is_virtual OR a.is_indoor,
	EXISTS (SELECT 1 FROM activity_photos p WHERE p.activity_id = a.id)`

func scanPhotoActivity(row pgx.Row, more ...any) (phototour.Activity, error) {
	var a phototour.Activity
	err := row.Scan(append(more, &a.ID, &a.Title, &a.TimeZone, &a.Window.Start, &a.Window.End, &a.HasTrack, &a.PlaceUnknown, &a.HasPhotos)...)
	return a, err
}

// PhotoActivityTour returns an activity of the user as a tour of its own, also
// one that is not shown, or ErrActivityNotFound.
func (db *DB) PhotoActivityTour(ctx context.Context, userID, activityID string) (phototour.Tour, error) {
	var tour phototour.Tour
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		activity, err := scanPhotoActivity(tx.QueryRow(ctx,
			`SELECT `+photoActivitySQL+` FROM activities a WHERE a.id = $1 AND a.user_id = $2`, activityID, userID))
		if err != nil {
			return err
		}
		zone, err := ReadAccountTimeZone(ctx, tx, userID)
		if err != nil {
			return err
		}
		tour = phototour.New(activityID, []phototour.Recording{{Activity: activity}}, zone)
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return phototour.Tour{}, ErrActivityNotFound
	}
	if err != nil {
		return phototour.Tour{}, fmt.Errorf("get activity of a photo: %w", err)
	}
	return tour, nil
}

// PhotoToursDuring returns the tours of the user with a recording that was on
// at some time in the period.
func (db *DB) PhotoToursDuring(ctx context.Context, userID string, period phototour.Range) ([]phototour.Tour, error) {
	started := phototour.Range{From: period.From.Add(-longestPhotoRecording), Until: period.Until}
	return db.photoToursStarted(ctx, userID, &period.From, started)
}

// PhotoToursStarted returns the tours of the user with a recording that started
// in one of the periods.
func (db *DB) PhotoToursStarted(ctx context.Context, userID string, periods ...phototour.Range) ([]phototour.Tour, error) {
	return db.photoToursStarted(ctx, userID, nil, periods...)
}

// photoStartedOutingsSQL finds recordings by their start, which the index knows,
// and only then asks for their outings. A leg does not count on its own.
const photoStartedOutingsSQL = `
	SELECT DISTINCT c.outing_id::text FROM activities a
	CROSS JOIN LATERAL (
		SELECT c.outing_id FROM skadia_activity_contributions c
		WHERE c.activity_id = a.id AND c.top_id = a.id AND c.user_id IS NOT DISTINCT FROM $1::uuid
		OFFSET 0
	) c
	WHERE a.user_id = $1 AND a.started_at BETWEEN $2 AND $3
	  AND ($4::timestamptz IS NULL OR ` + activitytime.StoredEndSQL + ` >= $4)`

func (db *DB) photoToursStarted(ctx context.Context, userID string, notEndedBefore *time.Time, periods ...phototour.Range) ([]phototour.Tour, error) {
	var tours []phototour.Tour
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var outings []string
		for _, period := range periods {
			rows, err := tx.Query(ctx, photoStartedOutingsSQL, userID, period.From, period.Until, notEndedBefore)
			if err != nil {
				return err
			}
			found, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			outings = append(outings, found...)
		}
		slices.Sort(outings)
		outings = slices.Compact(outings)
		byOuting, err := loadPhotoTours(ctx, tx, userID, outings)
		for _, id := range outings {
			if tour, ok := byOuting[id]; ok {
				tours = append(tours, tour)
			}
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("find tours of a photo: %w", err)
	}
	return tours, nil
}

// PhotoToursOf returns the tours that the activities belong to today, keyed by
// the IDs as given. The hidden source of a merge belongs to the tour of its
// result. What is no UUID or not an activity of the user is left out.
func (db *DB) PhotoToursOf(ctx context.Context, userID string, activityIDs []string) (map[string]phototour.Tour, error) {
	given := make(map[string]string, len(activityIDs)) // the ID as the database writes it
	for _, id := range activityIDs {
		if parsed, err := uuid.Parse(id); err == nil {
			given[id] = parsed.String()
		}
	}
	tours := make(map[string]phototour.Tour, len(given))
	if len(given) == 0 {
		return tours, nil
	}
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		outings, err := photoOutings(ctx, tx, userID, slices.Collect(maps.Values(given)))
		if err != nil {
			return err
		}
		byOuting, err := loadPhotoTours(ctx, tx, userID, slices.Collect(maps.Values(outings)))
		if err != nil {
			return err
		}
		for id, stored := range given {
			if tour, ok := byOuting[outings[stored]]; ok {
				tours[id] = tour
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("find tours of activities: %w", err)
	}
	return tours, nil
}

// photoOutings returns the outing of each activity of the user, for the hidden
// source of a merge that of the result.
func photoOutings(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) (map[string]string, error) {
	rows, err := tx.Query(ctx, `
		WITH RECURSIVE reached AS (
			SELECT id AS given, id FROM unnest($2::uuid[]) id
			UNION
			SELECT reached.given, m.merged_id FROM reached
			JOIN activities a ON a.id = reached.id AND a.user_id = $1
			JOIN activity_fusion_memberships m ON m.source_id IN (a.id, a.parent_id) AND m.user_id = $1
			WHERE NOT EXISTS (SELECT 1 FROM skadia_activity_recordings r
			                  WHERE r.activity_id = a.id AND r.user_id IS NOT DISTINCT FROM $1::uuid)
		)
		SELECT DISTINCT ON (reached.given) reached.given::text, c.outing_id::text FROM reached
		CROSS JOIN LATERAL (
			SELECT c.outing_id FROM skadia_activity_contributions c
			WHERE c.activity_id = reached.id AND c.user_id IS NOT DISTINCT FROM $1::uuid
			OFFSET 0
		) c
		ORDER BY reached.given, c.outing_id`, userID, activityIDs)
	if err != nil {
		return nil, err
	}
	outings := make(map[string]string, len(activityIDs))
	var id, outing string
	_, err = pgx.ForEachRow(rows, []any{&id, &outing}, func() error {
		outings[id] = outing
		return nil
	})
	return outings, err
}

// loadPhotoTours returns the tours with the outing IDs of the view
// skadia_activity_contributions, as far as something of them is shown.
func loadPhotoTours(ctx context.Context, tx pgx.Tx, userID string, outingIDs []string) (map[string]phototour.Tour, error) {
	if len(outingIDs) == 0 {
		return nil, nil
	}
	accountZone, err := ReadAccountTimeZone(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		WITH own AS MATERIALIZED (
			SELECT id AS outing_id, user_id FROM activities WHERE id = ANY($2::uuid[]) AND user_id = $1
		), `+outingRecordingCandidatesSQL+`
		SELECT c.outing_id::text, c.top_id::text, `+photoActivitySQL+`
		FROM candidates
		CROSS JOIN LATERAL (
			SELECT c.outing_id, c.top_id FROM skadia_activity_contributions c
			WHERE c.activity_id = candidates.id AND c.outing_id = ANY($2::uuid[]) AND c.user_id IS NOT DISTINCT FROM $1::uuid
			OFFSET 0
		) c
		JOIN activities a ON a.id = candidates.id AND a.user_id = $1`, userID, outingIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type key struct{ outing, top string }
	recordings, legs := map[key]phototour.Recording{}, map[key][]phototour.Activity{}
	for rows.Next() {
		var of key
		activity, err := scanPhotoActivity(rows, &of.outing, &of.top)
		if err != nil {
			return nil, err
		}
		if activity.ID == of.top {
			recordings[of] = phototour.Recording{Activity: activity}
		} else {
			legs[of] = append(legs[of], activity)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	byOuting := map[string][]phototour.Recording{}
	for of, recording := range recordings {
		recording.Legs = legs[of]
		byOuting[of.outing] = append(byOuting[of.outing], recording)
	}
	tours := make(map[string]phototour.Tour, len(byOuting))
	for outing, recordings := range byOuting {
		tours[outing] = phototour.New(outing, recordings, accountZone)
	}
	return tours, nil
}
