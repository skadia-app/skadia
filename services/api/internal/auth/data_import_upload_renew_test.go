package auth

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// steppedUpload sends a body in pieces and calls before[i] ahead of piece i.
type steppedUpload struct {
	pieces [][]byte
	before []func()
}

func (b *steppedUpload) Read(p []byte) (int, error) {
	if len(b.pieces) == 0 {
		return 0, io.EOF
	}
	if len(b.before) == len(b.pieces) {
		b.before[0]()
		b.before = b.before[1:]
	}
	n := copy(p, b.pieces[0])
	if b.pieces[0] = b.pieces[0][n:]; len(b.pieces[0]) == 0 {
		b.pieces = b.pieces[1:]
	}
	return n, nil
}

// inThirds sends content in three pieces, with age before the second and check
// before the third.
func inThirds(content []byte, age, check func()) io.ReadCloser {
	third := len(content) / 3
	return io.NopCloser(&steppedUpload{
		pieces: [][]byte{content[:third], content[third : 2*third], content[2*third:]},
		before: []func(){func() {}, age, check},
	})
}

func renewUploadsAtOnce(t *testing.T) {
	t.Helper()
	every := importUploadRenewEvery
	importUploadRenewEvery = 0
	t.Cleanup(func() { importUploadRenewEvery = every })
}

// A single file that takes longer than the 30 minutes of the maintenance
// must not lose its job and its staged data while it still comes in.
func TestSingleZipImportSurvivesStaleRuleWhileUploading(t *testing.T) {
	h, userID, fixture := checkedImportHandlerForTest(t)
	renewUploadsAtOnce(t)
	req := newDataImportUploadRequest(t, userID, bytes.Repeat([]byte("x"), 300<<10))
	content, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	var status string
	req.Body = inThirds(content, func() {
		if _, err := fixture.DB.Pool.Exec(t.Context(), `UPDATE background_jobs SET updated_at = NOW() - INTERVAL '31 minutes' WHERE user_id = $1`, userID); err != nil {
			t.Errorf("age job: %v", err)
		}
	}, func() {
		if err := h.cleanupStaleImportJobs(dbaccount.System(t.Context(), dbaccount.Jobs)); err != nil {
			t.Errorf("cleanupStaleImportJobs: %v", err)
		}
		if err := fixture.DB.Pool.QueryRow(t.Context(), `SELECT status FROM background_jobs WHERE user_id = $1`, userID).Scan(&status); err != nil {
			t.Errorf("select status: %v", err)
		}
	})

	w := httptest.NewRecorder()
	h.DataImport(w, asAccount(req, userID))
	if w.Code != http.StatusAccepted {
		t.Errorf("status = %d body=%s", w.Code, w.Body.String())
	}
	if status != "uploading" {
		t.Errorf("job was %q during its upload, want uploading", status)
	}
}

// Nobody may take over a part that is still coming in.
func TestMultipartImportPartKeepsItsClaimWhileUploading(t *testing.T) {
	h, userID, fixture := checkedImportHandlerForTest(t)
	renewUploadsAtOnce(t)
	data := minimalImportZip(t)
	jobID := createMultipartImportSessionForTest(t, fixture, userID, []multipartExpectedPart{{name: "metadata.zip", role: "metadata", data: data}})
	req := newPartUploadRequest(t, userID, jobID, "metadata.zip", nil)
	claimed := false
	req.Body = inThirds(data, func() {
		if _, err := fixture.DB.Pool.Exec(t.Context(), `
			UPDATE background_jobs
			SET metadata = jsonb_set(metadata, '{import_upload,parts,0,receiving_started_at}', to_jsonb(NOW() - INTERVAL '45 minutes'))
			WHERE id = $1`, jobID); err != nil {
			t.Errorf("age claim: %v", err)
		}
	}, func() {
		claimed = true
		if _, _, _, err := h.claimImportUploadPart(dbaccount.As(t.Context(), userID), jobID, userID, "metadata.zip"); !errors.Is(err, errImportPartInProgress) {
			t.Errorf("second claim error = %v, want in progress", err)
		}
	})

	w := httptest.NewRecorder()
	h.DataImportMultipartPart(w, asAccount(req, userID))
	if w.Code != http.StatusAccepted || !claimed {
		t.Errorf("status = %d body=%s, tried a second claim: %v", w.Code, w.Body.String(), claimed)
	}
}

