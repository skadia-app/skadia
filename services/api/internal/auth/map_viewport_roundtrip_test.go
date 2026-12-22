package auth

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMapViewportPersonalExportRestoreAndDelete(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing_target_layer_%t", existing), func(t *testing.T) { mapViewportPersonalRoundtrip(t, existing) })
	}
}

func mapViewportPersonalRoundtrip(t *testing.T, existing bool) {
	t.Helper()
	pool := openGearExportDB(t)
	db := &database.DB{Pool: pool}
	source, other, target := createUserForGearTest(t, pool), createUserForGearTest(t, pool), createUserForGearTest(t, pool)
	const layerName = "Synthetic personal base"
	const sourceURL = "https://203.0.113.10/source/{z}/{x}/{y}.png"
	const targetURL = "https://203.0.113.10/target/{z}/{x}/{y}.png"
	var sourceLayerID, existingTargetID int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO user_map_layers(user_id,role,name,source_kind,url_template) VALUES($1,'base',$2,'raster_tiles',$3) RETURNING id`, source, layerName, sourceURL).Scan(&sourceLayerID); err != nil {
		t.Fatal(err)
	}
	if existing {
		if err := pool.QueryRow(t.Context(), `INSERT INTO user_map_layers(user_id,role,name,source_kind,url_template) VALUES($1,'base',$2,'raster_tiles',$3) RETURNING id`, target, "SYNTHETIC PERSONAL BASE", targetURL).Scan(&existingTargetID); err != nil {
			t.Fatal(err)
		}
	}
	a := model.MapViewport{Center: [2]float64{14.5, 35.25}, Zoom: 7.125, ViewMode: "heatmap", BaseStyle: fmt.Sprintf("user-base-%d", sourceLayerID)}
	b := model.MapViewport{Center: [2]float64{-11, -22}, Zoom: 0, ViewMode: "off", BaseStyle: "offline"}
	for id, v := range map[string]*model.MapViewport{source: &a, other: &b} {
		if err := db.SetUserMapViewport(t.Context(), id, v); err != nil {
			t.Fatal(err)
		}
	}
	path := runExportForUser(t, pool, source)
	rows := readZIPEntry(t, path, "data/profile.json")
	if len(rows) != 1 || rows[0]["id"] != source {
		t.Fatal("profile export includes the wrong account")
	}
	raw, err := json.Marshal(rows[0]["map_viewport"])
	if err != nil {
		t.Fatal(err)
	}
	got, err := model.ParseMapViewport(raw)
	if err != nil || got == nil || *got != a {
		t.Fatal("profile export lost viewport")
	}
	var email, username string
	if err := pool.QueryRow(t.Context(), `SELECT email,username FROM users WHERE id=$1`, target).Scan(&email, &username); err != nil {
		t.Fatal(err)
	}
	src, err := dataimport.NewZipSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	engine := &dataimport.Engine{DB: pool, ShadowFS: newRoundtripShadowFS()}
	result, err := engine.RunImport(t.Context(), dataimport.ImportInput{Source: src, TargetUserID: target})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) > 0 {
		t.Fatalf("restore errors: %v", result.Errors)
	}
	var targetLayerID int64
	var restoredURL string
	if err := pool.QueryRow(t.Context(), `SELECT id,url_template FROM user_map_layers WHERE user_id=$1 AND lower(name)=lower($2)`, target, layerName).Scan(&targetLayerID, &restoredURL); err != nil {
		t.Fatal(err)
	}
	if targetLayerID == sourceLayerID {
		t.Fatal("restore reused a source account's layer ID")
	}
	if existing && (targetLayerID != existingTargetID || restoredURL != targetURL) {
		t.Fatal("restore replaced the existing target layer")
	}
	if !existing && restoredURL != sourceURL {
		t.Fatal("restore lost the own map address")
	}
	restored := a
	restored.BaseStyle = fmt.Sprintf("user-base-%d", targetLayerID)
	got, err = db.GetUserMapViewport(t.Context(), target)
	if err != nil || got == nil || *got != restored {
		t.Fatal("viewport not restored to target")
	}
	got, err = db.GetUserMapViewport(t.Context(), other)
	if err != nil || got == nil || *got != b {
		t.Fatal("restore changed unrelated account")
	}
	var currentEmail, currentUsername string
	if err := pool.QueryRow(t.Context(), `SELECT email,username FROM users WHERE id=$1`, target).Scan(&currentEmail, &currentUsername); err != nil || currentEmail != email || currentUsername != username {
		t.Fatal("restore changed protected target identity")
	}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at=NOW() WHERE id=$1`, source); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteUserData(t.Context(), source, nil); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1)`, source).Scan(&exists); err != nil || exists {
		t.Fatal("deleted account retained viewport row")
	}
	got, err = db.GetUserMapViewport(t.Context(), target)
	if err != nil || got == nil || *got != restored {
		t.Fatal("source deletion changed restored preference")
	}
}
