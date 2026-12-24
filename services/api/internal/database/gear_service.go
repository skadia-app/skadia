package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ServiceEventCreate is the input for creating a service event.
type ServiceEventCreate struct {
	IntervalID  *string  `json:"interval_id,omitempty"`
	PerformedAt string   `json:"performed_at"`
	DistanceAtM *float64 `json:"distance_at_m,omitempty"`
	Description *string  `json:"description,omitempty"`
	Cost        *float64 `json:"cost,omitempty"`
	Notes       *string  `json:"notes,omitempty"`
}

const serviceEventSelectCols = `e.id, e.component_id, e.interval_id, e.performed_at::text, e.distance_at_m,
	e.description, e.cost, e.notes, e.metric_snapshot, e.created_at::text`

func serviceEventFields(e *model.GearServiceEvent) []any {
	return []any{&e.ID, &e.ComponentID, &e.IntervalID, &e.PerformedAt, &e.DistanceAtM,
		&e.Description, &e.Cost, &e.Notes, &e.MetricSnapshot, &e.CreatedAt}
}

func scanServiceEventRow(e *model.GearServiceEvent, row pgx.Row) error {
	return row.Scan(serviceEventFields(e)...)
}

func readServiceEvents(ctx context.Context, tx pgx.Tx, componentID string) ([]model.GearServiceEvent, error) {
	rows, err := tx.Query(ctx,
		`SELECT `+serviceEventSelectCols+`
		 FROM gear_service_events e WHERE e.component_id = $1
		 ORDER BY e.performed_at DESC`, componentID,
	)
	if err != nil {
		return nil, fmt.Errorf("list service events: %w", err)
	}
	return scanList(rows, scanServiceEventRow, "service event", "service events")
}

// A switched account records the work in the workshop journal.
func (db *DB) CreateServiceEvent(ctx context.Context, componentID string, create *ServiceEventCreate) (*model.GearServiceEvent, error) {
	owner, _, err := db.componentOwner(ctx, componentID)
	if err != nil {
		return nil, err
	}
	return translateWorkshop(ctx, db, owner, func() (*model.GearServiceEvent, error) {
		return db.createLegacyServiceEvent(ctx, componentID, create)
	}, func() (*model.GearServiceEvent, error) {
		return db.serviceEventDerived(ctx, owner, componentID, create)
	})
}

func (db *DB) createLegacyServiceEvent(ctx context.Context, componentID string, create *ServiceEventCreate) (*model.GearServiceEvent, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin service event: %w", err)
	}
	defer tx.Rollback(ctx)
	e, err := InsertServiceEventOwnerVerified(ctx, tx, componentID, create)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit service event: %w", err)
	}
	return e, nil
}

// InsertServiceEventOwnerVerified records a service with the part's readings
// and restarts its interval, for accounts without a workshop journal. The
// caller supplies the transaction and has verified the component's owner.
func InsertServiceEventOwnerVerified(ctx context.Context, q Querier, componentID string, create *ServiceEventCreate) (*model.GearServiceEvent, error) {
	var e model.GearServiceEvent
	var metricKey *string
	if create.IntervalID != nil {
		var key string
		if err := q.QueryRow(ctx, `
			SELECT gsi.metric_key
			FROM gear_service_intervals gsi
			WHERE gsi.id = $1 AND gsi.component_id = $2`,
			*create.IntervalID, componentID,
		).Scan(&key); err != nil {
			return nil, fmt.Errorf("verify service interval: %w", err)
		}
		metricKey = &key
	}

	err := scanServiceEventRow(&e, q.QueryRow(ctx,
		`WITH snapshot AS (
		     SELECT jsonb_strip_nulls(`+metricObjectSQL(gearTotalColumns, "", true)+`) AS value
		     FROM gear_components
		     WHERE id = $1
		 )
		 INSERT INTO gear_service_events AS e (component_id, interval_id, performed_at, distance_at_m, description, cost, notes, metric_snapshot)
		 SELECT $1, $2, $3, $4, $5, $6, $7, value FROM snapshot
		 RETURNING `+serviceEventSelectCols,
		componentID, create.IntervalID, create.PerformedAt, create.DistanceAtM,
		create.Description, create.Cost, create.Notes,
	))
	if err != nil {
		return nil, fmt.Errorf("create service event: %w", err)
	}

	// Reset the interval's last_service_metric_value to the snapshot value for that metric.
	if metricKey != nil {
		// An unknown total leaves the last known reading in place.
		var value *float64
		if v, ok := e.MetricSnapshot[*metricKey]; ok {
			value = &v
		}
		_, err = q.Exec(ctx, `
			UPDATE gear_service_intervals
			SET last_service_at = $1,
			    last_service_metric_value = COALESCE($2, last_service_metric_value),
			    last_service_distance_m = CASE WHEN metric_key = 'distance_m' AND $2 IS NOT NULL THEN $2 ELSE last_service_distance_m END
			WHERE id = $3 AND component_id = $4`,
			create.PerformedAt, value, *create.IntervalID, componentID,
		)
		if err != nil {
			return nil, fmt.Errorf("reset service interval: %w", err)
		}
	}
	return &e, nil
}

