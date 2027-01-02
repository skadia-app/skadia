package geonotice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// SnapshotFeed retrieves the signal and the stock in one request. A tag
// may only confirm a previous success, never recover from an error.
type SnapshotFeed interface {
	Fetch(context.Context, string) (Snapshot, error)
}

type Snapshot struct {
	Entries    []Entry
	Tag        string
	Produced   time.Time
	Unchanged  bool
	Unmapped   int
	RetryAfter time.Duration
}

const (
	reservationLife  = time.Minute
	maxProductionAge = 15 * time.Minute
)

var errLicense = errors.New("unchecked notice license")

// A reserved start is unique within a source: even two manual starts
// on different servers share one minimum interval.
type reservation struct {
	start    time.Time
	tag      string
	produced *time.Time
}

func (s Source) refreshSnapshot(ctx context.Context, db *pgxpool.Pool, full bool) error {
	var r reservation
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		return s.reserveSnapshot(ctx, tx, full, &r)
	})
	if err != nil || r.start.IsZero() {
		return err
	}
	fetch, cancel := context.WithTimeout(ctx, 30*time.Second)
	snap, loadErr := s.Snapshot.Fetch(fetch, r.tag)
	cancel()
	var st stock
	if loadErr == nil && !snap.Unchanged {
		st, loadErr = s.snapshotStock(snap)
	}
	return s.finishSnapshot(ctx, db, r, snap, st, loadErr)
}

func (s Source) snapshotStock(snap Snapshot) (stock, error) {
	st, err := s.sort(snap.Entries, 0)
	if st.left.unlicensed > 0 {
		return stock{}, errLicense
	}
	if err == nil && len(st.store) != len(snap.Entries) {
		return stock{}, errors.New("incomplete snapshot")
	}
	return st, err
}

