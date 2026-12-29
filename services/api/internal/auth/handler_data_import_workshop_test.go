package auth

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// An archive without workshop history cannot add equipment to an account
// that keeps its equipment in the workshop history. The restore completes
// without the archive's equipment, the job names the notice and the
// workshop review lists it.
func TestDataImportReportsSkippedWorkshopRecords(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	clearActiveDataImportJobsForTest(t, pool)
	userID := createArtifactExportUser(t, pool)
	// A switched account left behind blocks the migration downgrade tests.
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID) })
	if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Local','bike','bike')`, userID); err != nil {
		t.Fatal(err)
	}
	db := &database.DB{Pool: pool}
	view, err := db.WorkshopView(ctx, userID, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC().Truncate(time.Microsecond), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, userID, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, userID, r); err != nil {
		t.Fatal(err)
	}

	source := uuid.NewString()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		"manifest.json":  `{"format_version":1,"schema_migration":444,"user_id":"` + source + `"}`,
		"data/gear.json": `[{"id":"` + uuid.NewString() + `","user_id":"` + source + `","name":"Archived","type":"bike","scope":"bike"}]`,
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	store, artifact, zipPath := stageSingleImportArtifactForTest(t, ctx, userID, buf.Bytes(), false)
	jobID := artifact.Objects[0].JobID
	h := &Handler{DB: db, Config: &config.Config{}, ArtifactStore: store.LocalStore, shutdownCtx: ctx}
	h.runImportJob(ctx, jobID, userID, zipPath)

	w := httptest.NewRecorder()
	h.DataImportStatus(w, newJobActionRequest(t, userID, http.MethodGet, "/api/v1/auth/data-import/"+jobID, jobID))
	var resp struct {
		Status         string `json:"status"`
		WorkshopNotice string `json:"workshop_notice"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "completed" || resp.WorkshopNotice != database.WorkshopRestoreLegacyIntoHistory {
		t.Fatalf("status response %s", w.Body.String())
	}
	var gear int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM gear WHERE user_id=$1`, userID).Scan(&gear); err != nil || gear != 1 {
		t.Fatalf("gear after restore %d: %v", gear, err)
	}
	view, err = db.WorkshopView(ctx, userID, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.RestoreNotices) != 1 || view.RestoreNotices[0].Reason != database.WorkshopRestoreLegacyIntoHistory {
		t.Fatalf("restore notices %+v", view.RestoreNotices)
	}
}
