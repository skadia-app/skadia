package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CombinedActivityTrack is a stored child track with its original place in the
// multisport group. Missing tracks do not renumber the remaining children.
type CombinedActivityTrack struct {
	ActivityID string
	SportType  string
	Title      string
	ChildIndex int
	Geometry   json.RawMessage
}

// GetOwnedCombinedTracks reads a multisport parent's children and full tracks
// under one account binding, without loading display-title settings.
func (db *DB) GetOwnedCombinedTracks(ctx context.Context, userID, activityID string) ([]CombinedActivityTrack, error) {
	var tracks []CombinedActivityTrack
	parentFound := false
	err := db.withRequestTx(ctx, userID, func(tx pgx.Tx, accountID string) error {
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.activities
            WHERE id = $1 AND user_id = $2 AND sport_type = 'multisport')`, activityID, accountID).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			return ErrActivityNotFound
		}
		parentFound = true
		children, err := combinedTrackChildren(ctx, tx, activityID, accountID)
		if err != nil {
			return fmt.Errorf("load children: %w", err)
		}
		tracks, err = combinedChildTracks(ctx, tx, children)
		return err
	})
	if err != nil {
		// After locating the owner, failures including the outer commit are
		// read errors, not an indication that the parent is missing.
		if parentFound {
			err = fmt.Errorf("%w: %w", ErrActivityDetailRead, err)
		}
		return nil, err
	}
	return tracks, nil
}

type combinedTrackChild struct {
	ID        string
	SportType string
	Title     string
}

func combinedChildTracks(ctx context.Context, tx pgx.Tx, children []combinedTrackChild) ([]CombinedActivityTrack, error) {
	tracks := make([]CombinedActivityTrack, 0, len(children))
	for i, child := range children {
		geometry, err := readCombinedTrackGeometry(ctx, tx, child.ID)
		if err != nil {
			return nil, err
		}
		if len(geometry) != 0 {
			tracks = append(tracks, CombinedActivityTrack{
				ActivityID: child.ID, SportType: child.SportType, Title: child.Title,
				ChildIndex: i, Geometry: geometry,
			})
		}
	}
	return tracks, nil
}

func readCombinedTrackGeometry(ctx context.Context, tx pgx.Tx, activityID string) (json.RawMessage, error) {
	// Individual track read errors are optional only if the savepoint
	// restores the transaction. Failed transaction control is not optional.
	trackTx, err := tx.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin track savepoint: %w", err)
	}
	var geometry json.RawMessage
	readErr := trackTx.QueryRow(ctx, `SELECT ST_AsGeoJSON(track_full)
        FROM public.activity_tracks WHERE activity_id = $1`, activityID).Scan(&geometry)
	if readErr != nil && !errors.Is(readErr, pgx.ErrNoRows) {
		if err := trackTx.Rollback(ctx); err != nil {
			return nil, fmt.Errorf("restore track savepoint: %w", errors.Join(readErr, err))
		}
		return nil, nil
	}
	if err := trackTx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("release track savepoint: %w", err)
	}
	return geometry, nil
}

func combinedTrackChildren(ctx context.Context, tx pgx.Tx, activityID, accountID string) ([]combinedTrackChild, error) {
	rows, err := tx.Query(ctx, `SELECT id, sport_type, COALESCE(title, '')
        FROM public.activities WHERE parent_id = $1 AND user_id = $2 ORDER BY started_at`, activityID, accountID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[combinedTrackChild])
}
