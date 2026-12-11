package offlinemap

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// SchemaMajor is the major version of the tile schema the frontend style
// renders. It mirrors "tilesSchemaMajor" of frontend/basemap-assets.manifest.json
// (a test compares both). A build whose metadata carries another major is
// never used.
const SchemaMajor = 4

var (
	// ErrSchemaMismatch is returned for an archive whose schema major differs
	// from SchemaMajor. The error is a *SchemaMismatchError.
	ErrSchemaMismatch = errors.New("offlinemap: tile schema major not supported")
	// ErrNoSchemaVersion is returned for metadata without a readable
	// "version" field.
	ErrNoSchemaVersion = errors.New("offlinemap: archive metadata has no schema version")
)

// SchemaVersion is the tile schema version an archive's metadata declares in
// its "version" field ("<major>.<minor>.<patch>").
type SchemaVersion struct {
	Raw   string // the field as written, e.g. "4.15.2"
	Major int
}

// SchemaMismatchError reports an archive of an unsupported schema major.
type SchemaMismatchError struct {
	Version   SchemaVersion
	Supported int // SchemaMajor
}

func (e *SchemaMismatchError) Error() string {
	return fmt.Sprintf("offlinemap: archive schema %q (major %d) is not the supported major %d", e.Version.Raw, e.Version.Major, e.Supported)
}

// Is makes errors.Is(err, ErrSchemaMismatch) hold.
func (e *SchemaMismatchError) Is(target error) bool { return target == ErrSchemaMismatch }

// ParseSchemaVersion reads the schema version from decoded metadata JSON.
// Only the major is interpreted: minor versions may differ between cells.
func ParseSchemaVersion(metadataJSON []byte) (SchemaVersion, error) {
	var m struct {
		Version json.RawMessage `json:"version"`
	}
	if err := json.Unmarshal(metadataJSON, &m); err != nil {
		return SchemaVersion{}, fmt.Errorf("%w: %w", ErrNoSchemaVersion, err)
	}
	var raw string
	if len(m.Version) == 0 || json.Unmarshal(m.Version, &raw) != nil {
		return SchemaVersion{}, ErrNoSchemaVersion
	}
	majorText, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(raw), "v"), ".")
	major, err := strconv.Atoi(majorText)
	if err != nil || major < 0 || majorText != strconv.Itoa(major) {
		return SchemaVersion{}, fmt.Errorf("%w: %q", ErrNoSchemaVersion, raw)
	}
	return SchemaVersion{Raw: raw, Major: major}, nil
}

// CheckSchema returns a *SchemaMismatchError when v's major is not
// SchemaMajor.
func CheckSchema(v SchemaVersion) error {
	if v.Major != SchemaMajor {
		return &SchemaMismatchError{Version: v, Supported: SchemaMajor}
	}
	return nil
}
