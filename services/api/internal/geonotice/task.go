package geonotice

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Task returns the scheduled task that loads the source. A run that an admin
// starts loads the whole stock.
func (s Source) Task(db *pgxpool.Pool) tasks.Definition {
	def := tasks.Definition{
		Work:             dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Maps},
		Key:              s.TaskKey,
		Scope:            tasks.ScopeSystem,
		Locality:         tasks.Cluster,
		MaxRuntime:       10 * time.Minute,
		Retry:            s.Retry,
		RetryInterrupted: true,
		Run: func(ctx context.Context, rc tasks.RunContext) error {
			return s.Run(ctx, db, time.Now(), rc.AdminRequested(), rc.Reporter.SetMessage)
		},
		Builtin: &tasks.BuiltinSchedule{
			Key:        s.TaskKey,
			Timing:     tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: int(s.Every / time.Second)},
			RunAtStart: true,
		},
	}
	if s.Snapshot != nil {
		// Reject the request before queueing it. The worker checks again
		// because the administrator may turn the source off in the meantime.
		def.RunNow = func(ctx context.Context) error {
			allowed, _, err := s.snapshotAllowed(dbaccount.System(ctx, dbaccount.Maps), db)
			if err != nil || !allowed {
				return errors.New("weather warning source unavailable")
			}
			return nil
		}
	}
	return def
}
