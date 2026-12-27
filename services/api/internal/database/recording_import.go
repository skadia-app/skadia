package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ErrRecordingChanged asks the importer to repeat discovery before storing or
// linking anything else. A database error is not evidence of a changed target.
var ErrRecordingChanged = errors.New("recording changed during import")

// RecordingImportState is read first under the activity lock and again in
// the transaction that assigns the original. The hash of the linked object
// can differ from the activity's after an earlier import.
type RecordingImportState struct {
	ActiveHash               string
	Fusion, Later, HashTaken bool
	// A standalone multisport import sets parsed_sport_type even before
	// it has streams. A container has children or no parsed sport.
	Standalone bool
}

func ReadRecordingImportState(ctx context.Context, q Querier, a *model.Activity, hash string) (RecordingImportState, error) {
	var state RecordingImportState
	err := q.QueryRow(ctx, `SELECT
		COALESCE(f.file_hash, ''),
		EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE user_id = $1 AND merged_id = $3) OR `+MergedActivitySQL("a")+`,
		EXISTS (SELECT 1`+recordingPartSQL+` AND a.id = $3),
		a.parent_id IS NULL AND a.parsed_sport_type IS NOT NULL AND NOT `+multisportParentSQL+`,
		EXISTS (SELECT 1 FROM activities WHERE user_id = $1 AND file_hash = $2 AND id <> $3)
		FROM activities a
		LEFT JOIN user_files f ON f.user_id = a.user_id AND f.id = a.file_id
		  AND f.file_type = 'activity' AND f.status = 'active'
		WHERE a.user_id = $1 AND a.id = $3`, a.UserID, hash, a.ID).Scan(&state.ActiveHash, &state.Fusion, &state.Later, &state.Standalone, &state.HashTaken)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, ErrRecordingChanged
	}
	return state, err
}

// HasRecordingOriginal checks the current link, not just the hash recorded
// on the activity. A file being staged by another import is not a match.
func (db *DB) HasRecordingOriginal(ctx context.Context, userID, id, hash string) (bool, error) {
	var ok bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM activities a JOIN user_files f ON f.user_id=a.user_id AND f.id=a.file_id
		WHERE a.user_id=$1 AND a.id=$2 AND a.file_hash=$3 AND f.file_hash=$3
		 AND f.file_type='activity' AND f.status='active')`, userID, id, hash).Scan(&ok)
	return ok, err
}

// DisplacedOriginals follows a recorded successor within one activity. A
// replacement can reuse an older file, so creation order cannot identify it.
func (db *DB) DisplacedOriginals(ctx context.Context, userID, id, hash string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `SELECT old.id::text FROM activities a
		JOIN user_files f ON f.id=a.file_id AND f.user_id=a.user_id
		JOIN user_files old ON old.replaced_by=f.id AND old.user_id=a.user_id
		WHERE a.user_id=$1 AND a.id=$2 AND a.file_hash=$3 AND f.file_hash=$3
		  AND a.import_pending_hash IS NULL AND f.status='active' AND f.file_type='activity'
		  AND old.parent_type='activity' AND old.parent_id=a.id AND old.file_type='activity'
		  AND f.parent_type='activity' AND f.parent_id=a.id AND old.status='active'`, userID, id, hash)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ImportStreamChannels counts on the same connection as the locked snapshot.
func ImportStreamChannels(ctx context.Context, q Querier, id string) (int, error) {
	return countStreamChannels(ctx, q, id)
}

// RecordingImport joins the existing parser and totals write with the
// original link. A retry already has a parser snapshot and renews its marker.
type RecordingImport struct {
	Link                             ActivityOriginalLink
	Replace, PreserveSport, LinkOnly bool
	Check                            func(Querier, *model.Activity) error
}

func (db *DB) CommitRecordingImport(ctx context.Context, imp RecordingImport, data *model.ActivityData) (TotalsChange, error) {
	link := imp.Link
	snapshot := *data
	var change TotalsChange
	err := db.WithActivityStreamsLock(ctx, link.ActivityID, func(tx pgx.Tx) error {
		stored, err := lockImportedActivity(ctx, tx, link.UserID, link.ActivityID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRecordingChanged
		}
		if err != nil {
			return err
		}
		if err := imp.Check(tx, stored); err != nil {
			return err
		}
		if imp.LinkOnly {
			return linkImportedRecordingTx(ctx, tx, link, data.FileHash)
		}
		if imp.Replace {
			change, err = db.replaceActivityMetricsTx(ctx, tx, stored, &snapshot, replacementOptions{postProcess: true, preserveSport: imp.PreserveSport, replacedFile: stored.FileHash == nil || *stored.FileHash != data.FileHash})
		} else {
			snapshot.ImportPendingHash = data.FileHash
			err = setReplacedFileIdentity(ctx, tx, stored.ID, data.FileHash, link.Format, link.Filename, data.FileHash)
		}
		if err != nil {
			return err
		}
		return linkImportedRecordingTx(ctx, tx, link, data.FileHash)
	})
	if err != nil {
		return TotalsChange{}, err
	}
	data.MovingTimeS, data.TotalsOrigins = snapshot.MovingTimeS, snapshot.TotalsOrigins
	data.ImportPendingHash = snapshot.ImportPendingHash
	return change, nil
}

func linkImportedRecordingTx(ctx context.Context, tx pgx.Tx, link ActivityOriginalLink, hash string) error {
	// The original link updates split references by the new hash. Refuse
	// even a hash claimed between the decision and the identity update.
	link.RequireFileHash = &hash
	if link.FileID == "" {
		var matches bool
		if err := tx.QueryRow(ctx, "SELECT file_hash=$2 FROM activities WHERE id=$1 AND user_id=$3", link.ActivityID, hash, link.UserID).Scan(&matches); err != nil {
			return err
		}
		if !matches {
			return ErrRecordingChanged
		}
		return nil
	}
	linked, err := LinkActivityOriginalFileTx(ctx, tx, link)
	if err != nil {
		return fmt.Errorf("link activity original: %w", err)
	}
	if !linked {
		return ErrRecordingChanged
	}
	return nil
}
