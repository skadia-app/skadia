package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A plain tag deletion need not change totals. Inject a change of a watched
// input during the name cleanup to exercise the real queue and transaction.
type simulateIndoorOnDelete struct {
	pgx.Tx
	activity string
}

func (tx simulateIndoorOnDelete) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	result, err := tx.Tx.Exec(ctx, sql, args...)
	if err == nil && strings.Contains(sql, "array_remove(tags,") {
		_, err = tx.Tx.Exec(ctx, `UPDATE activities SET is_indoor=true WHERE id=$1`, tx.activity)
	}
	return result, err
}

func TestTagDeleteRecheckAfterCommit(t *testing.T) {
	for _, simulate := range []bool{false, true} {
		t.Run(fmt.Sprintf("simulatedIndoorChange=%t", simulate), func(t *testing.T) {
			r, user, source, _ := tagActions(t)
			db := r.Deps.DB
			testdb.CleanupUserJobs(t, db.Pool, user)
			ctx := t.Context()
			id := insertActivityToolActivity(t, db.Pool, user, "Name only")
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET tags=ARRAY['Source'] WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			assertActivityTagLinked(t, db.Pool, id, source, false)
			req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "delete", ToolName: "delete_tag", Args: tagDeleteArgs(source)}
			a, err := r.PrepareAction(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			confirmEnvelopeTool(t, r.ExecutionEnvelope, req.SessionID, req.ToolCallID)
			tool, _ := r.Registry.Get(req.ToolName)
			write := tool.ExecuteWrite
			hooks := -1
			done := make(chan bool, 1)
			tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, u string, args json.RawMessage) (any, error) {
				if simulate {
					d.Tx = simulateIndoorOnDelete{Tx: d.Tx, activity: id}
				}
				result, err := write(ctx, d, u, args)
				hooks = len(*d.AfterCommit)
				if hooks == 1 {
					start := (*d.AfterCommit)[0]
					(*d.AfterCommit)[0] = func(post context.Context) {
						tag, err := db.GetTagByID(post, source, user)
						start(post)
						done <- err == nil && tag == nil
					}
				}
				return result, err
			}
			if _, err := r.executeWrite(ctx, a.ActionID, user); err != nil {
				t.Fatal(err)
			}
			if simulate {
				if hooks != 1 {
					t.Fatalf("got %d after-commit hooks, want 1", hooks)
				}
				select {
				case committed := <-done:
					if !committed {
						t.Fatal("tag still visible when recompute started")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("recompute hook did not finish")
				}
			} else if hooks != 0 {
				t.Fatalf("unexpected hooks for empty list: %d", hooks)
			}
			var queued, started, removed bool
			if err := db.Pool.QueryRow(ctx, `SELECT
                 EXISTS(SELECT FROM activity_derived_recompute_queue WHERE activity_id=$1 AND recheck_totals),
                 EXISTS(SELECT FROM background_jobs WHERE user_id=$2 AND job_type=$3 AND status='running'),
                 NOT ('Source'=ANY(tags)) FROM activities WHERE id=$1`, id, user, database.JobTypeStreamRecompute).Scan(&queued, &started, &removed); err != nil || !removed || queued != simulate || started != simulate {
				t.Fatalf("queued=%v started=%v removed=%v err=%v", queued, started, removed, err)
			}
		})
	}
}
