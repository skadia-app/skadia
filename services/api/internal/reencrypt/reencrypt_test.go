package reencrypt

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/crypto"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

var oldKey, newKey, lostKey = strings.Repeat("0a", 32), strings.Repeat("0b", 32), strings.Repeat("0c", 32)

func ringOf(t *testing.T, keys secretstore.Keys) *secretstore.Ring {
	t.Helper()
	ring, err := secretstore.NewRing(keys)
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func older(t *testing.T, key, value string) string {
	t.Helper()
	stored, err := crypto.Encrypt(value, key)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// fixture is a database with one value in every column with encrypted values.
type fixture struct {
	*testing.T
	pool   *pgxpool.Pool
	stored []cell
}

type cell struct {
	table, column, id, row string
	place                  secretstore.Binding
}

func (c cell) update() string {
	return `UPDATE ` + c.table + ` SET ` + c.column + ` = $1 WHERE ` + c.id + `::text = $2`
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{T: t, pool: testdb.Open(t)}
	user, mail, address := uuid.NewString(), uuid.NewString(), "https://llm.example.org"
	clear := func() {
		for _, sql := range []string{
			`DELETE FROM server_settings WHERE encrypted`, `DELETE FROM map_layers WHERE auth_secret_enc IS NOT NULL`,
			`DELETE FROM user_map_layers WHERE auth_secret_enc IS NOT NULL`, `DELETE FROM komoot_credentials`, `DELETE FROM email_outbox`,
			`DELETE FROM users WHERE username = 'reencrypt'`,
		} {
			if _, err := f.pool.Exec(context.Background(), sql); err != nil {
				t.Error(err)
			}
		}
	}
	clear()
	t.Cleanup(clear)
	var backend string
	var base, key *string
	if err := f.pool.QueryRow(t.Context(), `SELECT backend_type, api_base, api_key_enc FROM llm_system_config WHERE role = 'tool_agent'`).Scan(&backend, &base, &key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `UPDATE llm_system_config SET backend_type = $1, api_base = $2, api_key_enc = $3 WHERE role = 'tool_agent'`, backend, base, key); err != nil {
			t.Error(err)
		}
	})
	insert := func(sql string, args ...any) (id string) {
		t.Helper()
		if err := f.pool.QueryRow(t.Context(), sql, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	insert(`INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1, 'reencrypt', 'reencrypt@example.com', true, 'local') RETURNING id::text`, user)
	insert(`INSERT INTO server_settings (key, value, encrypted) VALUES ('smtp.password', 'x', true) RETURNING key`)
	layer := insert(`INSERT INTO map_layers (key, role, name, source_kind, url_template, proxy_through_backend, auth_header, auth_secret_enc, auth_secret_origins)
		VALUES ('synthetic-reencrypt', 'overlay', 'Synthetic', 'raster_tiles', 'https://tiles.example.com/{z}/{x}/{y}.png', true, 'X-Api-Key', 'x', '{https://tiles.example.com:443,https://b.example.com:443}') RETURNING id::text`)
	own := insert(`INSERT INTO user_map_layers (user_id, name, url_template, proxy_through_backend, auth_header, auth_secret_enc, auth_secret_origins)
		VALUES ($1, 'Synthetic', 'https://tiles.example.com/{z}/{x}/{y}.png', true, 'X-Api-Key', 'x', '{https://tiles.example.com:443}') RETURNING id::text`, user)
	insert(`UPDATE llm_system_config SET backend_type = 'openai', api_base = $1, api_key_enc = 'x' WHERE role = 'tool_agent' RETURNING role`, address)
	insert(`INSERT INTO komoot_credentials (user_id, email, encrypted_password) VALUES ($1, 'someone@example.com', 'x') RETURNING user_id::text`, user)
	insert(`INSERT INTO email_outbox (id, template_key, locale, recipient, payload, recipient_ciphertext, payload_ciphertext, expires_at)
		VALUES ($1, 'password_reset', 'en', '', '{}', 'x', 'x', now() + interval '1 hour') RETURNING id::text`, mail)
	insert(`INSERT INTO email_outbox (template_key, locale, recipient, payload, recipient_ciphertext, payload_ciphertext, expires_at, status)
		VALUES ('password_reset', 'en', '', '{}', '', '', now() + interval '1 hour', 'sent') RETURNING id::text`)
	f.stored = []cell{
		{"server_settings", "value", "key", "smtp.password", secretstore.Setting("smtp.password")},
		{"map_layers", "auth_secret_enc", "id", layer, secretstore.InstanceMapLayer([]string{"https://tiles.example.com:443", "https://b.example.com:443"})},
		{"user_map_layers", "auth_secret_enc", "id", own, secretstore.UserMapLayer(user, []string{"https://tiles.example.com:443"})},
		{"llm_system_config", "api_key_enc", "role", "tool_agent", secretstore.ModelRole("tool_agent", "openai", address+"/v1")},
		{"komoot_credentials", "encrypted_password", "user_id", user, secretstore.KomootPassword(user)},
		{"email_outbox", "recipient_ciphertext", "id", mail, secretstore.MailRecipient(mail)},
		{"email_outbox", "payload_ciphertext", "id", mail, secretstore.MailPayload(mail)},
	}
	return f
}

func (f *fixture) set(c cell, stored string) {
	f.Helper()
	if _, err := f.pool.Exec(f.Context(), c.update(), stored, c.row); err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) get(c cell) (stored string) {
	f.Helper()
	if err := f.pool.QueryRow(f.Context(), `SELECT `+c.column+` FROM `+c.table+` WHERE `+c.id+`::text = $1`, c.row).Scan(&stored); err != nil {
		f.Fatal(err)
	}
	return stored
}

func (f *fixture) service(ring *secretstore.Ring) *Service {
	s := New(f.pool, ring)
	s.pause, s.wait = 200*time.Millisecond, dbutil.SessionLockWait{Poll: 10 * time.Millisecond, LogEvery: time.Second, Limit: 20 * time.Second}
	return s
}

func (f *fixture) run(ring *secretstore.Ring) {
	f.Helper()
	if _, err := f.service(ring).runOnce(f.Context()); err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) usage(ring *secretstore.Ring) Usage {
	f.Helper()
	usage, err := f.service(ring).Usage(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	return usage
}

// waitBlocked waits until the run waits for a row that tx has changed.
func (f *fixture) waitBlocked(tx pgx.Tx, done chan error) {
	f.Helper()
	pid := testdb.BackendPID(f.T, f.Context(), tx)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var blocked bool
		if err := f.pool.QueryRow(f.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			f.Fatal(err)
		}
		if blocked {
			return
		}
		if len(done) > 0 || time.Now().After(deadline) {
			f.Fatal("the run did not wait for the locked row")
		}
	}
}

func (f *fixture) setAll(key string) {
	f.Helper()
	for _, c := range f.stored {
		f.set(c, older(f.T, key, "secret"))
	}
}

// current counts the values that are stored with the current key of the ring.
func (f *fixture) current(ring *secretstore.Ring) (n int) {
	f.Helper()
	for _, c := range f.stored {
		if strings.HasPrefix(f.get(c), ring.CurrentPrefix()) {
			n++
		}
	}
	return n
}

func TestRun_ConvertsEveryColumn(t *testing.T) {
	f := newFixture(t)
	before := ringOf(t, secretstore.Keys{Current: oldKey})
	changing, after := ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey}}), ringOf(t, secretstore.Keys{Current: newKey})
	if len(f.stored) != len(columns) {
		t.Fatalf("%d values for %d columns", len(f.stored), len(columns))
	}
	for name, store := range map[string]func(c cell) string{
		"older format, earlier key": func(cell) string { return older(t, oldKey, "secret") },
		"older format, current key": func(cell) string { return older(t, newKey, "secret") },
		"earlier key": func(c cell) string {
			stored, err := before.Seal(c.place, "secret")
			if err != nil {
				t.Fatal(err)
			}
			return stored
		},
	} {
		for _, c := range f.stored {
			f.set(c, store(c))
		}
		if usage := f.usage(changing); usage.Outdated != len(columns) || len(usage.Unusable) != 0 {
			t.Errorf("%s: before the run %+v", name, usage)
		}
		f.run(changing)
		var converted []string
		for _, c := range f.stored {
			stored := f.get(c)
			if got, err := after.Open(c.place, stored); err != nil || got != "secret" || !strings.HasPrefix(stored, after.CurrentPrefix()) {
				t.Errorf("%s: %s.%s is %q, %v", name, c.table, c.column, got, err)
			}
			converted = append(converted, stored)
		}
		if usage := f.usage(changing); usage.Outdated != 0 || usage.Keys[0].Values != len(columns) || usage.Keys[1].Values != 0 {
			t.Errorf("%s: after the run %+v", name, usage)
		}
		f.run(changing)
		for i, c := range f.stored {
			if f.get(c) != converted[i] {
				t.Errorf("%s: %s.%s was stored again", name, c.table, c.column)
			}
		}
	}
}

