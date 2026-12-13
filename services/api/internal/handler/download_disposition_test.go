package handler

import "testing"

func TestAttachmentDisposition(t *testing.T) {
	for _, tc := range downloadNameCases {
		t.Run(tc.name, func(t *testing.T) {
			assertAttachmentName(t, attachmentDisposition(tc.stored+".gpx"), tc.wantBase+".gpx")
		})
	}
	if got := attachmentDisposition("activity-2026-01-02.fit"); got != "attachment; filename=activity-2026-01-02.fit" {
		t.Errorf("generated name header = %q", got)
	}
}
