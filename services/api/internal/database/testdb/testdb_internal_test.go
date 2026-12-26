package testdb

import (
	"strings"
	"testing"
	"time"
)

func TestBuildReadonlyDSNRewritesCredentialsAndStripsQueryCreds(t *testing.T) {
	const (
		role     = "skadia_test_ro_aaaaaaaaaaaa"
		password = "testpassword"
	)
	got, err := buildReadonlyDSN(
		"postgres://skadia:dev@localhost:5432/skadia_test_aaaaaaaaaaaa?sslmode=disable&user=old&password=old",
		role,
		password,
	)
	if err != nil {
		t.Fatalf("buildReadonlyDSN: %v", err)
	}
	if !strings.HasPrefix(got, "postgres://"+role+":"+password+"@localhost:5432/skadia_test_aaaaaaaaaaaa?") {
		t.Fatalf("unexpected rewritten DSN: %q", got)
	}
	if strings.Contains(got, "user=") || strings.Contains(got, "password=") {
		t.Fatalf("rewritten DSN retained user/password query params: %q", got)
	}
	if !strings.Contains(got, "sslmode=disable") {
		t.Fatalf("rewritten DSN lost sslmode query param: %q", got)
	}
}

func TestBuildReadonlyDSNRejectsNonURIDSN(t *testing.T) {
	_, err := buildReadonlyDSN(
		"host=localhost port=5432 user=skadia dbname=skadia_test_aaaaaaaaaaaa",
		"skadia_test_ro_aaaaaaaaaaaa",
		"testpassword",
	)
	if err == nil || !strings.Contains(err.Error(), "URI scheme") {
		t.Fatalf("expected URI scheme error for libpq key-value DSN, got %v", err)
	}
}

func TestWaitReleasedCountsHeldConnections(t *testing.T) {
	pool := OpenOwn(t)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if held := waitReleased(pool, 1, 0); held != 0 {
		t.Errorf("%d connections counted next to one held before", held)
	}
	if held := waitReleased(pool, 0, 0); held != 1 {
		t.Errorf("%d connections counted, want the one held", held)
	}
	time.AfterFunc(20*time.Millisecond, conn.Release)
	if held := waitReleased(pool, 0, 10*time.Second); held != 0 {
		t.Errorf("%d connections counted after the release", held)
	}
}

// recordingTB collects the cleanups and errors of a test that must fail.
type recordingTB struct {
	testing.TB
	cleanups []func()
	errors   int
}

func (r *recordingTB) Cleanup(f func())      { r.cleanups = append(r.cleanups, f) }
func (r *recordingTB) Errorf(string, ...any) { r.errors++ }

func TestWatchReleasedFailsATestThatKeepsAConnection(t *testing.T) {
	pool := OpenOwn(t)
	surrounding, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer surrounding.Release()
	for _, keeps := range []bool{false, true} {
		rec := &recordingTB{TB: t}
		watchReleased(rec, pool, 0)
		watchReleased(rec, pool, 0)
		if len(rec.cleanups) != 1 {
			t.Fatalf("%d cleanups registered, want one", len(rec.cleanups))
		}
		if keeps {
			conn, err := pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
		}
		rec.cleanups[0]()
		if failed := rec.errors > 0; failed != keeps {
			t.Errorf("test that keeps a connection = %v: failed = %v", keeps, failed)
		}
	}
}

// Without the wait a test could keep connections of the shared pool unnoticed.
func TestOpenWaitsOncePerTest(t *testing.T) {
	rec := &recordingTB{TB: t}
	Open(rec)
	Open(rec)
	if len(rec.cleanups) != 1 {
		t.Fatalf("two calls of Open registered %d cleanups, want 1", len(rec.cleanups))
	}
	rec.cleanups[0]()
	if rec.errors != 0 {
		t.Errorf("a test that keeps no connection failed %d times", rec.errors)
	}
}
