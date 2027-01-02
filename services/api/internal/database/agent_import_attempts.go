package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// What an external program imports from another service runs in attempts. At most
// one runs for an entry, and it can change the row only while the row still names
// it. An attempt that was given up, in this or another process, therefore has no
// effect when it goes on.

// MaxImportAttempts is how many attempts an entry gets.
const MaxImportAttempts = 3

var (
	// ErrImportAttemptOver means that the attempt no longer runs, so it must not
	// change anything.
	ErrImportAttemptOver = errors.New("the import attempt is over")
	// ErrImportAccessEnded means that the access may not import this any more.
	ErrImportAccessEnded = errors.New("the access may not import this")
)

// ImportDetails are what the program says about an entry. They apply once, when
// the target is created.
type ImportDetails struct {
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Sport       string   `json:"sport,omitempty"`
	SubType     string   `json:"sub_type,omitempty"`
	TagIDs      []string `json:"tag_ids,omitempty"`
	// EvenIfSimilar creates the target although something similar exists.
	EvenIfSimilar bool `json:"even_if_similar,omitempty"`
}

// ImportAttempt is a running attempt and what its entry says.
type ImportAttempt struct {
	ID       string // of the attempt
	OriginID string
	AccessID string
	FileID   string
	FileHash string
	// TargetID is the activity whose interrupted import the attempt goes on with,
	// empty if it is the first to reach a decision.
	TargetID string
	Details  ImportDetails
	// Notes say what is left out of the target. They are stored with it.
	Notes []string
}

// ImportRight says whether an access may still import. It is asked inside the
// transaction that creates the target, as its last step.
type ImportRight func(access *ExternalAccess) bool

// lockImportOriginsTx makes the transaction the only one that changes the files
// and the origins of the account, and keeps the account from being purged. It comes
// after the lock for multisport imports and before those for routes, tags,
// activities and the row of the user.
func lockImportOriginsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if held, err := TrySharePurgeLockTx(ctx, tx, userID); err != nil {
		return fmt.Errorf("share purge lock: %w", err)
	} else if !held {
		return ErrImportAccessEnded
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('agent_import_origins:' || $1, 0))`, userID); err != nil {
		return fmt.Errorf("lock import origins: %w", err)
	}
	return nil
}

// withImportOrigins runs change in a transaction that holds the origins of the
// account.
func (db *DB) withImportOrigins(ctx context.Context, userID string, change func(pgx.Tx) error) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := lockImportOriginsTx(ctx, tx, userID); err != nil {
			return err
		}
		return change(tx)
	})
}

// CheckImportRightTx locks the row of the user and checks the account and the
// access. Every change of an access locks that row first, and inserting an
// activity writes it, so nothing may lock it before the activity: an import of
// the same file that waits for it would hold the entry of the file's hash. Without
// an access it only checks the account.
func CheckImportRightTx(ctx context.Context, tx pgx.Tx, userID, accessID string, right ImportRight) error {
	var active bool
	if err := tx.QueryRow(ctx, `SELECT is_active AND deleted_at IS NULL AND ($2 OR NOT must_change_password) FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID, accessID == "").Scan(&active); err != nil {
		return fmt.Errorf("lock account for import: %w", err)
	}
	if !active {
		return ErrImportAccessEnded
	}
	if accessID == "" {
		return nil
	}
	access, err := ExternalAccessTx(ctx, tx, userID, accessID)
	if errors.Is(err, ErrAccessNotFound) || err == nil && (access.Status != "active" || right != nil && !right(access)) {
		return ErrImportAccessEnded
	}
	return err
}

