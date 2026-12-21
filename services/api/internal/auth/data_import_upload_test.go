package auth

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
)

func TestImportManifestNormalizesPartsWithoutChangingOrder(t *testing.T) {
	checksum := strings.Repeat("A", 64)
	manifest := dataimport.Manifest{FormatVersion: 1, Multipart: true, Parts: []dataimport.ManifestPart{
		{Name: " files-0002.zip ", Role: "files", SHA256: checksum, SizeBytes: 12},
		{Name: "files-0001.zip", Role: "files", SHA256: checksum, SizeBytes: 4 << 30},
	}}
	parts, total, err := validateMultipartImportManifest(&manifest, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []importUploadPartMetadata{
		{Name: "metadata.zip", Role: "metadata", LegacyChecksumMissing: true},
		{Name: "files-0002.zip", Role: "files", SHA256: strings.ToLower(checksum), SizeBytes: 12},
		{Name: "files-0001.zip", Role: "files", SHA256: strings.ToLower(checksum), SizeBytes: 4 << 30},
	}
	if !reflect.DeepEqual(parts, want) || total != 12+(4<<30) {
		t.Fatalf("parts = %#v, total = %d; want %#v, %d", parts, total, want, int64(12+(4<<30)))
	}
	if manifest.Parts[0].Name != " files-0002.zip " || manifest.Parts[0].SHA256 != checksum {
		t.Fatal("validation changed the input manifest")
	}
}

func TestImportManifestValidationErrors(t *testing.T) {
	part := dataimport.ManifestPart{Name: "metadata.zip", Role: "metadata", SHA256: strings.Repeat("a", 64), SizeBytes: 12}
	cases := []struct {
		name string
		edit func(*dataimport.Manifest)
		cfg  *config.Config
		want string
	}{
		{"version", func(m *dataimport.Manifest) { m.FormatVersion = 2 }, nil, "unsupported_format_version"},
		{"multipart required", func(m *dataimport.Manifest) { m.Multipart = false }, nil, "multipart_required"},
		{"duplicate normalized name", func(m *dataimport.Manifest) {
			other := part
			other.Name = " metadata.zip "
			m.Parts = append(m.Parts, other)
		}, nil, "duplicate_part"},
		{"invalid name", func(m *dataimport.Manifest) { m.Parts[0].Name = "metadata.txt" }, nil, "invalid_part_name"},
		{"negative size", func(m *dataimport.Manifest) { m.Parts[0].SizeBytes = -1 }, nil, "invalid_part_size"},
		{"oversized", func(m *dataimport.Manifest) { m.Parts[0].SizeBytes = (4 << 30) + 1 }, nil, "part_too_large"},
		{"checksum required", func(m *dataimport.Manifest) { m.Parts[0].SHA256 = " " }, nil, "checksum_required"},
		{"implicit metadata counts toward limit", func(m *dataimport.Manifest) { m.Parts[0].Name = "files-0001.zip" }, &config.Config{GDPRMultipartMaxParts: 1}, "too_many_parts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest := dataimport.Manifest{FormatVersion: 1, Multipart: true, Parts: []dataimport.ManifestPart{part}}
			tc.edit(&manifest)
			_, _, err := validateMultipartImportManifest(&manifest, tc.cfg)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %s", err, tc.want)
			}
		})
	}
}

