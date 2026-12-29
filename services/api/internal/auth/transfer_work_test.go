package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
)

func TestTransferWork(t *testing.T) {
	h, user, _ := newMultipartImportHandlerForTest(t)
	fixture := h.DB.Pool
	store, artifact, path := stageSingleImportArtifactForTest(t, t.Context(), user, minimalImportZip(t), false)
	h.ArtifactStore = store
	id := artifact.Objects[0].JobID
	for _, mode := range []dbaccount.Mode{dbaccount.Report, dbaccount.Strict} {
		pool, sw := strict.OpenProbe(t, mode, map[string]uint64{"conflicting work identity": 2})
		h.DB = &database.DB{Pool: pool, Accounts: sw}
		h.runImportJob(t.Context(), id, uuid.NewString(), path)
		if err := h.checkTransferObjects(user, uuid.NewString(), "import", artifact.Objects); !errors.Is(err, dbaccount.ErrCrossed) {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		var status, reason string
		if err := fixture.QueryRow(t.Context(), "SELECT status,COALESCE(error,'') FROM background_jobs WHERE id=$1", id).Scan(&status, &reason); err != nil || status != want {
			t.Fatal(status, reason, err)
		}
	}
	check("queued")
	pool, sw := strict.Open(t)
	h.DB = &database.DB{Pool: pool, Accounts: sw}
	ctx, cancel := context.WithCancel(dbaccount.As(t.Context(), user))
	cancel()
	h.runImportJob(ctx, id, user, path)
	check("completed")

	id = uuid.NewString()
	if _, err := fixture.Exec(t.Context(), "INSERT INTO background_jobs(id,user_id,job_type,status) VALUES($1,$2,'gdpr_export','queued')", id, user); err != nil {
		t.Fatal(err)
	}
	h.runExportJob(t.Context(), id, user)
	check("completed")
}

func TestTransferAdmission(t *testing.T) {
	h, user, _ := newMultipartImportHandlerForTest(t)
	fixture := h.DB.Pool
	pool, sw := strict.Open(t)
	h.DB = &database.DB{Pool: pool, Accounts: sw}
	insert := func(owner string) error {
		id := uuid.NewString()
		t.Cleanup(func() { _, _ = fixture.Exec(context.Background(), "DELETE FROM background_jobs WHERE id=$1", id) })
		return h.insertImportUploadJob(dbaccount.As(t.Context(), owner), id, owner, []byte("{}"), 10, time.Now().Add(time.Hour))
	}
	if err := insert(user); err != nil {
		t.Fatal(err)
	}
	other := createArtifactExportUser(t, fixture)
	h.Config.GDPRArtifactLocalQuotaBytes = 15
	if err := insert(other); !isArtifactCapacityError(err) {
		t.Fatal(err)
	}
	h.Config.GDPRArtifactLocalQuotaBytes = 0
	if err := insert(other); err != nil {
		t.Fatal(err)
	}
	if err := insert(createArtifactExportUser(t, fixture)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
}

type transferReadFailures struct {
	testdb.FailQueries
	attempts, fail int
}

func (f *transferReadFailures) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, string(f.FailQueries)) {
		f.attempts++
		if f.attempts <= f.fail {
			return f.FailQueries.TraceQueryStart(ctx, conn, data)
		}
	}
	return ctx
}

func TestTransferReadFailure(t *testing.T) {
	h, user, _ := newMultipartImportHandlerForTest(t)
	fixture := h.DB.Pool
	reads := &transferReadFailures{FailQueries: "SELECT user_id, job_type FROM background_jobs", fail: 2}
	worker := uuid.NewString()
	t.Setenv("PGOPTIONS", "-c skadia.worker_id="+worker)
	pool, sw := strict.Open(t, reads)
	h.DB = &database.DB{Pool: pool, Accounts: sw}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	h.shutdownCtx = stopped
	check := func(id, want string) {
		t.Helper()
		var got string
		if err := fixture.QueryRow(t.Context(), "SELECT status FROM background_jobs WHERE id=$1", id).Scan(&got); err != nil || got != want {
			t.Fatal(got, want, err)
		}
	}
	for _, state := range []string{"queued", "running"} {
		store, artifact, _ := stageSingleImportArtifactForTest(t, t.Context(), user, minimalImportZip(t), false)
		h.ArtifactStore = store
		ref := artifact.Objects[0]
		if state == "running" {
			var stamp string
			if err := pool.QueryRow(dbaccount.As(t.Context(), user), "UPDATE background_jobs SET status='running' WHERE id=$1 RETURNING worker_id", ref.JobID).Scan(&stamp); err != nil || stamp != worker {
				t.Fatal(stamp, err)
			}
			h.runImportJob(t.Context(), ref.JobID, user, "")
			check(ref.JobID, "running")
		}
		h.runAcceptedImport(t.Context(), ref.JobID, uuid.NewString(), "", state)
		check(ref.JobID, state)
		if stat, err := store.Stat(t.Context(), ref); err != nil || stat.State != gdprartifacts.ObjectPresent {
			t.Fatal(stat, err)
		}
		if state == "running" {
			t.Setenv("PGOPTIONS", "-c skadia.worker_id="+uuid.NewString())
			failures := &transferReadFailures{FailQueries: reads.FailQueries, fail: 3}
			other, otherSwitch := strict.Open(t, failures)
			peer := &Handler{DB: &database.DB{Pool: other, Accounts: otherSwitch}, shutdownCtx: t.Context(), ArtifactStore: store}
			peer.runAcceptedImport(t.Context(), ref.JobID, user, "", state)
			check(ref.JobID, state)
			if stat, err := store.Stat(t.Context(), ref); err != nil || stat.State != gdprartifacts.ObjectPresent || failures.attempts != 3 {
				t.Fatal(stat, err, failures.attempts)
			}
			h.shutdownCtx = t.Context()
			reads.attempts, reads.fail = 0, 3
		}
		h.runAcceptedImport(t.Context(), ref.JobID, user, "", state)
		check(ref.JobID, "failed")
		if state == "running" && reads.attempts != 3 {
			t.Fatal(reads.attempts)
		}
		if stat, err := store.Stat(t.Context(), ref); err != nil || stat.State != gdprartifacts.ObjectMissing {
			t.Fatal(stat, err)
		}
	}
	reads.attempts, reads.fail = 0, 2
	id := uuid.NewString()
	if _, err := fixture.Exec(t.Context(), "INSERT INTO background_jobs(id,user_id,job_type,status) VALUES($1,$2,'gdpr_export','queued')", id, user); err != nil {
		t.Fatal(err)
	}
	if _, err := h.transferWork(t.Context(), id, "gdpr_export", user, "queued"); err != nil || reads.attempts != 3 {
		t.Fatal(err, reads.attempts)
	}
	check(id, "queued")
	reads.attempts, reads.fail = 0, 3
	h.runExportJob(t.Context(), id, user)
	if reads.attempts != 3 {
		t.Fatal(reads.attempts)
	}
	check(id, "failed")
}