// DeleteServiceEvent returns the files of the deleted photos as cleanup
// candidates. A switched account cancels the entry in the workshop journal,
// which keeps its photos.
func (db *DB) DeleteServiceEvent(ctx context.Context, userID, eventID string) ([]string, error) {
	return translateWorkshop(ctx, db, userID, func() ([]string, error) {
		return db.deleteLegacyServiceEvent(ctx, userID, eventID)
	}, func() ([]string, error) {
		return nil, db.deleteServiceEventDerived(ctx, userID, eventID)
	})
}

func (db *DB) deleteLegacyServiceEvent(ctx context.Context, userID, eventID string) ([]string, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin delete service event: %w", err)
	}
	defer tx.Rollback(ctx)
	var componentID string
	var intervalID *string
	// Lock the event first so a new receipt cannot be attached between
	// preserving the evidence and deleting the service with its cascade.
	err = tx.QueryRow(ctx, `SELECT s.component_id::text,s.interval_id::text FROM gear_service_events s
 JOIN gear_components c ON c.id=s.component_id
 WHERE s.id=$1 AND c.user_id=$2 FOR UPDATE OF s`, eventID, userID).Scan(&componentID, &intervalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrServiceEventNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock service event: %w", err)
	}
	// Photos of the service go with it. Every other document belongs to the
	// account and stays with the part the service was done on.
	if _, err = tx.Exec(ctx, `UPDATE gear_documents SET service_event_id=NULL,component_id=COALESCE(component_id,$3)
 WHERE user_id=$2 AND service_event_id=$1 AND doc_type <> 'photo'`, eventID, userID, componentID); err != nil {
		return nil, fmt.Errorf("retain service documents: %w", err)
	}
	files, err := deleteSubjectPhotos(ctx, tx, userID, `service_event_id=$2`, eventID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gear_service_events WHERE id=$1`, eventID); err != nil {
		return nil, fmt.Errorf("delete service event: %w", err)
	}
	if intervalID != nil {
		if err := recomputeServiceIntervalAfterEventDelete(ctx, tx, componentID, *intervalID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit delete service event: %w", err)
	}
	return files, nil
}

func recomputeServiceIntervalAfterEventDelete(ctx context.Context, tx pgx.Tx, componentID, intervalID string) error {
	var metricKey string
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(metric_key, interval_type) FROM gear_service_intervals WHERE id = $1 AND component_id = $2`,
		intervalID, componentID,
	).Scan(&metricKey); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("load service interval metric: %w", err)
	}

	var performedAt time.Time
	var value float64
	err := tx.QueryRow(ctx, `
		SELECT performed_at,
		       COALESCE((metric_snapshot ->> $2)::double precision, 0)
		  FROM gear_service_events
		 WHERE interval_id = $1
		   AND component_id = $3
		 ORDER BY performed_at DESC, created_at DESC
		 LIMIT 1`,
		intervalID, metricKey, componentID,
	).Scan(&performedAt, &value)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = tx.Exec(ctx, `
			UPDATE gear_service_intervals
			   SET last_service_at = NULL,
			       last_service_metric_value = 0,
			       last_service_distance_m = CASE WHEN metric_key = 'distance_m' THEN 0 ELSE last_service_distance_m END
			 WHERE id = $1 AND component_id = $2`,
			intervalID, componentID,
		)
		if err != nil {
			return fmt.Errorf("reset service interval after event delete: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("find previous service event: %w", err)
	}
	_, err = tx.Exec(ctx, `
		UPDATE gear_service_intervals
		   SET last_service_at = $1,
		       last_service_metric_value = $2,
		       last_service_distance_m = CASE WHEN metric_key = 'distance_m' THEN $2 ELSE last_service_distance_m END
		 WHERE id = $3 AND component_id = $4`,
		performedAt, value, intervalID, componentID,
	)
	if err != nil {
		return fmt.Errorf("restore service interval after event delete: %w", err)
	}
	return nil
}