// What cannot be read stays and does not hold up the rest.
func TestRun_Unusable(t *testing.T) {
	f := newFixture(t)
	ring := ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey, lostKey}, LLM: oldKey})
	elsewhere, err := ring.Seal(secretstore.KomootPassword(uuid.NewString()), "secret")
	if err != nil {
		t.Fatal(err)
	}
	readable := older(t, oldKey, "secret")
	kept := map[string]string{
		"server_settings": older(t, strings.Repeat("0d", 32), "secret"), "map_layers": "damaged", "llm_system_config": older(t, oldKey, "secret"),
		"komoot_credentials": elsewhere, "recipient_ciphertext": "v2:0000000000000000:AAAA",
	}
	stays := func(c cell) string { return cmp.Or(kept[c.table], kept[c.column]) }
	for _, c := range f.stored {
		f.set(c, cmp.Or(stays(c), readable))
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE llm_system_config SET api_base = NULL WHERE role = 'tool_agent'`); err != nil {
		t.Fatal(err)
	}
	unusable := []UnusableStore{
		{Store: "server_settings", NoKey: 1}, {Store: "map_layers", NoKey: 1}, {Store: "llm_system_config", NoAddress: 1},
		{Store: "komoot_credentials", Misplaced: 1}, {Store: "email_outbox", NoKey: 1},
	}
	for i, want := range []struct{ earlier, outdated int }{{2, 2}, {0, 0}} {
		usage := f.usage(ring)
		if !slices.Equal(usage.Unusable, unusable) || usage.Outdated != want.outdated || !usage.CanStore || usage.Settled {
			t.Errorf("run %d: %+v", i, usage)
		}
		if len(usage.Keys) != 3 || !usage.Keys[0].Current || usage.Keys[1].Current || usage.Keys[1].Values != want.earlier || usage.Keys[2].Values != 0 ||
			!slices.Equal(usage.Keys[1].Variables, []secretstore.Variable{{Name: "ENCRYPTION_KEY_PREVIOUS", Position: 1}, {Name: "LLM_ENCRYPTION_KEY"}}) {
			t.Errorf("run %d: keys %+v", i, usage.Keys)
		}
		f.run(ring)
	}
	for _, c := range f.stored {
		if (f.get(c) == cmp.Or(stays(c), readable)) != (stays(c) != "") {
			t.Errorf("%s.%s: changed or kept wrongly", c.table, c.column)
		}
	}
}

// A value that someone stores during the run wins.
func TestRun_KeepsNewerValue(t *testing.T) {
	f := newFixture(t)
	f.setAll(oldKey)
	komoot, last := f.stored[4], f.stored[6]
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	newer := older(t, oldKey, "newer")
	if _, err := tx.Exec(t.Context(), `UPDATE komoot_credentials SET encrypted_password = $1 WHERE user_id = $2`, newer, komoot.row); err != nil {
		t.Fatal(err)
	}
	ring := ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey}})
	done := make(chan error, 1)
	go func() {
		_, err := f.service(ring).runOnce(t.Context())
		done <- err
	}()
	f.waitBlocked(tx, done)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.get(komoot) != newer {
		t.Error("the newer value was overwritten")
	}
	if !strings.HasPrefix(f.get(last), ring.CurrentPrefix()) {
		t.Error("the run ended early")
	}
}

// A run that a shutdown ends keeps what it has done, and the next one goes on.
func TestRun_Interrupted(t *testing.T) {
	f := newFixture(t)
	f.setAll(oldKey)
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM komoot_credentials WHERE user_id = $1 FOR UPDATE`, f.stored[4].row); err != nil {
		t.Fatal(err)
	}
	ring := ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey}})
	s := f.service(ring)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { s.Run(ctx); done <- nil }()
	f.waitBlocked(tx, done)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := f.current(ring); n != 4 || s.settled.Load() {
		t.Errorf("%d values converted, settled %t", n, s.settled.Load())
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.run(ring)
	if n := f.current(ring); n != len(columns) {
		t.Errorf("%d values converted after the next run", n)
	}
}

