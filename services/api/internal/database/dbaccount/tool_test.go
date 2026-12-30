package dbaccount

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func deniedErr(err error) bool {
	pg, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pg.Code == "42501"
}

func TestConfirmedWriteScope(t *testing.T) {
	setup := testdb.Open(t)
	owner, other := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, other} {
		if _, err := setup.Exec(t.Context(), "INSERT INTO users (id,username,registration_source) VALUES ($1,$1::uuid::text,'test')", id); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		_, _ = setup.Exec(ctx, "DELETE FROM background_jobs WHERE user_id = ANY($1)", []string{owner, other})
		_, _ = setup.Exec(ctx, "DELETE FROM users WHERE id = ANY($1::uuid[])", []string{owner, other})
	})
	if _, err := setup.Exec(t.Context(), `INSERT INTO agent_accesses (user_id,kind,read_scopes) VALUES ($1,'assistant','[]')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := setup.Exec(t.Context(), `INSERT INTO tags (user_id,name) VALUES ($1,'other')`, other); err != nil {
		t.Fatal(err)
	}

	// Reports: outer context inside the part, Compare for an agent, widening
	// from an agent, and two refused transitions, plus six denied operations in savepoints.
	pool, s := switchPool(t, Strict, 2, 9)
	db := pool.Config().ConnConfig.Database
	own := As(t.Context(), owner)
	agentStamp := stamp{role: roleAgent, account: owner, path: "skadia_account, public, pg_temp"}

	tx, err := pool.Begin(own)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	if _, err = tx.Exec(own, "SELECT pg_advisory_xact_lock(hashtext($1))", "action:"+owner); err != nil {
		t.Fatal(err)
	}
	var pid uint32
	if err = tx.QueryRow(own, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err = checkSession(own, tx, db, accountStamp(owner)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(own, `INSERT INTO agent_confirmations (session_id,tool_call_id,user_id,kind,tool_name,args,summary,metadata,status,expires_at)
	VALUES(gen_random_uuid(),'decision',$1,'write_tool','update_activity','{}','change','{}','pending',now()+interval '1 minute')`, owner); err != nil {
		t.Fatal(err)
	}
	const keyInsert = `INSERT INTO user_api_keys(user_id,name,key_prefix,key_hash,scopes)
	VALUES ($1,'synthetic',repeat('x',12),repeat($1::uuid::text,2)::varchar(64),ARRAY['read'])`
	const answer = `UPDATE agent_confirmations SET status='confirmed',source='user',resolved_at=now() WHERE user_id=$1 AND status='pending'`
	var seenOther int
	err = s.InAgent(own, tx, func(c context.Context) error {
		if err := checkSession(c, tx, db, agentStamp); err != nil {
			return err
		}
		if _, err := tx.Exec(own, "SELECT 1"); !errors.Is(err, ErrIdentity) {
			t.Errorf("outer context inside the part: %v", err)
		}
		if _, err := tx.Exec(c, `INSERT INTO tags (user_id,name) VALUES ($1,'kept')`, owner); err != nil {
			return err
		}
		if err := tx.QueryRow(c, `SELECT count(*) FROM tags WHERE user_id=$1`, other).Scan(&seenOther); err != nil {
			return err
		}
		// What the agent role must not reach, each in its own savepoint.
		for name, sql := range map[string]string{
			"access":  `UPDATE agent_accesses SET write_enabled=true WHERE user_id=$1`,
			"approve": answer, "create key": keyInsert,
			"confirm": `DELETE FROM agent_confirmations WHERE user_id=$1`,
			"key":     `DELETE FROM user_api_keys WHERE user_id=$1`,
			"audit":   `DELETE FROM agent_audit_log WHERE user_id=$1`,
		} {
			err := pgx.BeginFunc(c, tx, func(sp pgx.Tx) error {
				_, err := sp.Exec(c, sql, owner)
				return err
			})
			if !deniedErr(err) {
				t.Errorf("%s: agent role was not refused: %v", name, err)
			}
		}
		if err := s.InSystem(c, tx, Compare, func(context.Context) error { return nil }); !errors.Is(err, ErrInvalid) {
			t.Errorf("agent reached Compare: %v", err)
		}
		if err := s.InSystem(c, tx, Common, func(in context.Context) error {
			return checkSession(in, tx, db, stamp{role: roleSystem + "common", path: "skadia_task, public, pg_temp"})
		}); err != nil {
			return err
		}
		if err := s.InAgent(c, tx, func(context.Context) error { return nil }); !errors.Is(err, ErrInvalid) {
			t.Errorf("nested narrowing: %v", err)
		}
		// A second connection of the tool, while the first holds the lock.
		second, err := pool.Begin(c)
		if err != nil {
			return err
		}
		defer second.Rollback(context.WithoutCancel(c))
		return checkSession(c, second, db, agentStamp)
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenOther != 0 {
		t.Errorf("agent saw %d tags of another account", seenOther)
	}
	if err = checkSession(own, tx, db, accountStamp(owner)); err != nil {
		t.Fatal("after the part: ", err)
	}
	var locks int
	if err = setup.QueryRow(t.Context(), "SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND pid=$1 AND granted", pid).Scan(&locks); err != nil || locks != 1 {
		t.Fatalf("advisory lock after the part: %d %v", locks, err)
	}
	for _, query := range []string{keyInsert, answer} {
		if tag, err := tx.Exec(own, query, owner); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("account operation: %v", err)
		}
	}
	// The core reserves the job in the same transaction, as the account.
	var job string
	if err = tx.QueryRow(own, `INSERT INTO background_jobs (user_id,job_type,status,progress_total) VALUES ($1,'rule_apply','running',0) RETURNING id`, owner).Scan(&job); err != nil {
		t.Fatal(err)
	}
	// A failing part and a panicking part leave the transaction to the account.
	stop := errors.New("stop")
	err = s.InAgent(own, tx, func(c context.Context) error {
		if _, err := tx.Exec(c, `INSERT INTO tags (user_id,name) VALUES ($1,'undone')`, owner); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() != "tool" {
				t.Fatal("missing tool panic")
			}
		}()
		_ = s.InAgent(own, tx, func(c context.Context) error {
			if _, err := tx.Exec(c, `INSERT INTO tags (user_id,name) VALUES ($1,'panicked')`, owner); err != nil {
				return err
			}
			panic("tool")
		})
	}()
	if err = checkSession(own, tx, db, accountStamp(owner)); err != nil {
		t.Fatal("after failure and panic: ", err)
	}
	interrupted, cancel := context.WithCancel(own)
	err = s.InAgent(interrupted, tx, func(c context.Context) error { cancel(); return c.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	if err = checkSession(own, tx, db, accountStamp(owner)); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(own); err != nil {
		t.Fatal(err)
	}
	var tags, jobs, rolledBack int
	if err = setup.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM tags WHERE user_id=$1 AND name='kept'),
 (SELECT count(*) FROM tags WHERE user_id=$1 AND name IN ('undone','panicked')),
 (SELECT count(*) FROM background_jobs WHERE id=$2::uuid AND user_id=$1::text)`, owner, job).Scan(&tags, &rolledBack, &jobs); err != nil {
		t.Fatal(err)
	}
	if tags != 1 || jobs != 1 || rolledBack != 0 {
		t.Fatalf("committed: kept=%d jobs=%d undone=%d", tags, jobs, rolledBack)
	}

}

