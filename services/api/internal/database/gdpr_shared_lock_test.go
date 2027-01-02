package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestAccountPurgeExcludesTagWrite(t *testing.T) {
	setup := testdb.Open(t)
	writer, deleter := strictDB(t), strictDB(t)
	id := uuid.NewString()
	ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), id), 15*time.Second)
	defer cancel()
	if _, err := setup.Exec(ctx, `INSERT INTO users (id,username,registration_source,deleted_at) VALUES ($1,$2,'test',now()-interval '31 days')`, id, "purge_"+id[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = setup.Exec(context.Background(), "DELETE FROM users WHERE id=$1", id)
		_, _ = setup.Exec(context.Background(), "DELETE FROM background_jobs WHERE user_id=$1", id)
	})
	if _, err := setup.Exec(ctx, `INSERT INTO tags (user_id,name,color) VALUES ($1,'sample','#111111')`, id); err != nil {
		t.Fatal(err)
	}
	err := writer.WithUserTx(ctx, id, func(tx pgx.Tx) error {
		if held, err := TrySharePurgeLockTx(ctx, tx, id); err != nil || !held {
			t.Fatal(held, err)
		}
		tag, err := tx.Exec(ctx, `UPDATE tags SET color='#222222' WHERE user_id=$1 AND name='sample'`, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatal(tag, err)
		}
		if err := deleter.DeleteUserData(ctx, id, nil); !errors.Is(err, ErrPurgeSkipped) {
			t.Fatalf("purge during write: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	checked := false
	err = deleter.DeleteUserData(ctx, id, func(ctx context.Context, _ string) error {
		return writer.WithUserTx(ctx, id, func(tx pgx.Tx) error {
			held, err := TrySharePurgeLockTx(ctx, tx, id)
			if held {
				t.Error("write admitted during purge")
			}
			checked = true
			return err
		})
	})
	if err != nil || !checked {
		t.Fatal(checked, err)
	}
}
