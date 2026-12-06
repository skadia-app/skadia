package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ErrEmptyStreamReplacement is returned when a stream replacement would
// delete a stored stream without writing a new one.
var ErrEmptyStreamReplacement = errors.New("refusing to replace a stored stream with an empty stream")

// LockActivityStreamsTx takes the transaction-scoped advisory lock that
// serializes in-place writers of one activity's stream (rewrites, speed
// smoothing, editor and merge updates). activity_streams has no unique key on
// (activity_id, time), so two concurrent rewrites would otherwise both insert
// their rows.
func LockActivityStreamsTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('activity_streams:' || $1, 0))`,
		activityID); err != nil {
		return fmt.Errorf("lock activity streams: %w", err)
	}
	return nil
}

// WithActivityStreamsLock runs fn in a transaction that holds the activity's
// stream lock and commits when fn succeeds. Writers that change an existing
// activity's stream in place must use it (or LockActivityStreamsTx).
func (db *DB) WithActivityStreamsLock(ctx context.Context, activityID string, fn func(tx pgx.Tx) error) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin stream transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := LockActivityStreamsTx(ctx, tx, activityID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit stream transaction: %w", err)
	}
	return nil
}

// ReplaceStreamsTx deletes the stored stream points of an activity and inserts
// streams within tx. The caller must hold the activity's stream lock. An empty
// streams slice is refused with ErrEmptyStreamReplacement when stream points
// are stored, so a parser that unexpectedly returns nothing cannot wipe them.
func (db *DB) ReplaceStreamsTx(ctx context.Context, tx pgx.Tx, activityID string, streams []model.StreamPoint) error {
	if len(streams) == 0 {
		var stored bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM activity_streams WHERE activity_id = $1)`,
			activityID).Scan(&stored); err != nil {
			return fmt.Errorf("check stored streams: %w", err)
		}
		if stored {
			return ErrEmptyStreamReplacement
		}
		return nil
	}
	if err := db.DeleteStreamsTx(ctx, tx, activityID); err != nil {
		return err
	}
	if err := db.InsertStreamsTx(ctx, tx, activityID, streams); err != nil {
		return fmt.Errorf("insert streams: %w", err)
	}
	return nil
}

// ReplaceStreams replaces the stored stream points of an activity in one
// transaction under the activity's stream lock: concurrent rewrites of the
// same activity run one after the other, and a failure rolls back to the
// stored stream. DELETE and INSERT also work on compressed TimescaleDB
// chunks. See ReplaceStreamsTx for the empty-input rule.
func (db *DB) ReplaceStreams(ctx context.Context, activityID string, streams []model.StreamPoint) error {
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		return db.ReplaceStreamsTx(ctx, tx, activityID, streams)
	})
	if err != nil {
		return fmt.Errorf("replace streams: %w", err)
	}
	return nil
}

// RewriteStreams reads an activity's stream points, lets mutate change them in
// place and writes them back, all in one transaction under the activity's
// stream lock, so no other locked writer can change the stream between the
// read and the write. mutate reports whether anything changed; nothing is
// written otherwise. mutate may run further queries on tx.
func (db *DB) RewriteStreams(ctx context.Context, activityID string,
	mutate func(tx pgx.Tx, streams []model.StreamPoint) (changed bool, err error)) error {
	return db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		streams, err := db.GetStreamPointsTx(ctx, tx, activityID)
		if err != nil {
			return err
		}
		if len(streams) == 0 {
			return nil
		}
		changed, err := mutate(tx, streams)
		if err != nil || !changed {
			return err
		}
		return db.ReplaceStreamsTx(ctx, tx, activityID, streams)
	})
}
