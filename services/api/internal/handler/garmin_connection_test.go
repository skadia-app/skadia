package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
	"github.com/skadia-app/skadia/services/api/internal/garminconnect"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const (
	garminKey      = "synthetic-key-1"
	garminOtherKey = "synthetic-key-2"
)

type garminFixture struct {
	*testing.T
	h      *Handler
	db     *pgxpool.Pool // for seeding rows and reading them back
	user   string
	garmin *garmintest.Server
	log    *bytes.Buffer
}

func newGarminFixture(t *testing.T) garminFixture {
	h, user := komootImportTestHandler(t)
	f := garminFixture{T: t, h: h, db: h.DB.Pool, user: user, garmin: &garmintest.Server{}, log: &bytes.Buffer{}}
	pool, accounts := strict.Open(t)
	h.DB = &database.DB{Pool: pool, Accounts: accounts}
	h.Config, h.GarminAPI = &HandlerConfig{Secrets: testSecrets}, f.garmin.Client(t)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(f.log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return f
}

// account is the context of a request of the account.
func (f garminFixture) account() context.Context {
	return context.WithValue(dbaccount.As(f.Context(), f.user), middleware.UserIDKey, f.user)
}

// call sends a request and compares the status and, of a failure, the code.
func (f garminFixture) call(serve http.HandlerFunc, body string, status int, code string) garminComparisonResponse {
	f.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	rec := httptest.NewRecorder()
	serve(rec, req.WithContext(f.account()))
	for _, text := range []string{rec.Body.String(), f.log.String()} {
		for _, secret := range []string{garminKey, garminOtherKey, "token-of"} {
			if strings.Contains(text, secret) {
				f.Errorf("%q contains a secret", text)
			}
		}
	}
	var answer struct {
		garminComparisonResponse
		Error string `json:"error"`
	}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			f.Fatalf("%v: %s", err, rec.Body)
		}
	}
	if rec.Code != status || answer.Error != code {
		f.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body, status, code)
	}
	return answer.garminComparisonResponse
}

func garminRide(id, owner int64, day string) garminapi.Activity {
	return garmintest.Activity(id, owner, "road_biking", day+" 10:00:00", day+" 08:00:00", 1800.4)
}