func (s Source) reserveSnapshot(ctx context.Context, tx pgx.Tx, full bool, r *reservation) error {
	enabled, changed, err := s.snapshotAllowed(ctx, tx)
	if err != nil || !enabled {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO geo_notice_sources(key) VALUES ($1) ON CONFLICT DO NOTHING`, s.Key); err != nil {
		return err
	}
	var prior, next, loaded *time.Time
	var signal, problem string
	err = tx.QueryRow(ctx, `SELECT reserved_at,next_request_at,loaded_from,produced_at,coalesce(entity_tag,''),coalesce(signal,''),coalesce(load_error,'')
   FROM geo_notice_sources WHERE key=$1 FOR UPDATE`, s.Key).Scan(&prior, &next, &loaded, &r.produced, &r.tag, &signal, &problem)
	if err != nil {
		return err
	}
	now, err := dbTime(ctx, tx)
	if err != nil {
		return err
	}
	if next != nil && now.Before(*next) {
		if problem != "" || prior != nil && !now.Before(prior.Add(reservationLife)) {
			return &tasks.SkippedError{Reason: "waiting for the next permitted request", RetryAfter: next.Sub(now), PreserveFailures: true}
		}
		return nil
	}
	r.start = now
	if prior != nil && prior.After(changed) {
		problem = "interrupted"
	}
	if full || loaded == nil || !loaded.After(changed) || problem != "" || r.produced == nil || signal != snapshotSignal(now) || !now.Before(r.produced.Add(maxProductionAge)) {
		r.tag = ""
	}
	_, err = tx.Exec(ctx, `UPDATE geo_notice_sources SET reserved_at=$2,next_request_at=$3,load_error=nullif($4,''), failed_at=CASE WHEN $4='interrupted' THEN $2::timestamptz ELSE failed_at END WHERE key=$1`, s.Key, now, now.Add(s.Every), problem)
	return err
}

func snapshotSignal(now time.Time) string {
	return signalOf(now.UTC(), "snapshot")
}

// snapshotAllowed holds the switch through the transaction at reservation
// and publication. Admission of a manual request only needs a statement lock.
func (s Source) snapshotAllowed(ctx context.Context, db database.Querier) (bool, time.Time, error) {
	var enabled bool
	var changed time.Time
	err := db.QueryRow(ctx, `SELECT enabled,changed_at FROM geo_notice_switches WHERE key=$1 FOR SHARE`, s.Key).Scan(&enabled, &changed)
	return enabled && s.weatherPermitted(), changed, err
}

func dbTime(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var now time.Time
	err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	return now.UTC(), err
}

func (r reservation) validate(snap Snapshot, now time.Time) error {
	if snap.Unchanged {
		if r.tag == "" || r.produced == nil || snap.Tag != "" && snap.Tag != r.tag || !snap.Produced.IsZero() && !snap.Produced.Equal(*r.produced) {
			return errors.New("unexpected conditional response")
		}
		snap.Produced = *r.produced
	}
	if snap.Produced.IsZero() || r.produced != nil && snap.Produced.Before(*r.produced) || snap.Produced.After(now.Add(time.Minute)) || !now.Before(snap.Produced.Add(maxProductionAge)) {
		return errors.New("invalid or outdated production time")
	}
	return nil
}

func (s Source) currentReservation(ctx context.Context, tx pgx.Tx, r reservation, wait time.Duration) (bool, time.Time, error) {
	enabled, changed, err := s.snapshotAllowed(ctx, tx)
	if err != nil {
		return false, time.Time{}, err
	}
	var active *time.Time
	if err = tx.QueryRow(ctx, `SELECT reserved_at FROM geo_notice_sources WHERE key=$1 FOR UPDATE`, s.Key).Scan(&active); err != nil {
		return false, time.Time{}, err
	}
	now, err := dbTime(ctx, tx)
	if err != nil {
		return false, time.Time{}, err
	}
	// A service hold-off binds every process, even if a switch change
	// or a new reservation prevents this load from publishing.
	if wait > 0 {
		_, err = tx.Exec(ctx, `UPDATE geo_notice_sources SET next_request_at=greatest(next_request_at,$2) WHERE key=$1`, s.Key, now.Add(wait))
	}
	return enabled && r.start.After(changed) && active != nil && active.Equal(r.start), now, err
}

// finishSnapshot takes the same locks in the same order. A savepoint
// lets an invalid polygon roll back the whole replacement while still
// recording that the last stock must disappear.
func (s Source) finishSnapshot(ctx context.Context, db *pgxpool.Pool, r reservation, snap Snapshot, st stock, loadErr error) error {
	var result error
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		current, now, err := s.currentReservation(ctx, tx, r, snap.RetryAfter)
		if err != nil || !current {
			return err
		}
		if !now.Before(r.start.Add(reservationLife)) {
			result = errors.New("snapshot reservation expired")
			return nil
		}
		if loadErr == nil {
			loadErr = s.publishSnapshot(ctx, tx, r, snap, st, now)
		}
		problem := ""
		if loadErr != nil {
			result = fmt.Errorf("read snapshot: %w", loadErr)
			problem = "failed"
			if errors.Is(loadErr, errLicense) {
				problem = "license"
			}
		}
		end, err := dbTime(ctx, tx)
		if err != nil {
			return err
		}
		if !end.Before(r.start.Add(reservationLife)) {
			return errors.New("snapshot reservation expired")
		}
		_, err = tx.Exec(ctx, `UPDATE geo_notice_sources SET reserved_at=NULL, next_request_at=greatest(next_request_at,$2),
    load_error=nullif($3,''),failed_at=CASE WHEN $3<>'' THEN $4::timestamptz END,last_success_at=CASE WHEN $3='' THEN $4::timestamptz ELSE last_success_at END WHERE key=$1`,
			s.Key, end.Add(max(s.Every, snap.RetryAfter)), problem, end)
		return err
	})
	return errors.Join(err, result)
}

func (s Source) publishSnapshot(ctx context.Context, tx pgx.Tx, r reservation, snap Snapshot, st stock, now time.Time) error {
	if err := r.validate(snap, now); err != nil || snap.Unchanged {
		return err
	}
	return pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
		if err := s.replace(ctx, inner, st, snapshotSignal(r.start), now); err != nil {
			return err
		}
		_, err := inner.Exec(ctx, `UPDATE geo_notice_sources SET entity_tag=$2,produced_at=$3,loaded_from=$4,unmapped=$5 WHERE key=$1`, s.Key, snap.Tag, snap.Produced, r.start, snap.Unmapped)
		return err
	})
}