func TestImportPartReceivingLeaseBoundary(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	atBoundary := now.Add(-30 * time.Minute)
	beforeBoundary := atBoundary.Add(-time.Nanosecond)
	future := now.Add(time.Minute)
	cases := []struct {
		name string
		part importUploadPartMetadata
		want bool
	}{
		{"not receiving", importUploadPartMetadata{ReceivingStartedAt: &beforeBoundary}, false},
		{"legacy receiving flag", importUploadPartMetadata{Receiving: true}, true},
		{"exactly thirty minutes", importUploadPartMetadata{Receiving: true, ReceivingStartedAt: &atBoundary}, false},
		{"older than thirty minutes", importUploadPartMetadata{Receiving: true, ReceivingStartedAt: &beforeBoundary}, true},
		{"future timestamp", importUploadPartMetadata{Receiving: true, ReceivingStartedAt: &future}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isImportPartReceivingLeaseStale(tc.part, now); got != tc.want {
				t.Fatalf("stale = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestImportUploadMetadataMergePreservesOtherFields(t *testing.T) {
	expiresAt := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	upload := importUploadMetadata{State: "uploading", ExpiresAt: expiresAt, ExpectedBytes: 42, Parts: []importUploadPartMetadata{{Name: "metadata.zip", Role: "metadata"}}}
	existing := []byte(`{"artifact":{"keep":true},"import_progress":{"phase":2},"extra":[1,"value"]}`)
	for _, artifact := range []*gdprartifacts.Artifact{nil, {Version: 1, Format: gdprartifacts.ArtifactFormatMultipart, ExpiresAt: expiresAt}} {
		merged, err := mergeImportUploadMetadata(existing, upload, artifact)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			ImportUpload importUploadMetadata `json:"import_upload"`
		}
		if err := json.Unmarshal(merged, &envelope); err != nil || !reflect.DeepEqual(envelope.ImportUpload, upload) {
			t.Fatalf("upload round trip = %#v, error = %v", envelope.ImportUpload, err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(merged, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["import_progress"]) != `{"phase":2}` || string(fields["extra"]) != `[1,"value"]` {
			t.Fatalf("unrelated fields changed: %s", merged)
		}
		if artifact == nil {
			if string(fields["artifact"]) != `{"keep":true}` {
				t.Fatalf("existing artifact changed: %s", merged)
			}
		} else {
			var got gdprartifacts.Artifact
			if err := json.Unmarshal(fields["artifact"], &got); err != nil || !reflect.DeepEqual(got, *artifact) {
				t.Fatalf("artifact = %#v, error = %v", got, err)
			}
		}
	}
	if _, err := mergeImportUploadMetadata([]byte(`{"broken"`), upload, nil); err == nil {
		t.Fatal("invalid existing metadata was accepted")
	}
}

func TestImportUploadArtifactPreservesObjectOrderAndSummary(t *testing.T) {
	expiresAt := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	manifest := gdprartifacts.ObjectRef{Name: "manifest.json", Role: gdprartifacts.RoleManifest, SizeBytes: 10}
	metadata := gdprartifacts.ObjectRef{Name: "metadata.zip", Role: gdprartifacts.RoleMetadataZIP, SizeBytes: 20}
	files := gdprartifacts.ObjectRef{Name: "files-0001.zip", Role: gdprartifacts.RoleFilesZIP, SizeBytes: 30}
	upload := importUploadMetadata{ExpiresAt: expiresAt, ReceivedBytes: 50, Manifest: &manifest, Parts: []importUploadPartMetadata{
		{Name: "metadata.zip", Artifact: &metadata},
		{Name: "files-0002.zip"},
		{Name: "files-0001.zip", Artifact: &files},
	}}
	got := artifactFromImportUpload(upload)
	want := gdprartifacts.Artifact{Version: 1, Format: gdprartifacts.ArtifactFormatMultipart, ExpiresAt: expiresAt,
		Objects: []gdprartifacts.ObjectRef{manifest, metadata, files}, Multipart: &gdprartifacts.MultipartSummary{PartCount: 3, TotalSizeBytes: 50}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("artifact = %#v, want %#v", got, want)
	}
}

func TestSingleImportUploadMetadataIncludesCommittedObject(t *testing.T) {
	ref := gdprartifacts.ObjectRef{Backend: "s3", Bucket: "test-imports", Key: "import.zip", Name: "import.zip", Role: gdprartifacts.RoleSingleZIP, SHA256: strings.Repeat("a", 64), SizeBytes: 42, ContentType: "application/zip"}
	artifact := gdprartifacts.Artifact{Version: 1, Format: gdprartifacts.ArtifactFormatSingleZIP, ExpiresAt: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC), Objects: []gdprartifacts.ObjectRef{ref}}
	before := time.Now().UTC()
	raw, err := buildImportUploadMetadata(artifact, ref)
	after := time.Now().UTC()
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Artifact gdprartifacts.Artifact `json:"artifact"`
		Upload   struct {
			State      string    `json:"state"`
			SizeBytes  int64     `json:"size_bytes"`
			SHA256     string    `json:"sha256"`
			ReceivedAt time.Time `json:"received_at"`
		} `json:"import_upload"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Artifact, artifact) || got.Upload.State != "committed" || got.Upload.SizeBytes != ref.SizeBytes || got.Upload.SHA256 != ref.SHA256 {
		t.Fatalf("metadata = %#v", got)
	}
	if got.Upload.ReceivedAt.Before(before) || got.Upload.ReceivedAt.After(after) {
		t.Fatalf("received_at = %v, want between %v and %v", got.Upload.ReceivedAt, before, after)
	}
}
