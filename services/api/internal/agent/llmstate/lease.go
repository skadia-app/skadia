package llmstate

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

var (
	ErrBusy        = errors.New("backend evaluation already in progress")
	ErrChanged     = errors.New("role configuration changed")
	ErrUnavailable = errors.New("evaluation coordination unavailable")
)

type Lease struct {
	*Backend
	owner    uuid.UUID
	role     string
	revision int64
	interval time.Duration
	cancel   context.CancelCauseFunc
	stopped  chan struct{}
}

func (b *Backend) Acquire(parent context.Context, role string, revision int64, rpm int) (context.Context, *Lease, error) {
	if b == nil || rpm < 0 || rpm > 600 {
		return parent, nil, ErrUnavailable
	}
	l := &Lease{Backend: b, owner: uuid.New(), role: role, revision: revision, stopped: make(chan struct{})}
	if rpm > 0 {
		l.interval = time.Minute / time.Duration(rpm)
	}
	start := time.Now()
	ctx, cancel := stateQuery(parent)
	defer cancel()
	tag, err := b.pool.Exec(ctx, `INSERT INTO llm_backend_state AS s (scope,owner,lease_until)
  VALUES($1,$2,clock_timestamp()+interval '45 seconds')
  ON CONFLICT(scope) DO UPDATE SET owner=EXCLUDED.owner,lease_until=clock_timestamp()+interval '45 seconds',
  updated_at=clock_timestamp() WHERE (s.owner IS NULL OR s.lease_until<=clock_timestamp())
  AND s.blocked_until<=clock_timestamp()`, b.quota, l.owner)
	if err != nil {
		return parent, nil, ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		if err := b.check(ctx); err != nil {
			return parent, nil, err
		}
		return parent, nil, ErrBusy
	}
	run, stop := context.WithCancelCause(parent)
	l.cancel = stop
	go l.maintain(run, start)
	return run, l, nil
}

func (l *Lease) maintain(ctx context.Context, start time.Time) {
	defer close(l.stopped)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	// This alarm can cancel HTTP and lock waits independently of the renew query.
	watchdog := time.AfterFunc(time.Until(start.Add(40*time.Second)), func() { l.cancel(ErrUnavailable) })
	defer watchdog.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			started := time.Now()
			query, cancel := stateQuery(ctx)
			tag, err := l.pool.Exec(query, `UPDATE llm_backend_state SET lease_until=clock_timestamp()+interval '45 seconds',
    updated_at=clock_timestamp() WHERE scope=$1 AND owner=$2 AND lease_until>clock_timestamp()`, l.quota, l.owner)
			cancel()
			if err != nil || tag.RowsAffected() != 1 {
				l.cancel(ErrUnavailable)
				return
			}
			watchdog.Reset(time.Until(started.Add(40 * time.Second)))
		}
	}
}

func (l *Lease) Release() {
	l.cancel(context.Canceled)
	<-l.stopped
	ctx, cancel := stateQuery(context.Background())
	defer cancel()
	if _, err := l.pool.Exec(ctx, `UPDATE llm_backend_state SET owner=NULL,lease_until=NULL,updated_at=clock_timestamp()
 WHERE scope=$1 AND owner=$2`, l.quota, l.owner); err != nil {
		recordFailure("release")
		return
	}
	if _, err := l.pool.Exec(ctx, cleanup); err != nil {
		recordFailure("cleanup")
	}
}

// Guard is called before locking the role and again just before writing a
// report. The evaluation store separately checks the revision under lock.
func (l *Lease) Guard(ctx context.Context, tx pgx.Tx) error {
	var valid bool
	err := dbaccount.InSystem(ctx, tx, dbaccount.Common, func(ctx context.Context) error {
		return tx.QueryRow(ctx, `SELECT owner=$2 AND lease_until>clock_timestamp() FROM llm_backend_state
 WHERE scope=$1 FOR UPDATE`, l.quota, l.owner).Scan(&valid)
	})
	if err != nil || !valid {
		return ErrUnavailable
	}
	return nil
}

// Reserve waits outside the transaction and rechecks both rows before every
// POST. A canceled reservation still counts towards the requested spacing.
func (l *Lease) Reserve(ctx context.Context, waiting func()) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		delay, err := l.reserve(ctx)
		if err != nil || delay <= 0 {
			return err
		}
		if waiting != nil {
			waiting()
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (l *Lease) reserve(parent context.Context) (time.Duration, error) {
	ctx, cancel := stateQuery(parent)
	defer cancel()
	var micros int64
	err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		if err := l.Guard(ctx, tx); err != nil {
			return err
		}
		var revision int64
		// Only the role lock needs configuration write privileges.
		err := dbaccount.InSystem(ctx, tx, dbaccount.Admin, func(ctx context.Context) error {
			return tx.QueryRow(ctx, `SELECT revision FROM llm_system_config WHERE role=$1 FOR UPDATE`, l.role).Scan(&revision)
		})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && revision != l.revision {
			return ErrChanged
		}
		if err != nil {
			return ErrUnavailable
		}
		var seconds int64
		var code string
		err = tx.QueryRow(ctx, `SELECT COALESCE(blocked_code,''),
   CASE WHEN blocked_until>clock_timestamp() THEN ceil(extract(epoch FROM blocked_until-clock_timestamp()))::bigint ELSE 0 END,
   CASE WHEN next_eval_at>clock_timestamp() THEN ceil(extract(epoch FROM next_eval_at-clock_timestamp())*1000000)::bigint ELSE 0 END
   FROM llm_backend_state WHERE scope=$1 AND owner=$2 AND lease_until>clock_timestamp()`, l.quota, l.owner).Scan(&code, &seconds, &micros)
		if err != nil {
			return ErrUnavailable
		}
		if seconds > 0 {
			return &llmwire.LimitError{Code: code, RetryAfter: time.Duration(seconds) * time.Second}
		}
		if micros > 0 {
			return nil
		}
		tag, err := tx.Exec(ctx, `UPDATE llm_backend_state SET next_eval_at=clock_timestamp()+$3::bigint*interval '1 microsecond',
    updated_at=clock_timestamp() WHERE scope=$1 AND owner=$2 AND lease_until>clock_timestamp()`, l.quota, l.owner, (l.interval + time.Microsecond - 1).Microseconds())
		if err != nil || tag.RowsAffected() != 1 {
			return ErrUnavailable
		}
		return nil
	})
	if err != nil {
		if code, _ := llmwire.Limit(err); code != "" || errors.Is(err, ErrChanged) {
			return 0, err
		}
		return 0, ErrUnavailable
	}
	return time.Duration(micros) * time.Microsecond, nil
}