func TestRenewingReaderWaitsBetweenRenewals(t *testing.T) {
	renewals := 0
	r := &renewingReader{Reader: strings.NewReader("data"), last: time.Now(), renew: func() error { renewals++; return nil }}
	if _, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, r, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if renewals != 0 {
		t.Errorf("%d renewals right after the start, want none", renewals)
	}
	r = &renewingReader{Reader: strings.NewReader("data"), last: time.Now().Add(-importUploadRenewEvery), renew: func() error { renewals++; return nil }}
	if _, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, r, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if renewals != 1 {
		t.Errorf("%d renewals when one is due, want 1", renewals)
	}
}

// A request that lost its part must not take it back, end the claim of the
// request that has it now, or store its own data.
func TestImportPartThatWasTakenOverEnds(t *testing.T) {
	for name, renewEvery := range map[string]time.Duration{"while uploading": 0, "at the end": time.Hour} {
		t.Run(name, func(t *testing.T) {
			h, userID, fixture := checkedImportHandlerForTest(t)
			renewUploadsAtOnce(t)
			importUploadRenewEvery = renewEvery
			data := minimalImportZip(t)
			jobID := createMultipartImportSessionForTest(t, fixture, userID, []multipartExpectedPart{{name: "metadata.zip", role: "metadata", data: data}})
			account := dbaccount.As(t.Context(), userID)
			var second string
			req := newPartUploadRequest(t, userID, jobID, "metadata.zip", nil)
			req.Body = inThirds(data, func() {
				if _, err := fixture.DB.Pool.Exec(t.Context(), `
					UPDATE background_jobs
					SET metadata = jsonb_set(metadata, '{import_upload,parts,0,receiving_started_at}', to_jsonb(NOW() - INTERVAL '45 minutes'))
					WHERE id = $1`, jobID); err != nil {
					t.Errorf("age claim: %v", err)
				}
				_, upload, i, err := h.claimImportUploadPart(account, jobID, userID, "metadata.zip")
				if err != nil {
					t.Errorf("take over: %v", err)
					return
				}
				second = upload.Parts[i].ReceivingID
			}, func() {})

			w := httptest.NewRecorder()
			h.DataImportMultipartPart(w, asAccount(req, userID))
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "upload_expired") {
				t.Errorf("answer %d %s, want 409 upload_expired", w.Code, w.Body.String())
			}
			_, upload, err := h.loadImportUpload(account, jobID, userID)
			if err != nil {
				t.Fatal(err)
			}
			if part := upload.Parts[0]; second == "" || !part.Receiving || part.ReceivingID != second || part.Received {
				t.Errorf("part is %+v, want the claim %q of the second request", part, second)
			}
		})
	}
}

// An upload whose job was cancelled ends instead of coming in for nothing.
func TestImportUploadEndsWithItsJob(t *testing.T) {
	h, userID, fixture := checkedImportHandlerForTest(t)
	renewUploadsAtOnce(t)
	req := newDataImportUploadRequest(t, userID, bytes.Repeat([]byte("x"), 300<<10))
	content, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	// The form reader reads ahead, so the end shows only some pieces later.
	upload := &steppedUpload{}
	for piece := range slices.Chunk(content, 30<<10) {
		upload.pieces = append(upload.pieces, piece)
		upload.before = append(upload.before, func() {})
	}
	upload.before[1] = func() {
		if _, err := fixture.DB.Pool.Exec(t.Context(), `UPDATE background_jobs SET status = 'failed' WHERE user_id = $1`, userID); err != nil {
			t.Errorf("end job: %v", err)
		}
	}
	upload.before[len(upload.before)-1] = func() { t.Error("the upload went on without its job") }
	req.Body = io.NopCloser(upload)

	w := httptest.NewRecorder()
	h.DataImport(w, asAccount(req, userID))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "upload_expired") {
		t.Errorf("answer %d %s, want 409 upload_expired", w.Code, w.Body.String())
	}
}
