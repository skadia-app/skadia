package database

import (
	"context"
	"fmt"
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

func appendWorkshopOperations(ctx context.Context, tx pgx.Tx, userID string, ops []workshop.Operation) error {
	var batch pgx.Batch
	for _, op := range ops {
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
