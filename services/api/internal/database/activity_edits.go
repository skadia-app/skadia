package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ActivityEditWindow returns the part of the recording an activity of userID
// covers after its stored trims and splits; edited is false without any
// (editor.ResolveWindow). A stored edit that cannot be read is an error
// (editor.ErrInvalidEditWindow).
func ActivityEditWindow(ctx context.Context, q Querier, activityID, userID string) (w editor.Window, edited bool, err error) {
	edits, err := ListActivityWindowEditsTx(ctx, q, activityID, userID)
	if err != nil {
		return editor.Window{}, false, err
	}
	w, edited, err = editor.ResolveWindow(edits)
	if err != nil {
		return editor.Window{}, false, fmt.Errorf("activity %s: %w", activityID, err)
	}
	return w, edited, nil
}

// IsWindowEdited reports whether the activity was trimmed or split, also if the
// stored edit cannot be read.
func IsWindowEdited(ctx context.Context, q Querier, activityID string) (edited bool, err error) {
	if err := q.QueryRow(ctx, `SELECT `+WindowEditedSQL(`$1::uuid`), activityID).Scan(&edited); err != nil {
		return false, fmt.Errorf("check edits of the activity: %w", err)
	}
	return edited, nil
}

// IsWindowSplit reports whether the activity is a part of a split recording.
func (db *DB) IsWindowSplit(ctx context.Context, activityID string) (split bool, err error) {
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_edits WHERE activity_id = $1 AND edit_type = $2)`,
		activityID, editor.AuditEditSplit).Scan(&split); err != nil {
		return false, fmt.Errorf("check splits of the activity: %w", err)
	}
	return split, nil
}

// windowMovingTimeTx returns the moving time of a trimmed or split activity for
// a sport as a file value, from the stored points of its part and its device
// timer. file is nil for an activity without edits and for a part that cannot be
// determined, whose time stays. The caller holds the stream lock.
func windowMovingTimeTx(ctx context.Context, tx pgx.Tx, userID, activityID, sportType, subType string) (file *FileTotals, edited bool, err error) {
	window, edited, err := ActivityEditWindow(ctx, tx, activityID, userID)
	if errors.Is(err, editor.ErrInvalidEditWindow) {
		slog.Warn("moving time: stored edit cannot be read", "activity_id", activityID, "error", err)
		return nil, true, nil
	}
	if err != nil || !edited {
		return nil, false, err
	}
	points, err := getStreamPoints(ctx, tx, activityID)
	if err != nil {
		return nil, true, fmt.Errorf("load points of the part: %w", err)
	}
	if points = window.Filter(points); len(points) < 2 {
		return nil, true, nil
	}
	var elapsed, timer *int
	if err := tx.QueryRow(ctx, `SELECT elapsed_time_s, timer_time_s FROM activities WHERE id = $1 AND user_id = $2`,
		activityID, userID).Scan(&elapsed, &timer); err != nil {
		return nil, true, fmt.Errorf("load times of the part: %w", err)
	}
	if elapsed == nil {
		return nil, true, nil
	}
	return &FileTotals{
		MovingTimeS: new(float64(activityutil.WindowMovingTime(points, sportType, subType, *elapsed, timer))),
		Origins:     model.TotalsOrigins{MovingTime: model.OriginEdited},
		Only:        []valuecheck.Metric{valuecheck.MetricMovingTime},
	}, true, nil
}

// ListActivityWindowEdits returns the trims and splits recorded for an
// activity of userID, oldest first, for editor.ResolveWindow.
func (db *DB) ListActivityWindowEdits(ctx context.Context, activityID, userID string) ([]editor.AuditEdit, error) {
	return ListActivityWindowEditsTx(ctx, db.Pool, activityID, userID)
}

// ListActivityWindowEditsTx is ListActivityWindowEdits on q, for a caller
// that reads the edits inside its own transaction (trim and split read them
// under the activity's stream lock).
func ListActivityWindowEditsTx(ctx context.Context, q Querier, activityID, userID string) ([]editor.AuditEdit, error) {
	rows, err := q.Query(ctx,
		`SELECT edit_type, edit_data FROM activity_edits
		 WHERE activity_id = $1 AND user_id = $2 AND edit_type IN ($3, $4)
		 ORDER BY created_at, id`,
		activityID, userID, editor.AuditEditTrim, editor.AuditEditSplit)
	if err != nil {
		return nil, fmt.Errorf("list activity window edits: %w", err)
	}
	defer rows.Close()
	var edits []editor.AuditEdit
	for rows.Next() {
		var e editor.AuditEdit
		var data []byte
		if err := rows.Scan(&e.Type, &data); err != nil {
			return nil, fmt.Errorf("scan activity window edit: %w", err)
		}
		e.Data = json.RawMessage(data)
		edits = append(edits, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activity window edits: %w", err)
	}
	return edits, nil
}

// WindowEditedSQL returns the condition that the activity with this id, an SQL
// expression, was trimmed or split.
func WindowEditedSQL(activityID string) string {
	return `EXISTS (SELECT 1 FROM activity_edits we WHERE we.activity_id = ` + activityID +
		` AND we.edit_type IN ('` + editor.AuditEditTrim + `', '` + editor.AuditEditSplit + `'))`
}

// ShownPointSQL returns the condition that a point recorded at the time at is
// in the part of the recording that an activity shows. activity is the alias of
// its row in activities: a trim or split sets start and end of the row to those
// of its part, while the stored points stay complete. The read-only role cannot
// read the edits; its queries use ActivityTimesSQL.
func ShownPointSQL(activity, at string) string {
	return `(NOT ` + WindowEditedSQL(activity+`.id`) + ` OR ` + ActivityTimesSQL(activity, at) + `)`
}

// ActivityTimesSQL returns the condition that at is between the start and the
// end of an activity. Points of an activity that was not edited can be outside.
func ActivityTimesSQL(activity, at string) string {
	return at + ` BETWEEN ` + activity + `.started_at AND COALESCE(` + activity + `.ended_at, 'infinity')`
}
