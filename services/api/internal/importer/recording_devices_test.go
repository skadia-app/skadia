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
