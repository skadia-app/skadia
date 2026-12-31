package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

var (
	errImportUploadExpired      = errors.New("upload_expired")
	errImportPartAlreadyHandled = errors.New("part_already_received")
	errImportPartInProgress     = errors.New("part_upload_in_progress")
)

const importPartReceivingLeaseTTL = 30 * time.Minute

type importUploadPartMetadata struct {
	Name                  string                   `json:"name"`
	Role                  string                   `json:"role"`
	SHA256                string                   `json:"sha256,omitempty"`
	SizeBytes             int64                    `json:"size_bytes"`
	Received              bool                     `json:"received"`
	Receiving             bool                     `json:"receiving,omitempty"`
	ReceivingID           string                   `json:"receiving_id,omitempty"` // of the request that sends the part
	ReceivingStartedAt    *time.Time               `json:"receiving_started_at,omitempty"`
	LegacyChecksumMissing bool                     `json:"legacy_checksum_missing,omitempty"`
	Artifact              *gdprartifacts.ObjectRef `json:"artifact,omitempty"`
}

type importUploadMetadata struct {
	State              string                     `json:"state"`
	ExpiresAt          time.Time                  `json:"expires_at"`
	ExpectedBytes      int64                      `json:"expected_bytes"`
	ReceivedBytes      int64                      `json:"received_bytes"`
	Manifest           *gdprartifacts.ObjectRef   `json:"manifest,omitempty"`
	Parts              []importUploadPartMetadata `json:"parts"`
	LastPartReceivedAt *time.Time                 `json:"last_part_received_at,omitempty"`
}

func buildImportUploadMetadata(artifact gdprartifacts.Artifact, ref gdprartifacts.ObjectRef) ([]byte, error) {
	raw, err := gdprartifacts.MergeArtifactJSON(nil, artifact)
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	obj["import_upload"] = map[string]any{
		"state":       "committed",
		"size_bytes":  ref.SizeBytes,
		"sha256":      ref.SHA256,
		"received_at": time.Now().UTC(),
	}
	return json.Marshal(obj)
}

func (h *Handler) gdprImportStagingQuotaBytes() int64 {
	if h == nil || h.Config == nil {
		return 0
	}
	return h.Config.GDPRImportStagingQuotaBytes
}

func isImportPartReceivingLeaseStale(part importUploadPartMetadata, now time.Time) bool {
	if !part.Receiving {
		return false
	}
	if part.ReceivingStartedAt == nil {
		return true
	}
	return now.Sub(part.ReceivingStartedAt.UTC()) > importPartReceivingLeaseTTL
}

func mergeImportUploadMetadata(existing []byte, upload importUploadMetadata, artifact *gdprartifacts.Artifact) ([]byte, error) {
	obj := make(map[string]json.RawMessage)
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &obj); err != nil {
			return nil, err
		}
	}
	uploadRaw, err := json.Marshal(upload)
	if err != nil {
		return nil, err
	}
	obj["import_upload"] = uploadRaw
	if artifact != nil {
		artifactRaw, err := json.Marshal(artifact)
		if err != nil {
			return nil, err
		}
		obj["artifact"] = artifactRaw
	}
	updated, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func artifactFromImportUpload(upload importUploadMetadata) gdprartifacts.Artifact {
	objects := make([]gdprartifacts.ObjectRef, 0, len(upload.Parts))
	if upload.Manifest != nil {
		objects = append(objects, *upload.Manifest)
	}
	for _, part := range upload.Parts {
		if part.Artifact != nil {
			objects = append(objects, *part.Artifact)
		}
	}
	return gdprartifacts.Artifact{
		Version:   1,
		Format:    gdprartifacts.ArtifactFormatMultipart,
		ExpiresAt: upload.ExpiresAt,
		Objects:   objects,
		Multipart: &gdprartifacts.MultipartSummary{PartCount: len(objects), TotalSizeBytes: upload.ReceivedBytes},
	}
}

// writeImportUploadEnded answers an upload that stalled or that lost its job or
// its part, in the form of the account import. It reports whether err is one.
func writeImportUploadEnded(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, httputil.ErrUploadStalled):
		httputil.WriteJSONNoCache(w, httputil.UploadStalledStatus, map[string]string{"error": httputil.UploadStalledCode})
	case errors.Is(err, errImportUploadExpired):
		httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "upload_expired"})
	default:
		return false
	}
	return true
}
