package database

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func loadWorkshopOperations(ctx context.Context, q Querier, userID string) ([]workshop.Operation, error) {
	rows, err := q.Query(ctx, `SELECT id,request_id,sequence,effective_at,extra_ns,kind,version,source,
 target_kind,target_id,payload,coalesce(supersedes::text,''),coalesce(before_id::text,'')
 FROM workshop_operations WHERE user_id=$1 ORDER BY sequence`, userID)
	if err != nil {
		return nil, fmt.Errorf("read workshop operations: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (workshop.Operation, error) {
		var op workshop.Operation
		var nanos int
		err := row.Scan(&op.ID, &op.RequestID, &op.Sequence, &op.At, &nanos, &op.Kind, &op.Version, &op.Source,
			&op.Target.Kind, &op.Target.ID, &op.Data, &op.Supersedes, &op.BeforeID)
		op.At = op.At.UTC().Add(time.Duration(nanos))
		return op, err
	})
}

// Older readers reject new field names even in superseded entries.
// Inspect the original payload, including explicit empty values.
func needsBikePositionReader(op workshop.Operation) bool {
	var fields struct {
		Moves []struct {
			BikePosition   json.RawMessage
			PositionReason json.RawMessage
			CorrectSide    json.RawMessage
		}
	}
	if err := json.Unmarshal(op.Data, &fields); err != nil {
		return true
	}
	for _, m := range fields.Moves {
		if m.BikePosition != nil || m.PositionReason != nil || m.CorrectSide != nil {
			return true
		}
	}
	return false
}

func appendWorkshopOperations(ctx context.Context, tx pgx.Tx, userID string, ops []workshop.Operation) error {
	var batch pgx.Batch
	for _, op := range ops {
		if needsBikePositionReader(op) {
			return invalidWorkshop(WorkshopInvalidData, nil)
		}
		batch.Queue(`INSERT INTO workshop_operations(user_id,id,request_id,sequence,effective_at,extra_ns,kind,version,source,
 target_kind,target_id,payload,supersedes,before_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			userID, op.ID, op.RequestID, op.Sequence, op.At.Truncate(time.Microsecond), op.At.Nanosecond()%1000, op.Kind, op.Version, op.Source,
			op.Target.Kind, op.Target.ID, op.Data, nilIfEmpty(op.Supersedes), nilIfEmpty(op.BeforeID))
	}
	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
		return fmt.Errorf("append workshop operations: %w", err)
	}
	return nil
}

// WorkshopReceipt identifies the atomic request in an archive. Replaying a
// client confirmation is intentionally local to the original installation.
type WorkshopReceipt struct {
	ID         string    `json:"id"`
	RecordedAt time.Time `json:"recorded_at"`
	Count      int       `json:"operation_count"`
}

// RestoreWorkshopJournal gives userID, who has no history yet, the entire
// journal of an archive or none of it. Never splice unrelated timelines or
// revive an old confirmation on import. A journal that switches the account
// must cover all of its equipment, also what another writer added while the
// restore was running. The caller holds LockWorkshopRestoreTx.
func RestoreWorkshopJournal(ctx context.Context, tx pgx.Tx, userID string, requests []WorkshopReceipt, history []workshop.Operation) (WorkshopAlignment, error) {
	var none WorkshopAlignment
	expected := map[string]int{}
	for _, r := range requests {
		if r.Count <= 0 || r.RecordedAt.IsZero() || expected[r.ID] != 0 {
			return none, fmt.Errorf("invalid workshop receipt %s", r.ID)
		}
		expected[r.ID] = r.Count
	}
	slices.SortFunc(history, func(a, b workshop.Operation) int { return cmp.Compare(a.Sequence, b.Sequence) })
	for _, op := range history {
		expected[op.RequestID]--
	}
	for id, n := range expected {
		if n != 0 {
			return none, fmt.Errorf("incomplete workshop request %s", id)
		}
	}
	projection, err := workshop.Replay(history)
	if err != nil {
		return none, err
	}
	if projection.Assembly.Blocked() || slices.ContainsFunc(history, needsBikePositionReader) {
		return none, invalidWorkshop(WorkshopInvalidHistory, nil)
	}
	if projection.Catalog != nil {
		base, err := baseGearSchema(ctx, tx, userID)
		if err != nil {
			return none, err
		}
		if _, err = resolveGearCatalog(base, projection.Catalog); err != nil {
			return none, err
		}
	}
	var existing bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_operations WHERE user_id=$1)`, userID).Scan(&existing); err != nil {
		return none, fmt.Errorf("read workshop history: %w", err)
	}
	if existing {
		return none, errors.New("the account started a workshop history during the restore")
	}
	var batch pgx.Batch
	for _, r := range requests {
		batch.Queue(`INSERT INTO workshop_requests(user_id,id,recorded_at,operation_count) VALUES($1,$2,$3,$4)`, userID, r.ID, r.RecordedAt, r.Count)
	}
	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
		return none, err
	}
	if err := appendWorkshopOperations(ctx, tx, userID, history); err != nil {
		return none, err
	}
	if projection.Legacy == nil {
		_, err = advanceWorkshopAccount(ctx, tx, userID, projection)
		return none, err
	}
	return alignWorkshop(ctx, tx, userID, true)
}
