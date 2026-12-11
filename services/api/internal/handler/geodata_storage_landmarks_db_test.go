package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// storageLandmarks returns the landmarks field of GET /storage as JSON.
func (e *geoTestEnv) storageLandmarks() string {
	e.t.Helper()
	rr := e.do(http.MethodGet, "/api/v1/admin/geodata/storage", "")
	e.expect(rr, http.StatusOK, "")
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		e.t.Fatal(err)
	}
	raw, ok := body["landmarks"]
	if !ok {
		e.t.Fatalf("storage misses landmarks: %s", rr.Body.String())
	}
	return string(raw)
}

func (e *geoTestEnv) upsertArtifact(a geodata.Artifact) {
	e.t.Helper()
	if err := geodata.UpsertArtifacts(context.Background(), e.tx, []geodata.Artifact{a}); err != nil {
		e.t.Fatal(err)
	}
}

// The landmark state in GET /storage: null without a row; present with
// built_at and outdated once the tiles change; failed with the error, its
// failures and, while the backoff lasts, retry_at.
func TestGeodataAPI_StorageLandmarks(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	if got := e.storageLandmarks(); got != "null" {
		t.Fatalf("no row: %s", got)
	}

	tile := func(version string) {
		e.upsertArtifact(geodata.Artifact{Kind: geodata.KindRoutingTile, Cell: "46_10",
			State: geodata.ArtifactPresent, InputVersion: &version})
	}
	tile("v1")
	vers, err := geodata.InputVersions(ctx, e.tx, geodata.VersionEnv{}, geodata.KindRoutingLandmarks,
		[]string{geodata.LandmarksCell}, nil)
	if err != nil {
		t.Fatal(err)
	}
	current := vers[geodata.LandmarksCell]
	builtAt := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	origin := geodata.OriginBuild
	landmarks := func(state, version string, built *time.Time, e2 *geodata.ErrorInfo) {
		e.upsertArtifact(geodata.Artifact{Kind: geodata.KindRoutingLandmarks, Cell: geodata.LandmarksCell,
			State: state, Origin: &origin, InputVersion: &version, BuiltAt: built, Error: e2})
	}

	landmarks(geodata.ArtifactPresent, current, &builtAt, nil)
	if got, want := e.storageLandmarks(),
		`{"state":"present","outdated":false,"built_at":"2026-12-01T03:00:00Z","error":null,"retry_at":null}`; got != want {
		t.Fatalf("present:\n got %s\nwant %s", got, want)
	}
	tile("v2")
	if got, want := e.storageLandmarks(),
		`{"state":"present","outdated":true,"built_at":"2026-12-01T03:00:00Z","error":null,"retry_at":null}`; got != want {
		t.Fatalf("outdated:\n got %s\nwant %s", got, want)
	}

	// Two failures on the present tiles, an hour ago: the next attempt
	// waits two days less the slack (36 h after the failure).
	vers, err = geodata.InputVersions(ctx, e.tx, geodata.VersionEnv{}, geodata.KindRoutingLandmarks,
		[]string{geodata.LandmarksCell}, nil)
	if err != nil {
		t.Fatal(err)
	}
	current = vers[geodata.LandmarksCell]
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	stamp := at.Format(time.RFC3339)
	failed := func(code string, n int) *geodata.ErrorInfo {
		return &geodata.ErrorInfo{Code: code, Step: geodata.PhaseLandmarks, Message: "out of memory",
			At: &at, Params: map[string]any{"failures": n}}
	}
	landmarks(geodata.ArtifactFailed, current, nil, failed(geodata.CodeLandmarksFailed, 2))
	if got, want := e.storageLandmarks(),
		`{"state":"failed","outdated":false,"built_at":null,`+
			`"error":{"code":"routing_landmarks_failed","params":{"failures":2},"at":"`+stamp+`"},`+
			`"retry_at":"`+at.Add(36*time.Hour).Format(time.RFC3339)+`"}`; got != want {
		t.Fatalf("failed:\n got %s\nwant %s", got, want)
	}

	// A stop keeps the count and does not back off.
	landmarks(geodata.ArtifactFailed, current, nil, failed(geodata.CodeLandmarksStopped, 1))
	if got, want := e.storageLandmarks(),
		`{"state":"failed","outdated":false,"built_at":null,`+
			`"error":{"code":"routing_landmarks_stopped","params":{"failures":1},"at":"`+stamp+`"},"retry_at":null}`; got != want {
		t.Fatalf("stopped:\n got %s\nwant %s", got, want)
	}

	// A failure on older tiles: outdated, and the count no longer holds
	// the next attempt back.
	landmarks(geodata.ArtifactFailed, "older", nil, failed(geodata.CodeLandmarksFailed, 3))
	if got, want := e.storageLandmarks(),
		`{"state":"failed","outdated":true,"built_at":null,`+
			`"error":{"code":"routing_landmarks_failed","params":{"failures":3},"at":"`+stamp+`"},"retry_at":null}`; got != want {
		t.Fatalf("failed on older tiles:\n got %s\nwant %s", got, want)
	}
}
