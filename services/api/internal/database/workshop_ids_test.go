package database

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Requests and journal entries carry IDs as text. An ID names the same row in
// upper and lower case, and text that is no ID names none.
func TestWorkshopTextIDsNameTheirRows(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()

	if err := RecordWorkshopRestoreNotice(ctx, db.Pool, owner, "archive", WorkshopRestoreHistoryDiffers, nil, nil); err != nil {
		t.Fatal(err)
	}
	notices, err := loadWorkshopRestoreNotices(ctx, db.Pool, owner)
	if err != nil || len(notices) != 1 {
		t.Fatalf("notices = %+v, %v", notices, err)
	}
	if err := db.DismissWorkshopRestoreNotice(ctx, owner, uuid.NewString()); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("dismiss another notice: %v", err)
	}
	if err := db.DismissWorkshopRestoreNotice(ctx, owner, strings.ToUpper(notices[0].ID)); err != nil {
		t.Fatalf("dismiss in upper case: %v", err)
	}
	if notices, err = loadWorkshopRestoreNotices(ctx, db.Pool, owner); err != nil || len(notices) != 0 {
		t.Fatalf("open notices = %+v, %v", notices, err)
	}

	// The last digits hold letters, so both spellings differ.
	receipt, gone := uuid.NewString()[:24]+"abcdefabcdef", uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear_documents(id,user_id,title,original_filename,content_type,file_size_bytes,processing_status)
 VALUES($1,$2,'Chain','receipt.pdf','application/pdf',10,'processed')`, receipt, owner); err != nil {
		t.Fatal(err)
	}
	upper := strings.ToUpper(receipt)
	deleted, titles, err := loadReceiptDocuments(ctx, db.Pool, owner, []string{receipt, upper, gone, "old-receipt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) != 2 || titles[receipt] != "Chain" || titles[upper] != "Chain" {
		t.Errorf("titles = %v", titles)
	}
	if len(deleted) != 2 || !deleted[gone] || !deleted["old-receipt"] {
		t.Errorf("deleted = %v", deleted)
	}
}
