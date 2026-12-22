package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
	"github.com/skadia-app/skadia/services/api/internal/systemstatus"
)

// brouterVersionDirs returns a profiles directory with lookups.dat version
// lookup and a segment directory with one segment per given format version.
func brouterVersionDirs(t *testing.T, lookup int, segments ...int) (profiles, segs string) {
	t.Helper()
	profiles, segs = osmtest.ProfilesDir(t, lookup), t.TempDir()
	for i, v := range segments {
		if err := os.WriteFile(filepath.Join(segs, "E"+strconv.Itoa(5*i)+"_N45.rd5"), osmtest.SegmentBody(v, 200, 0), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return profiles, segs
}

func healthzBRouterSegments(t *testing.T, h *Handler) (string, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	h.Healthz(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var body map[string]any
	if err := json.NewDecoder(w.Result().Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	seg, _ := body["brouter_segments"].(map[string]any)
	status, _ := body["status"].(string)
	return status, seg
}

// The router's port stays open with segments of another format version;
// /healthz and the admin status report them.
func TestBRouterSegmentFormatMismatchIsReported(t *testing.T) {
	caps := capabilities.Capabilities{Features: map[string]capabilities.FeatureState{
		capabilities.KeyBRouter: {Configured: true, Available: true},
	}}

	profiles, segs := brouterVersionDirs(t, 10, 10, 11, 11)
	h := &Handler{Config: &HandlerConfig{BRouterURL: "http://brouter:17777", BRouterProfilesDir: profiles, BRouterSegmentsDir: segs}}
	// The overall status is degraded without a database anyway; the
	// segment entry is what is checked here.
	_, seg := healthzBRouterSegments(t, h)
	if seg["status"] != "incompatible" || seg["incompatible"] != float64(2) || seg["lookup_version"] != float64(10) {
		t.Errorf("healthz: brouter_segments %v", seg)
	}
	got := h.collectBRouterComponent(context.Background(), caps)
	if got.State != systemstatus.StatusDegraded || got.ReasonCode != "brouter_segments_incompatible" || got.Details["incompatible_segment_count"] != "2" {
		t.Errorf("admin status %+v", got)
	}

	// Positive control: matching segments.
	profiles, segs = brouterVersionDirs(t, 10, 10, 10)
	h.Config.BRouterProfilesDir, h.Config.BRouterSegmentsDir = profiles, segs
	if _, seg := healthzBRouterSegments(t, h); seg["status"] != "ok" {
		t.Errorf("healthz matching: %v", seg)
	}
	if got := h.collectBRouterComponent(context.Background(), caps); got.State != systemstatus.StatusOK {
		t.Errorf("admin status matching %+v", got)
	}

	// lookups.dat missing.
	h.Config.BRouterProfilesDir = t.TempDir()
	if _, seg := healthzBRouterSegments(t, h); seg["status"] != "check failed" {
		t.Errorf("healthz without lookups.dat: %v", seg)
	}
	if got := h.collectBRouterComponent(context.Background(), caps); got.ReasonCode != "brouter_segment_check_failed" {
		t.Errorf("admin status without lookups.dat %+v", got)
	}

	// A check is reused for a while: a changed file shows up later.
	profiles, segs = brouterVersionDirs(t, 10, 10)
	h.Config.BRouterProfilesDir, h.Config.BRouterSegmentsDir = profiles, segs
	if _, seg := healthzBRouterSegments(t, h); seg["status"] != "ok" {
		t.Fatalf("healthz before change: %v", seg)
	}
	if err := os.WriteFile(filepath.Join(segs, "E0_N45.rd5"), osmtest.SegmentBody(11, 200, 0), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, seg := healthzBRouterSegments(t, h); seg["status"] != "ok" {
		t.Errorf("healthz within the cache time: %v", seg)
	}

	// This process does not mount the profiles directory: not checked here.
	h.Config.BRouterProfilesDir = filepath.Join(t.TempDir(), "absent")
	if _, seg := healthzBRouterSegments(t, h); seg["status"] != "not checked" {
		t.Errorf("healthz without the volume: %v", seg)
	}

	// No BRouter configured: nothing to check.
	h.Config.BRouterURL = ""
	if _, seg := healthzBRouterSegments(t, h); seg["status"] != "not configured" {
		t.Errorf("healthz unconfigured: %v", seg)
	}
}

func TestBRouterSegmentStatusDistinguishesMissingAndUnchecked(t *testing.T) {
	caps := capabilities.Capabilities{Features: map[string]capabilities.FeatureState{capabilities.KeyBRouter: {Configured: true, Available: true}}}
	for _, tc := range []struct{ name, health, reason string }{
		{"empty", "missing", "brouter_segments_missing"},
		{"absent", "missing", "brouter_segments_missing"},
		{"not a directory", "check failed", "brouter_segment_check_failed"},
		{"no profiles", "not checked", "brouter_segments_not_checked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profiles, segs := brouterVersionDirs(t, 10)
			switch tc.name {
			case "absent":
				segs = filepath.Join(segs, "absent")
			case "not a directory":
				segs = filepath.Join(profiles, "lookups.dat")
			case "no profiles":
				profiles = filepath.Join(profiles, "absent")
			}
			h := &Handler{Config: &HandlerConfig{BRouterURL: "http://brouter:17777", BRouterProfilesDir: profiles, BRouterSegmentsDir: segs}}
			_, seg := healthzBRouterSegments(t, h)
			if seg["status"] != tc.health {
				t.Fatalf("health=%v", seg)
			}
			got := h.collectBRouterComponent(context.Background(), caps)
			if got.ReasonCode != tc.reason {
				t.Fatalf("admin=%+v", got)
			}
			for key := range seg {
				if key != "status" && key != "lookup_version" && key != "incompatible" {
					t.Fatalf("unexpected public detail %s", key)
				}
			}
		})
	}
}
