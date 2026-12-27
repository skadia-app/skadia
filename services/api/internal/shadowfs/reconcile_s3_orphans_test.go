package shadowfs

import (
	"slices"
	"testing"
)

func TestS3OrphanKeys_CompanionOfRegisteredFileIsNotOrphan(t *testing.T) {
	page := []string{
		"u1/activities/a.fit",
		"u1/.meta", "u1/.meta.json",
		"u1/activities/a.fit.meta",
		"u1/photos/p.jpg.meta.json",
		"u1/activity-123.meta",
		"u1/stray.bin",
	}
	lookup := registryLookupKeys(page)
	for _, want := range []string{"u1/activities/a.fit", "u1/photos/p.jpg", "u1/activity-123"} {
		if !slices.Contains(lookup, want) {
			t.Errorf("registryLookupKeys missing main-file key %q: %v", want, lookup)
		}
	}

	known := map[string]struct{}{
		"u1/activities/a.fit": {},
		"u1/":                 {},
		"u1/photos/p.jpg":     {},
	}
	got := s3OrphanKeys(page, known)
	want := []string{"u1/activity-123.meta", "u1/stray.bin"}
	if !slices.Equal(got, want) {
		t.Fatalf("s3OrphanKeys = %v, want %v", got, want)
	}
}

func TestCompanionBase(t *testing.T) {
	tests := []struct {
		key, base string
		ok        bool
	}{
		{"u1/a.fit.meta", "u1/a.fit", true},
		{"u1/p.jpg.meta.json", "u1/p.jpg", true},
		{"u1/a.fit", "", false},
		{"u1/.meta", "u1/", true},
		{"u1/.meta.json", "u1/", true},
		{".meta", "", false},
	}
	for _, tt := range tests {
		base, ok := companionBase(tt.key)
		if base != tt.base || ok != tt.ok {
			t.Errorf("companionBase(%q) = (%q, %v), want (%q, %v)", tt.key, base, ok, tt.base, tt.ok)
		}
	}
}
