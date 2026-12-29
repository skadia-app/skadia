package reencrypt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

// LockKey is the advisory lock of a run: one process at a time.
var LockKey = dbutil.AdvisoryLockKey("reencrypt credentials")

// Service stores the encrypted values of the database with the current key.
type Service struct {
	pool    *pgxpool.Pool
	secrets *secretstore.Ring
	pause   time.Duration
	wait    dbutil.SessionLockWait
	// settled: all runs are done. failing: the last run ended early or could not
	// update every value.
	settled, failing atomic.Bool
}

// New returns a service that has not run yet.
func New(pool *pgxpool.Pool, secrets *secretstore.Ring) *Service {
	return &Service{
		pool: pool, secrets: secrets, pause: 10 * time.Minute,
		wait: dbutil.SessionLockWait{Poll: time.Second, LogEvery: time.Minute, Limit: 5 * time.Minute},
	}
}

// Run does the work of a process after its start. It runs a second time after
// ten minutes, because a process with the keys from before may still store
// values while it shuts down, and then until a run succeeds. It does not go on
// after that: two processes with different keys would convert the values back and
// forth.
func (s *Service) Run(ctx context.Context) {
	for attempt := 1; s.secrets.CanSeal(); attempt++ {
		failed, err := s.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		s.failing.Store(err != nil || failed > 0)
		if err != nil {
			slog.Warn("stored credentials not converted to the current key, trying again later", "error", err)
		} else if attempt > 1 {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.pause):
		}
	}
	s.settled.Store(true)
}

// runOnce converts every value that is not stored with the current key.
// What cannot be read stays as it is. It returns how many values
// could not be updated, which is no reason to run again and again.
func (s *Service) runOnce(ctx context.Context) (int, error) {
	ctx = dbaccount.System(ctx, dbaccount.Rekey)
	lock, err := dbutil.WaitSessionLock(ctx, s.pool, LockKey, "reencrypt credentials", s.wait)
	if err != nil {
		return 0, err
	}
	defer lock.Unlock()
	conn := lock.Conn()
	allFailed := 0
	for _, c := range columns {
		values, err := c.values(ctx, conn, s.secrets.CurrentPrefix())
		if err != nil {
			return allFailed, err
		}
		converted, unusable, failed := 0, 0, 0
		var failure error
		for _, v := range values {
			sealed, err := s.reseal(c, v)
			if err != nil {
				unusable++
				continue
			}
			// Someone may have stored another value in the meantime, which stays.
			tag, err := conn.Exec(ctx,
				fmt.Sprintf(`UPDATE %s SET %s = $1 WHERE %s = $2 AND %[2]s = $3`, c.table, c.name, c.id), sealed, v.id, v.stored)
			if conn.Conn().IsClosed() || ctx.Err() != nil {
				return allFailed, errors.Join(err, ctx.Err())
			}
			if err != nil {
				failed, failure = failed+1, err
				continue
			}
			converted += int(tag.RowsAffected())
		}
		if converted > 0 {
			slog.Info("stored credentials converted to the current key", "table", c.table, "column", c.name, "values", converted)
		}
		if unusable > 0 {
			slog.Warn("stored credentials cannot be decrypted and stay as they are", "table", c.table, "column", c.name, "values", unusable)
		}
		if failed > 0 {
			slog.Error("stored credentials could not be updated", "table", c.table, "column", c.name, "values", failed, "error", failure)
			allFailed += failed
		}
	}
	return allFailed, nil
}

func (s *Service) reseal(c column, v value) (string, error) {
	place, err := c.binding(v.id, v.place)
	if err != nil {
		return "", err
	}
	plaintext, err := s.secrets.Open(place, v.stored)
	if err != nil {
		return "", err
	}
	return s.secrets.Seal(place, plaintext)
}
