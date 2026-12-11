package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// vopGet reads GET …/value-check/open-parts as userID.
func (e *rvtEnv) vopGet(userID, id string) (int, string) {
	e.t.Helper()
	rec := e.vcrGet(userID, "/api/v1/activities/"+id+"/value-check/open-parts")
	return rec.Code, rec.Body.String()
}

func (e *rvtEnv) vopActivity(userID string, parent *string) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, title, started_at, parent_id)
		VALUES ($1, 'hiking', 'Synthetic part', now(), $2) RETURNING id`, userID, parent).Scan(&id); err != nil {
		e.t.Fatalf("insert activity: %v", err)
	}
	return id
}

func (e *rvtEnv) vopOpen(userID, id string) {
	e.t.Helper()
	e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, review_state)
	        VALUES ($1, $2, 'distance', 'open')`, id, userID)
}

// TestValueCheckOpenParts: the route lists the open parts of the owner's
// activity with their fields, answers an empty list (not null) without any,
// and 404 for another user's or an unknown activity.
func TestValueCheckOpenParts(t *testing.T) {
	e := newRVTEnv(t)
	other := insertTestUser(t, e.pool)

	parent := e.vopActivity(e.userID, nil)
	child := e.vopActivity(e.userID, &parent)
	e.vopOpen(e.userID, child)
	e.vopActivity(e.userID, &parent) // clean part
	merged := e.vopActivity(e.userID, nil)
	source := e.vopActivity(e.userID, nil)
	e.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
	        VALUES ($1, $2, 'distance_m', $3)`, merged, source, e.userID)
	e.vopOpen(e.userID, source)
	clean := e.vopActivity(e.userID, nil)

	type part struct {
		ActivityID string   `json:"activity_id"`
		Kind       string   `json:"kind"`
		Title      *string  `json:"display_title"`
		SportType  string   `json:"sport_type"`
		StartedAt  string   `json:"started_at"`
		Metrics    []string `json:"metrics"`
	}
	read := func(id string) []part {
		t.Helper()
		code, body := e.vopGet(e.userID, id)
		if code != http.StatusOK {
			t.Fatalf("GET open-parts %s: %d %s", id, code, body)
		}
		var resp struct {
			OpenParts *[]part `json:"open_parts"`
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil || resp.OpenParts == nil {
			t.Fatalf("open-parts body %s (%v)", body, err)
		}
		return *resp.OpenParts
	}

	got := read(parent)
	if len(got) != 1 || got[0].ActivityID != child || got[0].Kind != "multisport_child" ||
		got[0].Title == nil || *got[0].Title != "Synthetic part" || got[0].SportType != "hiking" ||
		got[0].StartedAt == "" || strings.Join(got[0].Metrics, ",") != "distance" {
		t.Errorf("parent parts %+v, want the child with distance", got)
	}
	if got := read(merged); len(got) != 1 || got[0].ActivityID != source || got[0].Kind != "fusion_source" {
		t.Errorf("merged parts %+v, want the source", got)
	}
	// The links of the parts lead to their own pages: the detail of a
	// multisport part and of a fusion source is served to the owner.
	for _, id := range []string{child, source} {
		if rec := e.vcrGet(e.userID, "/api/v1/activities/"+id); rec.Code != http.StatusOK {
			t.Errorf("detail of part %s: %d %s", id, rec.Code, rec.Body.String())
		}
	}
	if code, body := e.vopGet(e.userID, clean); code != http.StatusOK || !strings.Contains(body, `"open_parts":[]`) {
		t.Errorf("clean activity: %d %s, want an empty list", code, body)
	}
	if code, body := e.vopGet(other, parent); code != http.StatusNotFound {
		t.Errorf("another user's activity: %d %s, want 404", code, body)
	}
	if code, body := e.vopGet(e.userID, uuid.NewString()); code != http.StatusNotFound {
		t.Errorf("unknown activity: %d %s, want 404", code, body)
	}
}