// Two servers with their keys in opposite order come to an end, and the one that
// runs last wins.
func TestRun_OppositeKeys(t *testing.T) {
	f := newFixture(t)
	f.setAll(oldKey)
	first := ringOf(t, secretstore.Keys{Current: oldKey, Previous: []string{newKey}})
	second := ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey}})
	for _, ring := range []*secretstore.Ring{first, second} {
		f.run(ring)
		if n := f.current(ring); n != len(columns) {
			t.Errorf("%d values converted", n)
		}
	}
	var servers sync.WaitGroup
	for _, ring := range []*secretstore.Ring{first, second} {
		servers.Go(func() { f.service(ring).Run(t.Context()) })
	}
	servers.Wait()
	if a, b := f.current(first), f.current(second); a+b != len(columns) || a*b != 0 {
		t.Errorf("%d values with one key and %d with the other", a, b)
	}
}

// A server that cannot get the lock tries again until it has done its work.
func TestRun_Repeats(t *testing.T) {
	f := newFixture(t)
	f.setAll(oldKey)
	ring := ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey}})
	s := f.service(ring)
	s.pause, s.wait.Limit = 10*time.Millisecond, 200*time.Millisecond
	lock, err := dbutil.TrySessionLock(t.Context(), f.pool, LockKey, "test")
	if err != nil || lock == nil {
		t.Fatalf("lock %v, %v", lock, err)
	}
	if _, err := s.runOnce(t.Context()); !errors.Is(err, dbutil.ErrSessionLockTimeout) {
		t.Fatalf("with the lock taken: %v", err)
	}
	done := make(chan struct{})
	go func() { s.Run(t.Context()); close(done) }()
	for deadline := time.Now().Add(20 * time.Second); !s.failing.Load(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no attempt")
		}
	}
	if usage, err := s.Usage(t.Context()); err != nil || !usage.Failing || usage.Settled || usage.Outdated != len(columns) {
		t.Errorf("while the lock is taken %+v, %v", usage, err)
	}
	lock.Unlock()
	<-done
	if usage, err := s.Usage(t.Context()); err != nil || usage.Failing || !usage.Settled || usage.Outdated != 0 {
		t.Errorf("at the end %+v, %v", usage, err)
	}
}