const serviceIntervalSelectCols = `id, component_id, name, interval_type, metric_key, interval_value,
	is_recurring, last_service_at::text, last_service_distance_m, last_service_metric_value, next_due_at::text`

func scanServiceInterval(row pgx.Row) (*model.GearServiceInterval, error) {
	return scanOptionalRow(row, scanServiceIntervalRow)
}

func scanServiceIntervalRow(interval *model.GearServiceInterval, row pgx.Row) error {
	return row.Scan(serviceIntervalFields(interval)...)
}

func serviceIntervalFields(interval *model.GearServiceInterval) []any {
	return []any{
		&interval.ID, &interval.ComponentID, &interval.Name, &interval.IntervalType, &interval.MetricKey,
		&interval.IntervalValue, &interval.IsRecurring, &interval.LastServiceAt,
		&interval.LastServiceDistanceM, &interval.LastServiceMetricValue, &interval.NextDueAt,
	}
}

// readServiceIntervals lists the intervals of a part with the use since the
// last service, evaluated like the maintenance reminders.
func readServiceIntervals(ctx context.Context, tx pgx.Tx, owner, componentID string) ([]model.GearServiceInterval, error) {
	rows, err := tx.Query(ctx, maintenanceEvaluationSQL+`
		 SELECT `+serviceIntervalSelectCols+`,
		        (SELECT e.current_value FROM evaluated e WHERE e.interval_id = i.id)
		 FROM gear_service_intervals i
		 WHERE component_id = @component_id
		 ORDER BY name`, GearMaintenanceFilter{ComponentID: componentID, IncludeRetired: true}.args(owner))
	if err != nil {
		return nil, fmt.Errorf("list service intervals: %w", err)
	}
	return scanList(rows, func(interval *model.GearServiceInterval, row pgx.Row) error {
		return row.Scan(append(serviceIntervalFields(interval), &interval.CurrentValue)...)
	}, "service interval", "service intervals")
}

func checkServiceInterval(name, metric *string, value *float64) error {
	// The database stores no NUL character.
	if name != nil && strings.ContainsRune(*name, 0) {
		return fmt.Errorf("%w: unreadable name", ErrServiceInterval)
	}
	if metric != nil && !gearmetrics.Metric(*metric).Is(gearmetrics.Interval) {
		return fmt.Errorf("%w: unsupported metric %q", ErrServiceInterval, *metric)
	}
	if value != nil && *value <= 0 {
		return fmt.Errorf("%w: the value must be positive", ErrServiceInterval)
	}
	return nil
}

// serviceIntervalError tells values the caller has to correct from a failing
// database.
func serviceIntervalError(err error) error {
	switch {
	case isUnreadableValue(err):
		return fmt.Errorf("%w: unreadable value or date", ErrServiceInterval)
	case isForeignKeyViolation(err, "gear_service_intervals_component_id_fkey"):
		return ErrComponentNotFound // deleted meanwhile
	}
	return err
}

// CreateServiceInterval plans recurring or single work on a part. A switched
// account plans it as a task in the workshop journal.
func (db *DB) CreateServiceInterval(ctx context.Context, componentID string, create *model.GearServiceIntervalCreate) (*model.GearServiceInterval, error) {
	if err := checkServiceInterval(&create.Name, &create.MetricKey, &create.IntervalValue); err != nil {
		return nil, err
	}
	owner, _, err := db.componentOwner(ctx, componentID)
	if err != nil {
		return nil, err
	}
	return translateWorkshop(ctx, db, owner, func() (*model.GearServiceInterval, error) {
		return db.createLegacyServiceInterval(ctx, componentID, create)
	}, func() (*model.GearServiceInterval, error) {
		return db.createServiceIntervalDerived(ctx, owner, componentID, create)
	})
}