func TestToolAccount(t *testing.T) {
	id := uuid.NewString()
	own := As(t.Context(), id)
	for _, mode := range []Mode{Off, Report, Strict} {
		s := NewSwitch(mode)
		for _, parent := range []context.Context{t.Context(), own, Authenticated(t.Context(), id, true, true)} {
			ctx, err := s.ToolAccount(parent, id)
			if err != nil || wanted(ctx).account != id {
				t.Fatalf("bind: %v", err)
			}
		}
		for _, parent := range []context.Context{As(t.Context(), uuid.NewString()), AsGuest(own), System(own, Common),
			AsReadOnly(own), AsAgent(own), Setup(t.Context()), As(own, uuid.NewString()), identity{base: roleAccount, account: id}.replace(t.Context())} {
			_, err := s.ToolAccount(parent, id)
			if (err != nil) != s.Enabled() {
				t.Fatalf("mode %v, caller %+v: %v", mode, wanted(parent), err)
			}
		}
		if s.off() && s.Reports() != 0 {
			t.Fatal("diagnostics while disabled")
		}
	}
}

func TestSavedWork(t *testing.T) {
	id := uuid.NewString()
	type key struct{}
	request, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, true))
	own := WithLink(Authenticated(request, id, true, true), "sha256:"+strings.Repeat("a", 64))
	call := AsAgent(own)
	cancel()
	for _, mode := range []Mode{Off, Report, Strict} {
		s := NewSwitch(mode)
		work, err := s.SavedWork(call)
		if err != nil || work.Err() != nil || work.Value(key{}) != nil || wanted(work) != wanted(As(t.Context(), id)) {
			t.Fatalf("mode %v did not produce fresh account work: %v", mode, err)
		}
		for _, bad := range []context.Context{own, AsGuest(call), AsReadOnly(call), System(call, Common), Setup(t.Context()), As(call, uuid.NewString()), t.Context()} {
			if _, err := s.SavedWork(bad); (err != nil) != s.Enabled() {
				t.Errorf("mode %v caller %+v: %v", mode, wanted(bad), err)
			}
		}
		if s.off() && s.Reports() != 0 {
			t.Fatal("diagnostics while disabled")
		}
	}
}