// A server with the earlier key stores something during the first run, which
// leaves it to the second one.
func TestRun_TwiceAfterStart(t *testing.T) {
	f := newFixture(t)
	f.setAll(oldKey)
	late := f.stored[len(f.stored)-1]
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), late.update(), older(t, oldKey, "late"), late.row); err != nil {
		t.Fatal(err)
	}
	ring := ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey}})
	s := f.service(ring)
	s.pause = 10 * time.Millisecond
	done := make(chan error, 1)
	go func() { s.Run(t.Context()); done <- nil }()
	f.waitBlocked(tx, done)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, err := ring.Open(late.place, f.get(late)); err != nil || got != "late" || f.current(ring) != len(columns) {
		t.Errorf("stored during the first run: %q, %v", got, err)
	}
}

// A value that cannot be updated keeps neither the others from their conversion
// nor the service from coming to an end.
func TestRun_UpdateFails(t *testing.T) {
	f := newFixture(t)
	f.setAll(oldKey)
	exec := func(ctx context.Context, sql string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { exec(context.Background(), `DROP FUNCTION IF EXISTS reencrypt_test_refuse() CASCADE`) })
	exec(t.Context(), `CREATE FUNCTION reencrypt_test_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	exec(t.Context(), `CREATE TRIGGER reencrypt_test_refuse BEFORE UPDATE ON komoot_credentials FOR EACH ROW EXECUTE FUNCTION reencrypt_test_refuse()`)

	s := f.service(ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey}}))
	s.pause = 10 * time.Millisecond
	s.Run(t.Context())
	usage, err := s.Usage(t.Context())
	if err != nil || !usage.Settled || !usage.Failing || usage.Outdated != 1 {
		t.Errorf("%+v, %v", usage, err)
	}
}

// Every encrypted setting is converted, whatever is added to them.
func TestRun_Settings(t *testing.T) {
	f := newFixture(t)
	db := &database.DB{Pool: f.pool}
	values := map[string]*string{}
	for _, kd := range settings.AllKeys {
		if kd.Encrypted {
			t.Setenv(kd.EnvVar, "")
			t.Setenv(kd.EnvVar+"_FILE", "")
			values[kd.Key] = new("value of " + kd.Key)
		}
	}
	update := func(settings.Current) (map[string]*string, error) { return values, nil }
	if _, err := settings.NewSettingsStore(db, ringOf(t, secretstore.Keys{Current: oldKey}), "local").Update(t.Context(), "", update); err != nil {
		t.Fatal(err)
	}
	f.run(ringOf(t, secretstore.Keys{Current: newKey, Previous: []string{oldKey}}))
	store := settings.NewSettingsStore(db, ringOf(t, secretstore.Keys{Current: newKey}), "local")
	if err := store.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	for key, value := range values {
		if got := store.Get(key).Value; got != *value {
			t.Errorf("%s is %q", key, got)
		}
	}
}

func TestService_WithoutKeyToStore(t *testing.T) {
	f := newFixture(t)
	f.setAll(oldKey)
	for name, ring := range map[string]*secretstore.Ring{"no key": nil, "only an earlier key": ringOf(t, secretstore.Keys{Previous: []string{oldKey}})} {
		s := f.service(ring)
		s.Run(t.Context())
		usage, err := s.Usage(t.Context())
		if err != nil || usage.CanStore || usage.Outdated != 0 || len(usage.Keys) != len(ring.Keys()) {
			t.Errorf("%s: %+v, %v", name, usage, err)
		}
	}
}

// Columns with encrypted values are named so that this test finds them.
func TestColumns_Complete(t *testing.T) {
	pool := testdb.Open(t)
	rows, err := pool.Query(t.Context(), `SELECT table_name || '.' || column_name FROM information_schema.columns JOIN information_schema.tables USING (table_schema, table_name)
		WHERE table_schema NOT IN ('pg_catalog', 'information_schema') AND table_schema NOT LIKE '\_timescaledb%' AND table_type = 'BASE TABLE'
		  AND column_name ~ '(_enc|_ciphertext)$|^encrypted_|_encrypted$'`)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, c := range columns {
		// The values of the settings are encrypted only in some rows, see
		// TestRun_Settings.
		if c.table != "server_settings" {
			listed = append(listed, c.table+"."+c.name)
		}
	}
	slices.SortFunc(found, cmp.Compare)
	slices.SortFunc(listed, cmp.Compare)
	if !slices.Equal(found, listed) {
		t.Errorf("columns in the database %q, listed %q", found, listed)
	}
}
