package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// wantHealth compares the health values of a connection, written as JSON with
// the time of the next attempt left out.
func (f garminFixture) wantHealth(step string, c garminConnectionResponse, want string) {
	f.Helper()
	for i := range c.Health {
		if at := c.Health[i].RetryAt; at != nil && (*c.Health[i].Problem == "" || time.Until(*at) < 50*time.Minute) {
			f.Errorf("%s: next attempt at %v", step, at)
		}
		c.Health[i].RetryAt = nil
		for j := range c.Health[i].Parts {
			part := &c.Health[i].Parts[j]
			if (part.RetryAt != nil) != (part.Problem != nil) {
				f.Errorf("%s: next attempt at %v with the problem %v", step, part.RetryAt, part.Problem)
			}
			part.RetryAt = nil
		}
	}
	got, err := json.Marshal(c.Health)
	if want = strings.Join(strings.Fields(want), ""); err != nil || string(got) != want {
		f.Errorf("%s: %s, want %s", step, got, want)
	}
}

const garminHealthOff = `[
	{"kind":"daily","enabled":false,"complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null},
	{"kind":"sleep","enabled":false,"complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null},
	{"kind":"hrv","enabled":false,"complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null},
	{"kind":"weight","enabled":false,"complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null},
	{"kind":"fitness_age","enabled":false,"complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null},
	{"kind":"courses","enabled":false,"complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null,"parts":[
		{"kind":"heart_rate","complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null},
		{"kind":"body_battery","complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null},
		{"kind":"oxygen","complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":null,"retry_at":null}]}]`

