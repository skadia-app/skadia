package database

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

const JobTypeRecordingGroupSports = "recording_group_sports"

func (db *DB) CountRecordingSportGroups(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := db.Pool.QueryRow(ctx, `SELECT count(*)`+dueRecordingSports+` AND g.user_id=$1`, userID).Scan(&n)
	return n, err
}

func (db *DB) InsertRecordingSportJob(ctx context.Context, userID string) (bool, error) {
	_, started, err := db.insertUserLeaseJob(ctx, userID, JobTypeRecordingGroupSports)
	return started, err
}

// The periodic sweep also picks up changes committed by other processes,
// cascading deletes and imports that did not start a job.
func (db *DB) EnsureRecordingSportJobs(ctx context.Context) (int, error) {
	users, err := db.usersWithoutRunningJob(ctx, "(SELECT g.user_id"+dueRecordingSports+")", "TRUE", JobTypeRecordingGroupSports)
	if err != nil {
		return 0, err
	}
	return startUserJobs(users, func(id string) (bool, error) { return db.InsertRecordingSportJob(ctx, id) })
}

func (db *DB) startRecordingSportJob(ctx context.Context, userID string) {
	ctx = context.WithoutCancel(ctx)
	var due, started bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1`+dueRecordingSports+` AND g.user_id=$1)`, userID).Scan(&due)
	if err == nil && due {
		started, err = db.InsertRecordingSportJob(ctx, userID)
	}
	if err != nil {
		slog.Warn("recording sports: the sweep will retry starting the job", "user_id", userID, "error", err)
	} else if started {
		db.wakeLeaseJobRunner(userID)
	}
}

// Busy groups remain due without a write. Vary the sample so a locked
// prefix cannot occupy every batch. Each group is checked again under lock.
func (db *DB) DueRecordingSportGroups(ctx context.Context, userID string, limit int) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `SELECT g.id::text`+dueRecordingSports+` AND g.user_id=$1 ORDER BY random() LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// The failed transaction has already rolled back. Don't delay a group
// another worker has completed or a user has answered in the meantime.
func (db *DB) DelayRecordingSportGroup(ctx context.Context, userID, groupID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockGroupSportTx(ctx, tx, userID, groupID); err != nil {
			return err
		}
		var attempts int
		err := tx.QueryRow(ctx, `SELECT g.sport_attempts`+dueRecordingSports+` AND g.user_id=$1 AND g.id=$2`, userID, groupID).Scan(&attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE recording_groups SET sport_attempts=$3,sport_retry_at=clock_timestamp()+$4::interval
			WHERE user_id=$1 AND id=$2`, userID, groupID, attempts+1, leaseJobBackoff(attempts+1)); err != nil {
			return err
		}
		return finishGroupSportTx(ctx, tx, userID)
	})
}
