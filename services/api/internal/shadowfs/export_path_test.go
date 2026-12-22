package shadowfs

import "testing"

func TestExportAttachmentPath(t *testing.T) {
	const id = "a1111111-1111-4111-8111-111111111111"
	for _, tc := range []struct{ status, filename, want string }{
		{"active", "sample.fit", "files/activity/" + id + "/sample.fit"},
		{"archived", "old/sample.fit", "files/_versions/activity/" + id + "/sample.fit"},
	} {
		got, err := ExportAttachmentPath("A1111111-1111-4111-8111-111111111111", "activity", tc.filename, tc.status)
		if err != nil || got != tc.want {
			t.Fatalf("path = %q, err = %v, want %q", got, err, tc.want)
		}
	}
	for _, tc := range []struct{ id, kind, filename, status string }{
		{"not-an-id", "activity", "sample.fit", "active"},
		{id, "../activity", "sample.fit", "active"},
		{id, "activity", "..", "active"},
		{id, "activity", "sample.fit", "other"},
		{id, "activity", "sample.fit", ""},
	} {
		if got, err := ExportAttachmentPath(tc.id, tc.kind, tc.filename, tc.status); err == nil {
			t.Fatalf("invalid identity produced %q", got)
		}
	}
}