// CreateImportTarget creates the target of an entry. insert stores it together
// with its details and returns its ID. The target, the link to it and the check
// of the access commit together, or none of them does.
func (db *DB) CreateImportTarget(ctx context.Context, userID string, attempt *ImportAttempt, right ImportRight, insert func(pgx.Tx) (string, error)) error {
	return db.withImportOrigins(ctx, userID, func(tx pgx.Tx) error {
		if err := holdImportAttemptTx(ctx, tx, userID, attempt); err != nil {
			return err
		}
		id, err := insert(tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_import_origins SET target_id = $3, target_own = true, notes = $4 WHERE user_id = $1 AND id = $2`,
			userID, attempt.OriginID, id, nonNil(attempt.Notes)); err != nil {
			return fmt.Errorf("link import target: %w", err)
		}
		if err := CheckImportRightTx(ctx, tx, userID, attempt.AccessID, right); err != nil {
			return err
		}
		attempt.TargetID = id
		return nil
	})
}

// ImportedTag is a tag that a source names for an activity.
type ImportedTag struct{ ID, Name string }

// LockImportedTagsTx returns those of the tags that still exist, and keeps them
// until the transaction ends. It belongs after LockUserTagAutomationLifecycleTx
// and before the activity is inserted, which writes the row of the user.
func LockImportedTagsTx(ctx context.Context, tx pgx.Tx, userID string, tagIDs []string) ([]ImportedTag, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, name FROM tags
		WHERE user_id = $1 AND id = ANY($2::uuid[]) AND NOT is_system ORDER BY id FOR KEY SHARE`, userID, tagIDs)
	if err != nil {
		return nil, fmt.Errorf("lock imported tags: %w", err)
	}
	tags, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ImportedTag])
	if err != nil {
		return nil, fmt.Errorf("lock imported tags: %w", err)
	}
	return tags, nil
}

// AddImportedTagsTx gives an activity created in the same transaction the tags that
// LockImportedTagsTx returned.
func AddImportedTagsTx(ctx context.Context, tx pgx.Tx, userID, id string, tags []ImportedTag) error {
	if len(tags) == 0 {
		return nil
	}
	names := make([]string, len(tags))
	for i, t := range tags {
		if _, err := insertActivityTag(ctx, tx, id, t.ID, "agent_tool"); err != nil {
			return err
		}
		names[i] = t.Name
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET tags = COALESCE(tags, '{}') || $3::text[] WHERE user_id = $1 AND id = $2`, userID, id, names); err != nil {
		return fmt.Errorf("store imported tags: %w", err)
	}
	return nil
}

// holdImportAttemptTx fails unless the attempt still runs and reached no decision.
func holdImportAttemptTx(ctx context.Context, tx pgx.Tx, userID string, attempt *ImportAttempt) error {
	var open bool
	err := tx.QueryRow(ctx, `SELECT target_id IS NULL AND end_reason IS NULL FROM agent_import_origins
		WHERE user_id = $1 AND id = $2 AND attempt_id = $3`, userID, attempt.OriginID, attempt.ID).Scan(&open)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !open {
		return ErrImportAttemptOver
	}
	if err != nil {
		return fmt.Errorf("read import attempt: %w", err)
	}
	return nil
}

// ImportOutcome says how an attempt ended. Without a reason the entry stays open.
type ImportOutcome struct {
	// ExistingID is an activity that already stands for the recording.
	ExistingID string
	// Reason closes an entry without a target: ImportDeleted, ImportSimilar,
	// ImportFailed or ImportCancelled.
	Reason    ImportState
	Detail    string // a fixed reason for ImportFailed
	SimilarID string // for ImportSimilar
	// Returned means that the attempt could not do anything about it, so it does
	// not count.
	Returned bool
}

// EndImportAttempt ends an attempt. If it ended before, the error is
// ErrImportAttemptOver. An entry with a target of its own stays open, because only
// the target tells whether it is complete.
func (db *DB) EndImportAttempt(ctx context.Context, userID string, attempt *ImportAttempt, end ImportOutcome) error {
	if attempt.TargetID != "" {
		end = ImportOutcome{Returned: end.Returned}
	}
	return db.withImportOrigins(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE agent_import_origins SET attempt_id = NULL, attempts = attempts + CASE WHEN $4 THEN 0 ELSE 1 END,
				target_id = COALESCE(target_id, $5), target_own = COALESCE(target_own, CASE WHEN $5::uuid IS NOT NULL THEN false END),
				end_reason = $6, end_detail = $7, similar_id = $8,
				file_id = CASE WHEN $9 THEN NULL ELSE file_id END, details = CASE WHEN $9 THEN NULL ELSE details END
			WHERE user_id = $1 AND id = $2 AND attempt_id = $3`, userID, attempt.OriginID, attempt.ID, end.Returned,
			nullIfEmpty(end.ExistingID), nullIfEmpty(string(end.Reason)), nullIfEmpty(end.Detail), nullIfEmpty(end.SimilarID),
			end.ExistingID != "" || end.Reason != "")
		if err != nil {
			return fmt.Errorf("end import attempt: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrImportAttemptOver
		}
		return nil
	})
}

