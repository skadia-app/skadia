package importer

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// appRecording is an activity that names an app without a device yet.
type appRecording struct {
	setup          *pgxpool.Pool
	db             *database.DB
	user, activity string
	app            model.DeveloperAppRecord
}

func newAppRecording(t *testing.T) *appRecording {
	t.Helper()
	pool, accounts := strict.Open(t)
	r := &appRecording{
		setup: testdb.Open(t),
		db:    &database.DB{Pool: pool, Accounts: accounts},
		app:   model.DeveloperAppRecord{ApplicationID: []byte{1}, AppName: "Synthetic app"},
	}
	name := "device-link-" + uuid.NewString()
	if err := r.setup.QueryRow(t.Context(), `INSERT INTO users (username, email, registration_source) VALUES ($1, $1 || '@example.test', 'test') RETURNING id`, name).Scan(&r.user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = r.setup.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, r.user) })
	if err := r.setup.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1, 'cycling', now()) RETURNING id`, r.user).Scan(&r.activity); err != nil {
		t.Fatal(err)
	}
	if _, err := r.setup.Exec(t.Context(), `INSERT INTO activity_developer_apps (activity_id, application_id, app_name) VALUES ($1, $2, $3)`, r.activity, r.app.ApplicationID, r.app.AppName); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *appRecording) register(ctx context.Context) bool {
	data := &model.ActivityData{StartedAt: time.Now(), DeveloperApps: []model.DeveloperAppRecord{r.app}}
	return RegisterRecordingSensors(dbaccount.As(ctx, r.user), r.db, r.user, r.activity, data, database.RecordingWrite{})
}

func (r *appRecording) linkedDevice(t *testing.T) (device string) {
	t.Helper()
	if err := r.setup.QueryRow(t.Context(), `SELECT COALESCE(device_id::text, '') FROM activity_developer_apps WHERE activity_id = $1`, r.activity).Scan(&device); err != nil {
		t.Fatal(err)
	}
	return device
}

// An app has no connection type, unlike a sensor.
func TestRegisterRecordingSensorsAddsNewApp(t *testing.T) {
	r := newAppRecording(t)
	if !r.register(t.Context()) {
		t.Error("the app was not registered")
	}
	device := r.linkedDevice(t)
	if device == "" {
		t.Fatal("the app is not linked to a device")
	}
	devices, err := r.db.ListHWDevices(dbaccount.As(t.Context(), r.user), r.user, "sensor")
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].ID != device || *devices[0].ProductName != r.app.AppName || devices[0].SourceType != nil || devices[0].ActivityCount != 1 {
		t.Errorf("devices: %+v", devices)
	}
}

// An import uses a device again that nothing has used for a while. The cleanup
// starts before the import has linked it and must not take it away.
func TestRegisterRecordingSensorsWhileOrphansAreDeleted(t *testing.T) {
	r := newAppRecording(t)
	setup, ctx := r.setup, t.Context()
	var device string
	if err := setup.QueryRow(ctx, `INSERT INTO devices (user_id, type, manufacturer_id, product_name, custom_name) VALUES ($1, 'sensor', 0, $2, 'My app') RETURNING id`, r.user, r.app.AppName).Scan(&device); err != nil {
		t.Fatal(err)
	}

	// Holding the row that names the device stops the import right before the link.
	tx, err := setup.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // a no-op after the commit
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM activity_developer_apps WHERE activity_id = $1 FOR UPDATE`, r.activity).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	// blocked returns the connection that waits for another one, or 0 once done is closed.
	blocked := func(by int, done <-chan struct{}) (waiting int) {
		t.Helper()
		for {
			if err := setup.QueryRow(ctx, `SELECT COALESCE((SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)) LIMIT 1), 0)`, by).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting != 0 {
				return waiting
			}
			select {
			case <-done:
				return 0
			case <-time.After(5 * time.Millisecond):
			}
		}
	}

	var linked bool
	imported := make(chan struct{})
	go func() {
		defer close(imported)
		linked = r.register(ctx)
	}()
	importer := blocked(pid, imported)
	if importer == 0 {
		t.Fatal("the import did not wait for the app")
	}

	var cleanupErr error
	cleaned := make(chan struct{})
	go func() {
		defer close(cleaned)
		_, cleanupErr = r.db.DeleteOrphanDevices(ctx)
	}()
	blocked(importer, cleaned)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-imported
	<-cleaned
	if !linked || cleanupErr != nil {
		t.Errorf("linked %v, cleanup error %v", linked, cleanupErr)
	}
	if got := r.linkedDevice(t); got != device {
		t.Errorf("the app is linked to %q, want the existing device %s", got, device)
	}
}