func TestConnectGarmin(t *testing.T) {
	f := newGarminFixture(t)
	f.garmin.Set(garminKey, garminRide(1, 5, "2026-05-01"))
	f.garmin.Set(garminOtherKey, garminRide(2, 6, "2026-05-01"))
	if c := f.call(f.h.GetGarminConnection, "", http.StatusOK, "").Connection; c.ID != "" {
		t.Errorf("without a connection: %+v", c)
	}
	for _, tc := range []struct {
		body, code string
		status     int
	}{
		{`{}`, "invalid_request", http.StatusBadRequest},
		{`{"api_key":" "}`, "invalid_request", http.StatusBadRequest},
		{`{"api_key":"` + garminKey + `","since":"yesterday"}`, "invalid_request", http.StatusBadRequest},
		{`{"api_key":"` + garminKey + `","since":"0000-05-01"}`, "invalid_request", http.StatusBadRequest},
		{`{"api_key":"` + garminKey + `","key_expires_on":"soon"}`, "invalid_request", http.StatusBadRequest},
		{`{"api_key":"unknown"}`, "garmin_key_rejected", http.StatusUnprocessableEntity},
		{`{"api_key":"two words"}`, "garmin_key_rejected", http.StatusUnprocessableEntity},
	} {
		f.call(f.h.ConnectGarmin, tc.body, tc.status, tc.code)
	}
	for _, tc := range []struct {
		answer int
		wait   string
		code   string
		status int
	}{
		{http.StatusInternalServerError, "", "garmin_unavailable", http.StatusBadGateway},
		{http.StatusForbidden, "", "garmin_key_rejected", http.StatusUnprocessableEntity},
		{http.StatusTooManyRequests, "120", "garmin_throttled", http.StatusServiceUnavailable},
	} {
		f.garmin.Refuse(func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Retry-After", tc.wait)
			w.WriteHeader(tc.answer)
			return true
		})
		f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`"}`, tc.status, tc.code)
	}
	f.garmin.Refuse(nil)
	f.call(f.h.GetGarminConnection, "", http.StatusOK, "")
	f.call(f.h.CompareGarmin, "", http.StatusNotFound, "garmin_not_connected")

	c := f.call(f.h.ConnectGarmin, `{"api_key":" `+garminKey+`\n","key_expires_on":"2027-05-01"}`, http.StatusCreated, "").Connection
	if c.KeyExpiresOn == nil || *c.KeyExpiresOn != "2027-05-01" || c.SelectionConfirmed || c.IntervalMinutes != 60 || c.Paused {
		t.Errorf("connected: %+v", c)
	}
	if day, err := time.Parse(time.DateOnly, c.Since); err != nil || time.Since(day) < 29*24*time.Hour || time.Since(day) > 32*24*time.Hour {
		t.Errorf("since %q", c.Since)
	}
	var stored string
	if err := f.db.QueryRow(t.Context(), `SELECT api_key_enc FROM garmin_connections WHERE user_id = $1`, f.user).Scan(&stored); err != nil || strings.Contains(stored, garminKey) {
		t.Errorf("stored key: %v", err)
	}
	asked := f.garmin.Requests()
	f.call(f.h.ConnectGarmin, `{"api_key":"`+garminOtherKey+`"}`, http.StatusConflict, "garmin_already_connected")
	if f.garmin.Requests() != asked {
		t.Error("asked Garmin although connected")
	}

	// Another key has to belong to the same Garmin account.
	f.call(f.h.ReplaceGarminKey, `{"api_key":"`+garminOtherKey+`"}`, http.StatusConflict, "garmin_other_account")
	f.garmin.Set(garminOtherKey)
	f.call(f.h.ReplaceGarminKey, `{"api_key":"`+garminOtherKey+`"}`, http.StatusConflict, "garmin_unknown_account")
	var after string
	if err := f.db.QueryRow(t.Context(), `SELECT api_key_enc FROM garmin_connections WHERE user_id = $1`, f.user).Scan(&after); err != nil || after != stored {
		t.Errorf("the key was replaced: %v", err)
	}
	f.garmin.Set(garminOtherKey, garminRide(3, 5, "2026-05-02"))
	if again := f.call(f.h.ReplaceGarminKey, `{"api_key":"`+garminOtherKey+`"}`, http.StatusOK, "").Connection; again.ID != c.ID || again.KeyExpiresOn != nil {
		t.Errorf("another key: %+v", again)
	}

	for _, body := range []string{`{"interval_minutes":30}`, `{"since":""}`, `{"key_expires_on":"soon"}`, `{"api_key":"x"}`} {
		f.call(f.h.PatchGarminConnection, body, http.StatusBadRequest, "invalid_request")
	}
	c = f.call(f.h.PatchGarminConnection, `{"interval_minutes":0,"paused":true,"since":"all","key_expires_on":"2027-06-01"}`, http.StatusOK, "").Connection
	if c.IntervalMinutes != 0 || !c.Paused || c.Since != "all" || c.KeyExpiresOn == nil {
		t.Errorf("changed: %+v", c)
	}
	if c = f.call(f.h.PatchGarminConnection, `{"key_expires_on":null}`, http.StatusOK, "").Connection; c.KeyExpiresOn != nil || !c.Paused {
		t.Errorf("without expiry: %+v", c)
	}
	f.call(f.h.DisconnectGarmin, "", http.StatusNoContent, "")
	f.call(f.h.PatchGarminConnection, `{"paused":false}`, http.StatusNotFound, "garmin_not_connected")

	f.h.Config = &HandlerConfig{}
	f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`"}`, http.StatusInternalServerError, "")
}

