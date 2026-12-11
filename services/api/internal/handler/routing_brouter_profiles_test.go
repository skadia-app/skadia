package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

func brouterProfileHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	dir := t.TempDir()
	return &Handler{Config: &HandlerConfig{DeploymentProfile: "full", BRouterProfilesDir: dir}}, dir
}

func uploadBrouterProfile(t *testing.T, h *Handler, filename, content string) (int, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte(content))
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/routing/brouter-profiles", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rr := httptest.NewRecorder()
	h.HandleUploadBrouterProfile(rr, req)
	var out map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func deleteBrouterProfile(h *Handler, name string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/routing/brouter-profiles/"+name, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("name", name)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.HandleDeleteBrouterProfile(rr, req)
	return rr
}

func TestSegmentBuildProfiles(t *testing.T) {
	if got := geodata.SegmentBuildProfiles(); !slices.Equal(got, []string{"all", "trekking", "softaccess"}) {
		t.Fatalf("build profiles = %v", got)
	}
	if geodata.SegmentBuildProfile("lookups") || geodata.SegmentBuildProfile("hiking-mountain") {
		t.Fatal("not a build profile")
	}
}

// Deleting a profile the segment build reads is refused with 409; the
// file stays. Other profiles are deleted.
func TestBRouterProfiles_DeleteRefusesBuildProfiles(t *testing.T) {
	h, dir := brouterProfileHandler(t)
	for _, name := range append(geodata.SegmentBuildProfiles(), "custom") {
		if err := os.WriteFile(filepath.Join(dir, name+".brf"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range geodata.SegmentBuildProfiles() {
		rr := deleteBrouterProfile(h, name)
		var me struct {
			Error   string         `json:"error"`
			Details map[string]any `json:"details"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &me)
		if rr.Code != http.StatusConflict || me.Error != brouterProfileProtected || me.Details["name"] != name {
			t.Errorf("delete %s: %d %s", name, rr.Code, rr.Body.String())
		}
		if _, err := os.Stat(filepath.Join(dir, name+".brf")); err != nil {
			t.Errorf("%s removed: %v", name, err)
		}
	}
	if rr := deleteBrouterProfile(h, "custom"); rr.Code != http.StatusNoContent {
		t.Fatalf("delete custom: %d %s", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "custom.brf")); !os.IsNotExist(err) {
		t.Fatalf("custom kept: %v", err)
	}
}

// Replacing a build profile with other content is accepted with the notice
// that the built segments are outdated; the same content or another
// profile carries no notice.
func TestBRouterProfiles_UploadOverBuildProfileNotes(t *testing.T) {
	h, dir := brouterProfileHandler(t)
	if err := os.WriteFile(filepath.Join(dir, "trekking.brf"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := uploadBrouterProfile(t, h, "trekking.brf", "new")
	if code != http.StatusCreated || out["notice"] != brouterNoticeSegmentsOutdated || out["build_profile"] != true {
		t.Fatalf("replace: %d %v", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "trekking.brf")); string(b) != "new" {
		t.Fatalf("content %q", b)
	}
	if code, out := uploadBrouterProfile(t, h, "trekking.brf", "new"); code != http.StatusCreated || out["notice"] != nil {
		t.Fatalf("same content: %d %v", code, out)
	}
	if code, out := uploadBrouterProfile(t, h, "softaccess.brf", "first"); code != http.StatusCreated || out["notice"] != brouterNoticeSegmentsOutdated {
		t.Fatalf("new build profile: %d %v", code, out)
	}
	if code, out := uploadBrouterProfile(t, h, "custom.brf", "c"); code != http.StatusCreated || out["notice"] != nil || out["build_profile"] != false {
		t.Fatalf("other profile: %d %v", code, out)
	}
}