// ImportRun is the work on the entries of one account. While it holds its lock no
// other run works on them, so an attempt that is recorded before it begins its
// own was given up.
type ImportRun struct {
	userID string
	lock   *dbutil.SessionLock
}

// BeginImportRun returns nil if another run works on the entries of the account, or
// if the account is being purged, which has to wait for a run that has begun.
func (db *DB) BeginImportRun(ctx context.Context, userID string) (*ImportRun, error) {
	const name = "agent imports"
	key, err := dbutil.ServerAdvisoryLockKey(ctx, db.Pool, name, `hashtextextended('agent_import_run:' || $1, 0)`, userID)
	if err != nil {
		return nil, err
	}
	purge, err := userPurgeLockKey(ctx, db.Pool, userID)
	if err != nil {
		return nil, err
	}
	lock, err := dbutil.TrySharedSessionLock(ctx, db.Pool, purge, name, &key)
	if lock == nil {
		return nil, err
	}
	return &ImportRun{userID: userID, lock: lock}, nil
}

// End lets another run begin.
func (r *ImportRun) End() { r.lock.Unlock() }

// Open returns the entries that are not settled, in the order in which they were
// accepted. Like Decide it uses the connection of the lock, so that runs do not
// wait for each other's connections.
func (r *ImportRun) Open(ctx context.Context) ([]string, error) {
	rows, err := r.lock.Conn().Query(ctx, `SELECT o.id::text FROM agent_import_origins o
  WHERE o.user_id = $1 AND o.target_own IS NOT false AND (o.end_reason IS NULL OR
   o.end_reason = 'incomplete' AND (`+unsettledOriginSQL+` OR NOT EXISTS (
   SELECT 1 FROM activities a WHERE a.user_id=o.user_id AND a.id=o.target_id AND a.import_pending_hash=o.file_hash)))
  ORDER BY o.accepted_at, o.id`, r.userID)
	if err != nil {
		return nil, fmt.Errorf("read open imports: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read open imports: %w", err)
	}
	return ids, nil
}

// ImportStep is what an open entry needs next. If it has neither, the entry is
// settled, or nothing can be done for it now.
type ImportStep struct {
	Attempt *ImportAttempt // is recorded and has to be carried out
	// SettleGear is an activity that is stored completely, or some of whose legs
	// are, except for the totals of the gear. Afterwards the entry needs another
	// decision.
	SettleGear string
}

// Decide is the only place that says how an entry goes on. It closes the entry if
// its facts allow nothing else, and otherwise begins an attempt if start is set.
// It runs on the connection of the lock: if that is lost, nothing is recorded.
func (r *ImportRun) Decide(ctx context.Context, originID string, right ImportRight, start bool) (step ImportStep, err error) {
	err = pgx.BeginFunc(ctx, r.lock.Conn(), func(tx pgx.Tx) error {
		if err := lockImportOriginsTx(ctx, tx, r.userID); err != nil {
			return err
		}
		step, err = r.decideTx(ctx, tx, originID, right, start)
		return err
	})
	if err != nil {
		return ImportStep{}, fmt.Errorf("decide about import: %w", err)
	}
	return step, nil
}

