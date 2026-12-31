package geonotice

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// retries repeat a failed load for more than three hours: a source can be
// down for maintenance, and only then admins get a message.
var retries = []time.Duration{5 * time.Minute, 15 * time.Minute, 40 * time.Minute, time.Hour, 75 * time.Minute}

// Task returns the scheduled task that loads the source. A run that an admin
// starts loads the whole stock.
func (s Source) Task(db *pgxpool.Pool) tasks.Definition {
	return tasks.Definition{
		Work:             dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Maps},
		Key:              s.TaskKey,
		Scope:            tasks.ScopeSystem,
		Locality:         tasks.Cluster,
		MaxRuntime:       10 * time.Minute,
		Retry:            retries,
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
}