// An account without activities is connected all the same, and tells whose it
// is once it has one.
func TestConnectEmptyGarminAccount(t *testing.T) {
	f := newGarminFixture(t)
	f.garmin.Set(garminKey)
	f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`","since":"all"}`, http.StatusCreated, "")
	if found := f.call(f.h.CompareGarmin, "", http.StatusOK, ""); !found.Connection.SelectionConfirmed || found.Missing == nil || found.Skipped == nil {
		t.Errorf("nothing missing: %+v", found)
	}
	// Not every entry has to name the owner.
	unnamed := func(id int64) garminapi.Activity {
		a := garminRide(id, 0, "2026-05-02")
		a.OwnerID = nil
		return a
	}
	f.garmin.Set(garminKey, unnamed(3), garminRide(1, 5, "2026-05-01"))
	if found := f.call(f.h.CompareGarmin, "", http.StatusOK, ""); len(found.Missing) != 2 || !found.Connection.SelectionConfirmed {
		t.Errorf("two missing: %+v", found)
	}
	f.garmin.Set(garminOtherKey, unnamed(4), garminRide(2, 6, "2026-05-01"))
	f.call(f.h.ReplaceGarminKey, `{"api_key":"`+garminOtherKey+`"}`, http.StatusConflict, "garmin_other_account")
}