func TestGarminHealthSwitches(t *testing.T) {
	f := newGarminFixture(t)
	f.withFetches()
	f.garmin.Set(garminKey, garminRide(1, 5, "2026-05-01"))
	c := f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`","since":"2026-05-01"}`, http.StatusCreated, "").Connection
	f.wantHealth("connected without", c, garminHealthOff)
	f.wantFetch("connected without", false)

	all := strings.ReplaceAll(garminHealthOff, `"enabled":false`, `"enabled":true`)
	c = f.call(f.h.PatchGarminConnection, `{"health":{"sleep":true,"weight":true}}`, http.StatusOK, "").Connection
	if f.wantFetch("two switched on", true); c.NextFetchAt == nil || c.SelectionConfirmed || !c.Health[1].Enabled || !c.Health[3].Enabled || c.Health[0].Enabled {
		t.Errorf("two switched on: %+v", c)
	}
	for _, body := range []string{`{"health":{"steps":true}}`, `{"health":{"heart_rate":true}}`, `{"health":{"sleep":false,"Sleep":true}}`, `{"health":true}`, `{"health":{"sleep":1}}`} {
		f.call(f.h.PatchGarminConnection, body, http.StatusBadRequest, "invalid_request")
	}
	c = f.call(f.h.PatchGarminConnection, `{"health":{"sleep":false,"weight":false}}`, http.StatusOK, "").Connection
	f.wantHealth("switched off", c, garminHealthOff)
	if f.wantFetch("switched off", false); c.NextFetchAt != nil {
		t.Errorf("switched off: next fetch at %v", c.NextFetchAt)
	}

	f.call(f.h.DisconnectGarmin, "", http.StatusNoContent, "")
	c = f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`","since":"2026-05-01","health":true}`, http.StatusCreated, "").Connection
	f.wantHealth("connected with", c, all)
	f.wantFetch("connected with", true)
	if err := f.h.StartDueGarminFetches(dbaccount.System(t.Context(), dbaccount.Jobs)); err != nil {
		t.Error(err)
	}
	f.wantFetch("due", true)

	f.exec(`UPDATE garmin_health SET complete = true, read_back_to = '2008-01-01', first_day = '2019-03-12', skipped_days = '{2020-01-01,2020-01-05}', due_at = now() + interval '1 hour'
		WHERE user_id = $1 AND kind = 'weight'`)
	f.exec(`UPDATE garmin_health SET read_back_to = '2026-04-01', due_at = now() + interval '1 hour' WHERE user_id = $1 AND kind IN ('sleep', 'hrv', 'fitness_age')`)
	f.exec(`UPDATE garmin_health SET complete = true, read_back_to = '2026-04-10', first_day = '2026-04-12', skipped_days = '{2026-03-01,2026-03-02}', due_at = now() + interval '1 hour'
		WHERE user_id = $1 AND kind = 'heart_rate'`)
	f.exec(`UPDATE garmin_health SET read_back_to = '2025-06-01', first_day = '2025-06-02', skipped_days = '{2026-03-02}', problem = 'refused', retry_at = now() + interval '1 hour', due_at = now() + interval '1 hour'
		WHERE user_id = $1 AND kind = 'body_battery'`)
	f.exec(`UPDATE garmin_health SET read_back_to = '2026-03-20', problem = 'unavailable', retry_at = now() + interval '1 hour', due_at = now() + interval '1 hour' WHERE user_id = $1 AND kind = 'oxygen'`)
	f.exec(`UPDATE garmin_health SET problem = 'refused', retry_at = now() + interval '1 hour', due_at = now() + interval '1 hour' WHERE user_id = $1 AND kind = 'daily'`)
	f.exec(`UPDATE garmin_health SET problem = 'unreadable', retry_at = now() + interval '1 hour' WHERE user_id = $1 AND kind = 'hrv'`)
	waiting := `"enabled":true,"complete":false,"since":null,"read_back_to":"2026-04-01","skipped":0,"problem":"refused","retry_at":null}`
	c = f.call(f.h.GetGarminConnection, "", http.StatusOK, "").Connection
	retry := c.Health[0].RetryAt
	f.wantHealth("in the middle", c, `[
		{"kind":"daily","enabled":true,"complete":false,"since":null,"read_back_to":null,"skipped":0,"problem":"refused","retry_at":null},
		{"kind":"sleep",`+waiting+`,{"kind":"hrv",`+strings.Replace(waiting, "refused", "unreadable", 1)+`,
		{"kind":"weight","enabled":true,"complete":true,"since":"2019-03-12","read_back_to":"2008-01-01","skipped":2,"problem":null,"retry_at":null},
		{"kind":"fitness_age",`+waiting+`,
		{"kind":"courses","enabled":true,"complete":false,"since":"2025-06-02","read_back_to":"2026-03-20","skipped":2,"problem":"refused","retry_at":null,"parts":[
			{"kind":"heart_rate","complete":true,"since":"2026-04-12","read_back_to":"2026-04-10","skipped":2,"problem":"refused","retry_at":null},
			{"kind":"body_battery","complete":false,"since":"2025-06-02","read_back_to":"2025-06-01","skipped":1,"problem":"refused","retry_at":null},
			{"kind":"oxygen","complete":false,"since":null,"read_back_to":"2026-03-20","skipped":0,"problem":"refused","retry_at":null}]}]`)
	if retry == nil || c.NextFetchAt == nil || time.Until(*c.NextFetchAt) < 50*time.Minute {
		t.Errorf("next attempt at %v, next fetch at %v", retry, c.NextFetchAt)
	}
	// Without that problem of the list of days, the first curve with one counts.
	f.exec(`UPDATE garmin_health SET problem = NULL, retry_at = NULL, complete = true WHERE user_id = $1 AND kind = 'daily'`)
	f.exec(`UPDATE garmin_health SET read_back_to = NULL WHERE user_id = $1 AND kind = 'body_battery'`)
	courses := f.call(f.h.GetGarminConnection, "", http.StatusOK, "").Connection.Health[5]
	if parts := courses.Parts; courses.Problem == nil || *courses.Problem != "refused" || courses.RetryAt == nil || courses.ReadBackTo != nil ||
		parts[0].Problem != nil || *parts[1].Problem != "refused" || *parts[2].Problem != "unavailable" {
		t.Errorf("curves: %+v", courses)
	}
	f.exec(`UPDATE garmin_health SET problem = 'refused', retry_at = now() + interval '1 hour', complete = false WHERE user_id = $1 AND kind = 'daily'`)
	// Opening the list of activities changes nothing about that.
	if found := f.call(f.h.CompareGarmin, "", http.StatusOK, ""); found.Connection.SelectionConfirmed || *found.Connection.Health[0].Problem != "refused" {
		t.Errorf("compared: %+v", found.Connection)
	}
	f.wantFetch("compared", false)
	f.call(f.h.FetchGarmin, "", http.StatusOK, "")
	f.wantFetch("fetch now", true)
}