func (db *DB) createLegacyServiceInterval(ctx context.Context, componentID string, create *model.GearServiceIntervalCreate) (*model.GearServiceInterval, error) {
	isRecurring := true
	if create.IsRecurring != nil {
		isRecurring = *create.IsRecurring
	}
	interval, err := scanServiceInterval(db.Pool.QueryRow(ctx, `
		INSERT INTO gear_service_intervals (component_id, name, interval_type, metric_key, interval_value, is_recurring, last_service_at)
		VALUES ($1, $2, $3, $3, $4, $5, $6)
		RETURNING `+serviceIntervalSelectCols,
		componentID, create.Name, create.MetricKey, create.IntervalValue, isRecurring, create.LastServiceAt,
	))
	if err != nil {
		return nil, fmt.Errorf("create service interval: %w", serviceIntervalError(err))
	}
	return interval, nil
}

// UpdateServiceInterval changes the stated settings of the user's interval.
// It returns nil for an unknown one. A switched account corrects the task in
// the workshop journal.
func (db *DB) UpdateServiceInterval(ctx context.Context, userID, intervalID string, update *model.GearServiceIntervalUpdate) (*model.GearServiceInterval, error) {
	if err := checkServiceInterval(update.Name, update.MetricKey, update.IntervalValue); err != nil {
		return nil, err
	}
	return translateWorkshop(ctx, db, userID, func() (*model.GearServiceInterval, error) {
		return db.updateLegacyServiceInterval(ctx, userID, intervalID, update)
	}, func() (*model.GearServiceInterval, error) {
		return db.updateServiceIntervalDerived(ctx, userID, intervalID, update)
	})
}

func (db *DB) updateLegacyServiceInterval(ctx context.Context, userID, intervalID string, update *model.GearServiceIntervalUpdate) (*model.GearServiceInterval, error) {
	b := newSetBuilder(1)
	if update.Name != nil {
		b.Set("name", *update.Name)
	}
	if update.MetricKey != nil {
		b.Set("metric_key", *update.MetricKey)
		b.Set("interval_type", *update.MetricKey)
	}
	if update.IntervalValue != nil {
		b.Set("interval_value", *update.IntervalValue)
	}
	if update.IsRecurring != nil {
		b.Set("is_recurring", *update.IsRecurring)
	}
	if update.LastServiceAt != nil {
		b.Set("last_service_at", *update.LastServiceAt)
	}
	const owned = `component_id IN (SELECT id FROM gear_components WHERE user_id = $%d)`
	args := append(b.Args(), intervalID, userID)
	query := `SELECT ` + serviceIntervalSelectCols + ` FROM gear_service_intervals WHERE id = $1 AND ` + fmt.Sprintf(owned, 2)
	if b.HasSets() {
		query = fmt.Sprintf(`UPDATE gear_service_intervals SET %s WHERE id = $%d AND `+owned+` RETURNING `+serviceIntervalSelectCols, b.Clause(), b.NextIdx(), b.NextIdx()+1)
	}
	interval, err := scanServiceInterval(db.Pool.QueryRow(ctx, query, args...))
	if err != nil {
		return nil, fmt.Errorf("update service interval: %w", serviceIntervalError(err))
	}
	return interval, nil
}

// DeleteServiceInterval deletes the user's interval and keeps the work done
// for it. A switched account removes the task in the workshop journal.
func (db *DB) DeleteServiceInterval(ctx context.Context, userID, intervalID string) error {
	return translateWorkshopWrite(ctx, db, userID, func() error {
		return db.deleteLegacyServiceInterval(ctx, userID, intervalID)
	}, func() error {
		return db.deleteServiceIntervalDerived(ctx, userID, intervalID)
	})
}

func (db *DB) deleteLegacyServiceInterval(ctx context.Context, userID, intervalID string) error {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM gear_service_intervals i USING gear_components c
 WHERE i.id = $1 AND c.id = i.component_id AND c.user_id = $2`, intervalID, userID)
	if err != nil {
		return fmt.Errorf("delete service interval: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrServiceEventNotFound
	}
	return nil
}

// VerifyServiceEventOwnership returns nil if the service event's component belongs to the user.
func (db *DB) VerifyServiceEventOwnership(ctx context.Context, eventID, userID string) error {
	var id string
	return db.Pool.QueryRow(ctx,
		`SELECT gse.id FROM gear_service_events gse
		 JOIN gear_components gc ON gse.component_id = gc.id
		 WHERE gse.id = $1 AND gc.user_id = $2`, eventID, userID,
	).Scan(&id)
}
