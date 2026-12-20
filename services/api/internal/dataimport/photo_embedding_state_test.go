package dataimport

import (
	"testing"

	"github.com/google/uuid"
)

func TestPreparePhotoRowDropsPreviousRuntimeFailure(t *testing.T) {
	sourceUser, targetUser := uuid.NewString(), uuid.NewString()
	photo, file := uuid.NewString(), uuid.NewString()
	mapping := NewIDMap(sourceUser, targetUser)
	mappedFile := mapping.Get(file)
	row := map[string]any{
		"id": photo, "user_id": sourceUser, "file_id": file,
		"clip_embedding_error": "embedding_failed", "clip_embedding_error_file_id": file,
		"clip_embedding_error_file_updated_at": "2026-01-01T00:00:00.123456Z",
	}
	got := (&Engine{}).prepareRow(findSpecByName("activity_photos"), row, mapping, targetUser, nil, &[]deferredFK{}, nil)
	if got["clip_embedding_error"] != nil || got["clip_embedding_error_file_id"] != nil || got["clip_embedding_error_file_updated_at"] != nil {
		t.Fatal("restored photo retained the previous server's terminal failure")
	}
	if got["file_id"] != mappedFile || got["user_id"] != targetUser {
		t.Fatal("photo source or account remapping changed")
	}
	if row["clip_embedding_error"] != "embedding_failed" {
		t.Fatal("prepareRow modified the supplied archive row")
	}
}