func (r *ImportRun) decideTx(ctx context.Context, tx pgx.Tx, originID string, right ImportRight, start bool) (step ImportStep, err error) {
	// The run is the only one, so an attempt that still stands there was given up.
	if _, err := tx.Exec(ctx, `UPDATE agent_import_origins SET attempts = attempts + 1, attempt_id = NULL
		WHERE user_id = $1 AND id = $2 AND attempt_id IS NOT NULL`, r.userID, originID); err != nil {
		return step, err
	}
	var (
		attempt                    = ImportAttempt{ID: uuid.NewString(), OriginID: originID}
		details                    []byte
		attempts                   int
		exists, pending, unsettled bool
	)
	err = tx.QueryRow(ctx, `SELECT o.access_id::text, COALESCE(o.file_id::text, ''), o.file_hash, COALESCE(o.target_id::text, ''), o.details, o.attempts,
			a.id IS NOT NULL, COALESCE(a.import_pending_hash = o.file_hash, false),
			`+unsettledOriginSQL+`
		FROM agent_import_origins o LEFT JOIN activities a ON a.id = o.target_id AND a.user_id = o.user_id
		WHERE o.user_id = $1 AND o.id = $2 AND o.kind = 'recording' AND (o.end_reason IS NULL OR o.end_reason='incomplete') AND o.target_own IS NOT false`, r.userID, originID).
		Scan(&attempt.AccessID, &attempt.FileID, &attempt.FileHash, &attempt.TargetID, &details, &attempts, &exists, &pending, &unsettled)
	if errors.Is(err, pgx.ErrNoRows) {
		return step, nil
	}
	if err != nil {
		return step, err
	}
	closeEntry := func(reason, detail string) error {
		_, err := tx.Exec(ctx, `UPDATE agent_import_origins SET end_reason = $3, end_detail = $4, file_id = NULL, details = NULL
			WHERE user_id = $1 AND id = $2`, r.userID, originID, reason, nullIfEmpty(detail))
		return err
	}
	created := attempt.TargetID != ""
	switch {
	case created && !exists:
		return step, closeEntry("deleted", "")
	case created && unsettled: // a leg can need it while the recording is pending
		return ImportStep{SettleGear: attempt.TargetID}, nil
	case created && !pending:
		return step, closeEntry("done", "")
	case created && attempts >= MaxImportAttempts:
		return step, closeEntry("incomplete", "")
	case attempts >= MaxImportAttempts:
		return step, closeEntry("failed", "broke_off")
	}
	accessID := attempt.AccessID
	if created {
		accessID = "" // goes on although the access has ended
	}
	switch err := CheckImportRightTx(ctx, tx, r.userID, accessID, right); {
	case errors.Is(err, ErrImportAccessEnded) && created:
		return step, nil // until the account is active again
	case errors.Is(err, ErrImportAccessEnded):
		return step, closeEntry("cancelled", "")
	case err != nil || !start:
		return step, err
	}
	if err := json.Unmarshal(details, &attempt.Details); err != nil {
		return step, err
	}
	if _, err := tx.Exec(ctx, `UPDATE agent_import_origins SET attempt_id = $3 WHERE user_id = $1 AND id = $2`, r.userID, originID, attempt.ID); err != nil {
		return step, err
	}
	return ImportStep{Attempt: &attempt}, nil
}

// AgentImportDue does the housekeeping that cannot depend on starting a user
// task. In particular, disabled accounts never get to run one.
func (db *DB) AgentImportDue(ctx context.Context, userID string) (bool, error) {
	due, err := db.checkImportRun(ctx, userID)
	if err != nil {
		return false, err
	}
	return due, db.RemoveAgentFiles(ctx, userID)
}

func (db *DB) checkImportRun(ctx context.Context, userID string) (bool, error) {
	run, err := db.BeginImportRun(ctx, userID)
	if run == nil {
		return false, err
	}
	defer run.End()
	ids, err := run.Open(ctx)
	if err != nil || len(ids) == 0 {
		return false, err
	}
	var active bool
	if err := run.lock.Conn().QueryRow(ctx, "SELECT is_active AND deleted_at IS NULL FROM users WHERE id=$1", userID).Scan(&active); err != nil || active {
		return active, err
	}
	for _, id := range ids {
		// Decide checks the account again under lock. A restored account
		// must not lose a waiting entry in the meantime.
		if _, err := run.Decide(ctx, id, nil, false); err != nil {
			return false, err
		}
	}
	return false, nil
}