// A request that its client closed gets no answer. Any other cancellation is an
// error.
func TestGarminErrorOfAClosedRequest(t *testing.T) {
	closed, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		ctx  context.Context
		err  error
		want int
	}{
		{closed, fmt.Errorf("read: %w", context.Canceled), 0},
		{closed, garminconnect.ErrOtherAccount, http.StatusConflict},
		{t.Context(), context.Canceled, http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		rec.Code = 0
		writeGarminError(rec, httptest.NewRequestWithContext(tc.ctx, http.MethodPost, "/", nil), tc.err)
		if rec.Code != tc.want {
			t.Errorf("%v: got %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}

func TestCompareAndSelectGarmin(t *testing.T) {
	f := newGarminFixture(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(t.Context(), sql, append([]any{f.user}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	// Garmin's ID, only the times, and a deleted one.
	exec(`INSERT INTO activities (user_id, sport_type, file_hash, garmin_activity_id, started_at, ended_at) VALUES
		($1, 'cycling', 'one', 1, '2026-05-01 08:00Z', '2026-05-01 08:30Z'), ($1, 'cycling', 'two', 700, '2026-05-02 08:00:01Z', '2026-05-02 08:30Z')`)
	exec(`INSERT INTO deleted_recordings (user_id, started_at, ended_at) VALUES ($1, '2026-05-03 08:00Z', '2026-05-03 08:30Z')`)
	list := []garminapi.Activity{garminRide(9, 5, "2026-04-01")}
	for id, day := range map[int64]string{1: "2026-05-01", 2: "2026-05-02", 3: "2026-05-03", 4: "2026-05-04", 5: "2026-05-05"} {
		list = append(list, garminRide(id, 5, day))
	}
	f.garmin.Set(garminKey, list...)
	f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`","since":"2026-05-01"}`, http.StatusCreated, "")

	ids := func(entries []garminEntryResponse) (ids []int64) {
		for _, e := range entries {
			ids = append(ids, e.GarminActivityID)
		}
		return ids
	}
	compare := func(step string, present int, missing, skipped string) garminComparisonResponse {
		t.Helper()
		found := f.call(f.h.CompareGarmin, "", http.StatusOK, "")
		got, _ := json.Marshal([][]int64{ids(found.Missing), ids(found.Skipped)})
		if want := "[" + missing + "," + skipped + "]"; found.Present != present || string(got) != want {
			t.Errorf("%s: %d present, missing and skipped %s, want %d and %s", step, found.Present, got, present, want)
		}
		return found
	}
	found := compare("first", 2, "[5,4]", "[3]")
	if e := found.Missing[0]; found.Connection.SelectionConfirmed || found.Since != "2026-05-01" || e.Name != "Synthetic 5" || e.StartedAtLocal != "2026-05-05T10:00:00" ||
		e.SportType == nil || *e.SportType != "cycling" || e.SubType == nil || e.ElapsedTimeS == nil || *e.ElapsedTimeS != 1800 {
		t.Errorf("found %+v", found)
	}
	id := found.Connection.ID
	for _, tc := range []struct {
		body, code string
		status     int
	}{
		{`{"connection_id":"` + id + `","since":"2026-05-01","skip":[4],"load":[4]}`, "invalid_request", http.StatusBadRequest},
		{`{"connection_id":"` + id + `","since":"2026-05-01","skip":[0]}`, "invalid_request", http.StatusBadRequest},
		{`{"connection_id":"` + id + `","skip":[4]}`, "invalid_request", http.StatusBadRequest},
		{`{"connection_id":"` + id + `","since":"all","skip":[4]}`, "garmin_selection_outdated", http.StatusConflict},
		{`{"connection_id":"another","since":"2026-05-01","skip":[4]}`, "garmin_selection_outdated", http.StatusConflict},
	} {
		f.call(f.h.SelectGarminActivities, tc.body, tc.status, tc.code)
	}
	compare("nothing selected", 2, "[5,4]", "[3]")
	if c := f.call(f.h.SelectGarminActivities, `{"connection_id":"`+id+`","since":"2026-05-01","skip":[4],"load":[3]}`, http.StatusOK, "").Connection; !c.SelectionConfirmed {
		t.Errorf("selected: %+v", c)
	}
	compare("selected", 2, "[5,3]", "[4]")

	// The chosen one arrives as a file without an ID and is deleted again.
	exec(`INSERT INTO activities (user_id, sport_type, file_hash, started_at, ended_at) VALUES ($1, 'cycling', 'three', '2026-05-03 08:00Z', '2026-05-03 08:30Z')`)
	var uploaded string
	if err := f.db.QueryRow(t.Context(), `SELECT id FROM activities WHERE user_id = $1 AND file_hash = 'three'`, f.user).Scan(&uploaded); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.DB.DeleteActivities(f.account(), f.user, []string{uploaded}); err != nil {
		t.Fatal(err)
	}
	compare("deleted again", 2, "[5]", "[4,3]")
	f.call(f.h.SelectGarminActivities, `{"connection_id":"`+id+`","since":"2026-05-01","load":[3]}`, http.StatusOK, "")

	// An earlier day waits for its selection. Left out stays left out, also
	// with another connection.
	c := f.call(f.h.PatchGarminConnection, `{"since":"all"}`, http.StatusOK, "").Connection
	if c.Since != "2026-05-01" || c.EarlierSince == nil || *c.EarlierSince != "all" {
		t.Errorf("earlier: %+v", c)
	}
	f.garmin.Set(garminKey, append(list[1:], garminRide(6, 5, "2026-04-01"))...)
	if found = compare("earlier", 2, "[5,3,6]", "[4]"); found.Since != "all" || found.Connection.Since != "2026-05-01" {
		t.Errorf("earlier: %+v", found)
	}
	f.call(f.h.DisconnectGarmin, "", http.StatusNoContent, "")
	f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`","since":"2026-05-01"}`, http.StatusCreated, "")
	f.call(f.h.SelectGarminActivities, `{"connection_id":"`+id+`","since":"2026-05-01"}`, http.StatusConflict, "garmin_selection_outdated")
	// The wish to import 3 is gone with the connection, its deletion is not.
	compare("connected again", 2, "[5]", "[4,3]")

	// While Garmin wants to wait, nothing asks.
	f.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	})
	f.call(f.h.CompareGarmin, "", http.StatusServiceUnavailable, "garmin_throttled")
	f.garmin.Refuse(nil)
	asked := f.garmin.Requests()
	f.call(f.h.CompareGarmin, "", http.StatusServiceUnavailable, "garmin_throttled")
	f.call(f.h.ReplaceGarminKey, `{"api_key":"`+garminKey+`"}`, http.StatusServiceUnavailable, "garmin_throttled")
	if f.garmin.Requests() != asked {
		t.Error("asked Garmin while throttled")
	}
	if c := f.call(f.h.GetGarminConnection, "", http.StatusOK, "").Connection; c.ThrottledUntil == nil || time.Until(*c.ThrottledUntil) < 59*time.Minute {
		t.Errorf("throttled: %+v", c)
	}

	// A key that no longer opens is reported, not lost.
	exec(`UPDATE garmin_connections SET throttled_until = NULL, api_key_enc = 'damaged' WHERE user_id = $1`)
	f.call(f.h.CompareGarmin, "", http.StatusConflict, "garmin_key_unreadable")
}
