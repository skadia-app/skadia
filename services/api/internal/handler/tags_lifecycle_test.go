package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestCreateManualActivitySyncsTagJunction(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	dir := t.TempDir()
	h.ShadowFS = shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	ctx := context.Background()

	tag, err := db.CreateTag(ctx, userID, "ManualTag", "#224466", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	payload, _ := json.Marshal(CreateManualActivityRequest{
		SportType:    "strength",
		Title:        "Core Session",
		StartedAt:    time.Now().UTC().Format(time.RFC3339),
		ElapsedTimeS: 1800,
		Tags:         []string{tag.ID},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/manual", bytes.NewReader(payload))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	w := httptest.NewRecorder()
	h.CreateManualActivity(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateManualActivity status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.ID == "" {
		t.Fatalf("unmarshal manual activity response: %v (%s)", err, w.Body.String())
	}

	var linked bool
	var count int
	if err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
		        (SELECT activity_count FROM tags WHERE id = $2)`,
		resp.ID, tag.ID).Scan(&linked, &count); err != nil {
		t.Fatalf("query junction & count: %v", err)
	}
	if !linked || count != 1 {
		t.Fatalf("manual activity tag state: linked=%v count=%d, want true/1", linked, count)
	}
}