func TestFollowUp(t *testing.T) {
	setup := testdb.Open(t)
	owner := uuid.NewString()
	if _, err := setup.Exec(t.Context(), "INSERT INTO users (id,username,registration_source) VALUES ($1,$1::uuid::text,'test')", owner); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = setup.Exec(context.WithoutCancel(t.Context()), "DELETE FROM users WHERE id=$1", owner)
	})
	// Reports: work from a nested transaction, and from a transaction that
	// the agent began itself.
	pool, s := switchPool(t, Strict, 2, 2)
	db := pool.Config().ConnConfig.Database
	own := As(t.Context(), owner)
	tx, err := pool.Begin(own)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	tags := func() (n int) {
		t.Helper()
		if err := tx.QueryRow(own, "SELECT count(*) FROM tags WHERE user_id=$1", owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	var order []string
	note := func(name string) func(context.Context) error {
		return func(ctx context.Context) error {
			order = append(order, name)
			// The account has its rights back, and its context is accepted.
			return checkSession(ctx, tx, db, accountStamp(owner))
		}
	}
	if waits, err := FollowUp(own, tx, note("account")); err != nil || waits || len(order) != 1 || AgentBound(tx) {
		t.Fatalf("outside a lent part: waits=%v order=%v: %v", waits, order, err)
	}
	order = nil
	err = s.InAgent(own, tx, func(c context.Context) error {
		if !AgentBound(tx) {
			t.Error("lent part is not bound to the agent")
		}
		if _, err := tx.Exec(c, `INSERT INTO tags (user_id,name) VALUES ($1,'kept')`, owner); err != nil {
			return err
		}
		for _, name := range []string{"first", "second"} {
			if waits, err := FollowUp(c, tx, note(name)); err != nil || !waits {
				t.Errorf("%s: waits=%v: %v", name, waits, err)
			}
		}
		// A nested transaction can be undone without its follow-up work.
		err := pgx.BeginFunc(c, tx, func(sp pgx.Tx) error {
			_, err := FollowUp(c, sp, note("nested"))
			return err
		})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("nested transaction: %v", err)
		}
		if len(order) != 0 {
			t.Errorf("ran with the agent's rights: %v", order)
		}
		return nil
	})
	if err != nil || strings.Join(order, ",") != "first,second" || tags() != 1 || AgentBound(tx) {
		t.Fatalf("order=%v tags=%d: %v", order, tags(), err)
	}

	// Failing follow-up work undoes the agent's change. The next part
	// starts without the work that was left.
	order = nil
	failed := errors.New("follow-up failed")
	err = s.InAgent(own, tx, func(c context.Context) error {
		if _, err := tx.Exec(c, `INSERT INTO tags (user_id,name) VALUES ($1,'undone')`, owner); err != nil {
			return err
		}
		_, _ = FollowUp(c, tx, func(context.Context) error { return failed })
		_, err := FollowUp(c, tx, note("after failure"))
		return err
	})
	if !errors.Is(err, failed) || len(order) != 0 || tags() != 1 {
		t.Fatalf("failed follow-up: order=%v tags=%d: %v", order, tags(), err)
	}
	err = s.InAgent(own, tx, func(c context.Context) error {
		_, _ = FollowUp(c, tx, note("unused"))
		return failed
	})
	if !errors.Is(err, failed) || len(order) != 0 {
		t.Fatalf("failed write ran follow-up work: %v, %v", order, err)
	}
	if err = s.InAgent(own, tx, func(c context.Context) error {
		_, err := FollowUp(c, tx, note("fresh"))
		return err
	}); err != nil || strings.Join(order, ",") != "fresh" {
		t.Fatalf("next part: %v, %v", order, err)
	}

	// A transaction of the agent itself never returns to the account.
	agent := AsAgent(own)
	alone, err := pool.Begin(agent)
	if err != nil {
		t.Fatal(err)
	}
	defer alone.Rollback(context.WithoutCancel(t.Context()))
	if waits, err := FollowUp(agent, alone, note("alone")); !errors.Is(err, ErrInvalid) || waits || !AgentBound(alone) {
		t.Fatalf("agent transaction: waits=%v bound=%v: %v", waits, AgentBound(alone), err)
	}

	// Without binding the work runs where it is called, as before.
	plain, off := switchPool(t, Off, 1, 0)
	order = nil
	err = pgx.BeginFunc(t.Context(), plain, func(tx pgx.Tx) error {
		return off.InAgent(own, tx, func(c context.Context) error {
			waits, err := FollowUp(c, tx, func(context.Context) error {
				order = append(order, "at once")
				return nil
			})
			if waits || len(order) != 1 || AgentBound(tx) {
				t.Errorf("without binding: waits=%v order=%v", waits, order)
			}
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}
