package dataimport

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// An export writes a stored NaN amount as pgx encodes it. The document must
// arrive without the amount instead of being rejected.
func TestGearDocumentImportClearsAmountThatIsNotANumber(t *testing.T) {
	pool := testDB(t)
	userID, source := createTestUser(t, pool), uuid.NewString()
	document := func(title string, amount any) map[string]any {
		return map[string]any{
			"id": uuid.NewString(), "user_id": source, "doc_type": "receipt", "title": title,
			"original_filename": "receipt.pdf", "content_type": "application/pdf", "file_size_bytes": 1,
			"document_amount": amount, "document_currency": "EUR",
		}
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{"gear_documents": {
			"id", "user_id", "doc_type", "title", "original_filename", "content_type", "file_size_bytes",
			"document_amount", "document_currency",
		}},
		extraFiles: map[string][]byte{"data/gear_documents.json": mustMarshalJSON(t, []map[string]any{
			document("not a number", pgtype.Numeric{NaN: true, Valid: true}),
			document("priced", 12.5),
		})},
	})
	result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil || result.EntitiesFailed != 0 {
		t.Fatalf("import %+v: %v", result, err)
	}
	if !slices.ContainsFunc(result.Warnings, func(w string) bool { return strings.Contains(w, "amount that is not a number") }) {
		t.Errorf("no warning about the removed amount: %v", result.Warnings)
	}
	for title, want := range map[string]string{"not a number": "", "priced": "12.50"} {
		var got string
		if err := pool.QueryRow(t.Context(), `SELECT coalesce(document_amount::text,'') FROM gear_documents WHERE user_id=$1 AND title=$2`,
			userID, title).Scan(&got); err != nil || got != want {
			t.Errorf("%s: amount %q, want %q: %v", title, got, want, err)
		}
	}
}
