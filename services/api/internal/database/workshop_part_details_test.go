package database

import (
	"testing"
)

func commitWorkshopTest(t *testing.T, db *DB, owner string, r WorkshopRequest) WorkshopResult {
	t.Helper()
	preview, err := db.PreviewWorkshop(t.Context(), owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(t.Context(), owner, r)
	if err != nil {
		t.Fatalf("%v %+v", err, preview.Issues)
	}
	return result
}
