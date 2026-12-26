package database

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func LoadRuleForPreview(ctx context.Context, readonly *pgxpool.Pool, userID, ruleID string) (*model.AutomationRule, error) {
	if readonly == nil {
		return nil, fmt.Errorf("readonly pool is required")
	}
	if userID == "" {
		return nil, fmt.Errorf("userID is required")
	}
	tx, err := readonly.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin readonly tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return nil, fmt.Errorf("set local rls context: %w", err)
	}
	rule, err := scanRule(tx.QueryRow(ctx,
		`SELECT `+ruleSelectCols+` FROM automation_rules WHERE id = $1 AND user_id = $2`,
		ruleID, userID,
	))
	if err != nil {
		return nil, fmt.Errorf("load rule for preview: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit readonly tx: %w", err)
	}
	return rule, nil
}

func ListActivityIDsForRulePreview(ctx context.Context, readonly *pgxpool.Pool, userID string) ([]string, error) {
	if readonly == nil {
		return nil, fmt.Errorf("readonly pool is required")
	}
	if userID == "" {
		return nil, fmt.Errorf("userID is required")
	}
	tx, err := readonly.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin readonly tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return nil, fmt.Errorf("set local rls context: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT id FROM activities WHERE user_id=$1 ORDER BY started_at DESC,id DESC LIMIT 500`, userID)
	if err != nil {
		return nil, fmt.Errorf("list activity ids for rule preview: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan activity id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activity ids for rule preview: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit readonly tx: %w", err)
	}
	return ids, nil
}

// RulePreviewTx pins selection, reference checks and both simulations to one
// user-scoped snapshot, except for what PreviewSegments answers. It reads
// through the read-only pool; an instance without one (tests, command-line
// tools, and a server started without READONLY_DATABASE_URL) reads through
// the primary pool instead.
func (db *DB) RulePreviewTx(ctx context.Context, userID string, fn func(pgx.Tx) error) error {
	if userID == "" {
		return ErrNotFound
	}
	pool := db.ReadonlyPool
	if pool == nil {
		pool = db.Pool
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, userID); err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PreviewSegments answers for the segments of stored rules within RulePreviewTx.
// It is nil if that transaction already has the rights of the application.
func (db *DB) PreviewSegments() SegmentCheck {
	if !db.previewsRestricted() {
		return nil
	}
	return StoredRuleSegment(db.Pool)
}

// previewsRestricted reports whether RulePreviewTx uses a pool of its own, which
// has the restricted role.
func (db *DB) previewsRestricted() bool {
	return db.ReadonlyPool != nil && db.ReadonlyPool != db.Pool
}

func (db *DB) PreviewRulesTx(ctx context.Context, tx pgx.Tx, userID, id string) ([]model.AutomationRule, error) {
	if id == "" {
		return listRulesOn(ctx, tx, userID, false)
	}
	r, err := scanRule(tx.QueryRow(ctx, `SELECT `+ruleSelectCols+` FROM automation_rules WHERE id=$1 AND user_id=$2`, id, userID))
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, ErrNotFound
	}
	return []model.AutomationRule{*r}, nil
}

func RuleGearMaps(ctx context.Context, tx pgx.Tx, userID string) ([]map[string]any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text,`+usageColumns+`,count(*) OVER() FROM gear WHERE user_id=$1 AND NOT is_retired AND status<>'retired' ORDER BY id LIMIT 500`, userID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var total int
	items := []map[string]any{}
	for rows.Next() {
		var id string
		var t usageTotals
		if err := rows.Scan(&id, &t.distance, &t.gain, &t.loss, &t.moving, &t.elapsed, &t.count, &t.active, &total); err != nil {
			return nil, 0, err
		}
		items = append(items, t.input(id))
	}
	return items, total, rows.Err()
}

// PreviewTagRemovals reads only the selected owner's tag exclusions (both
// system and custom/auto tags). The restricted role cannot read this junction.
// Import the same snapshot into a short read-only transaction on the
// application pool, without granting new privileges or changing the connection
// used for rule evaluation.
func (db *DB) PreviewTagRemovals(ctx context.Context, tx pgx.Tx, userID string, ids []string) (map[string][]string, error) {
	out := make(map[string][]string)
	if len(ids) == 0 {
		return out, nil
	}
	q := tx
	if db.previewsRestricted() {
		var snapshot string
		if err := tx.QueryRow(ctx, "SELECT pg_export_snapshot()").Scan(&snapshot); err != nil {
			return nil, err
		}
		// SET TRANSACTION SNAPSHOT requires a literal, never a bind parameter.
		if !validPreviewSnapshot.MatchString(snapshot) {
			return nil, fmt.Errorf("unexpected preview snapshot identifier")
		}
		aux, err := db.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
		if err != nil {
			return nil, err
		}
		defer aux.Rollback(ctx)
		if _, err = aux.Exec(ctx, "SET TRANSACTION SNAPSHOT '"+snapshot+"'"); err != nil {
			return nil, err
		}
		if _, err = aux.Exec(ctx, "SELECT set_config('app.current_user_id',$1,true)", userID); err != nil {
			return nil, err
		}
		q = aux
	}
	rows, err := q.Query(ctx, `SELECT r.activity_id::text,r.tag_id::text
 FROM activity_tag_removals r JOIN activities a ON a.id=r.activity_id
 JOIN tags t ON t.id=r.tag_id AND t.user_id=a.user_id
 WHERE a.user_id=$1 AND a.id=ANY($2::uuid[])`, userID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, tag string
		if err := rows.Scan(&id, &tag); err != nil {
			return nil, err
		}
		out[id] = append(out[id], tag)
	}
	return out, rows.Err()
}

var validPreviewSnapshot = regexp.MustCompile(`^[[:xdigit:]]+-[[:xdigit:]]+-[0-9]+$`)

// LegacyRuleEfforts preserves the old rank population, including superseded
// efforts, exclusively for the before side of the bounded manual comparison.
func LegacyRuleEfforts(ctx context.Context, tx pgx.Tx, userID string, ids []string) (map[string][]map[string]any, error) {
	rows, err := tx.Query(ctx, `SELECT se.activity_id::text,se.segment_id::text,se.elapsed_time_s,
  (SELECT COUNT(*)+1 FROM segment_efforts other WHERE other.user_id=se.user_id
   AND other.segment_id=se.segment_id AND other.elapsed_time_s<se.elapsed_time_s)::int
 FROM segment_efforts se JOIN activities a ON a.id=se.activity_id AND a.user_id=se.user_id
 WHERE se.user_id=$1 AND se.activity_id=ANY($2::uuid[]) ORDER BY se.activity_id,se.started_at,se.id`, userID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string][]map[string]any)
	for rows.Next() {
		var act, seg string
		var seconds, rank int
		if err := rows.Scan(&act, &seg, &seconds, &rank); err != nil {
			return nil, err
		}
		result[act] = append(result[act], map[string]any{"segment_id": seg, "elapsed_time_s": seconds, "rank": rank})
	}
	return result, rows.Err()
}
