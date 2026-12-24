package database

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/editor"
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
