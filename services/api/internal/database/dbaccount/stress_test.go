package dbaccount

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

// Many accounts share few sessions. Each round observes real session
// settings before and after a transaction, including aborted transactions.
func TestStressAccounts(t *testing.T) {
	pool, _ := switchPool(t, Strict, 3, 0)
	db := pool.Config().ConnConfig.Database
	const workers, rounds = 20, 24
	var done, aborted, cancelled atomic.Int64
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			id := fmt.Sprintf("00000000-0000-4000-9000-%012d", w+1)
			for step := range rounds {
				c := As(t.Context(), id)
				want := accountStamp(id)
				switch (w + step) % 6 {
				case 0:
					c = AsReadOnly(c)
					want.role, want.read = dbrole.Readonly, true
				case 1:
					c = System(c, Compare)
					want = stamp{role: dbrole.Tiles, path: "public"}
				case 2:
					c = AsAgent(c)
					want.role = dbrole.SQLAgent
				case 3:
					c = AsGuest(c)
					want.account = ""
				case 4:
					c = WithLink(Authenticated(t.Context(), id, true, true), digest)
					want.admin, want.link = true, digest
				}
				err := pgx.BeginFunc(c, pool, func(tx pgx.Tx) error {
					if err := checkSession(c, tx, db, want); err != nil {
						return err
					}
					switch step % 4 {
					case 0:
						_, err := tx.Exec(c, "SELECT 1/0")
						return err
					case 1:
						short, cancel := context.WithTimeout(c, 2*time.Millisecond)
						defer cancel()
						_, err := tx.Exec(short, "SELECT pg_sleep(0.1)")
						return err
					default:
						return checkSession(t.Context(), tx, db, want)
					}
				})
				if step%4 < 2 && err == nil {
					t.Errorf("worker %d step %d: expected an interrupted statement", w, step)
					return
				}
				switch step % 4 {
				case 0:
					if pg, ok := errors.AsType[*pgconn.PgError](err); ok && pg.Code == "22012" {
						aborted.Add(1)
						err = nil
					}
				case 1:
					if errors.Is(err, context.DeadlineExceeded) {
						cancelled.Add(1)
						err = nil
					}
				}
				if err != nil {
					t.Errorf("worker %d step %d: %v", w, step, err)
					return
				}
				if err = checkSession(c, pool, db, want); err != nil {
					t.Errorf("worker %d step %d: %v", w, step, err)
					return
				}
				done.Add(1)
			}
		})
	}
	wg.Wait()
	if done.Load() != workers*rounds || aborted.Load() != workers*rounds/4 || cancelled.Load() != workers*rounds/4 {
		t.Fatalf("completed %d, aborted %d, cancelled %d", done.Load(), aborted.Load(), cancelled.Load())
	}
}

// Interrupt exactly the selected protocol write. During checkout the
// driver's cancellation handler sets a deadline before the write proceeds.
type cancelWrite struct {
	net.Conn
	cancel   context.CancelFunc
	restore  bool
	deadline chan struct{}
}

func (c *cancelWrite) SetDeadline(t time.Time) error {
	err := c.Conn.SetDeadline(t)
	if !t.IsZero() {
		select {
		case c.deadline <- struct{}{}:
		default:
		}
	}
	return err
}

func (c *cancelWrite) Write(p []byte) (int, error) {
	if c.restore && bytes.Contains(p, []byte("SET LOCAL app.current_user_id = '"+a+"'")) {
		c.cancel()
	} else if !c.restore && bytes.Contains(p, []byte("SET ROLE ")) {
		c.cancel()
		select {
		case <-c.deadline:
		case <-time.After(5 * time.Second):
			return 0, errors.New("missing cancellation deadline")
		}
	}
	return c.Conn.Write(p)
}

func TestCancelBinding(t *testing.T) {
	for name, restore := range map[string]bool{"bind": false, "restore": true} {
		t.Run(name, func(t *testing.T) {
			pool, s := switchPool(t, Strict, 1, 0)
			cfg := pool.Config().ConnConfig
			own := As(t.Context(), a)
			ctx, cancel := context.WithCancel(own)
			defer cancel()
			cfg.AfterNetConnect = func(_ context.Context, _ *pgconn.Config, c net.Conn) (net.Conn, error) {
				return &cancelWrite{c, cancel, restore, make(chan struct{}, 1)}, nil
			}
			conn, err := s.Connect(ctx, cfg)
			if !restore {
				if conn != nil || !errors.Is(err, context.Canceled) {
					t.Fatalf("binding: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(own)
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(own)
			if err = s.InSystem(ctx, tx, Compare, func(context.Context) error { return nil }); err != nil || ctx.Err() == nil {
				t.Fatalf("restore: %v, context: %v", err, ctx.Err())
			}
			if err = checkSession(own, tx, cfg.Database, accountStamp(a)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
