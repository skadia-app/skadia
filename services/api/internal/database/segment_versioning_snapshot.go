package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type SegmentVersionSnapshot struct {
	SegmentID         string                          `json:"segment_id"`
	Segment           SegmentMetadataSnapshotRow      `json:"segment"`
	Versions          []SegmentVersionSnapshotRow     `json:"versions"`
	EquivalenceGroups []SegmentEquivalenceSnapshotRow `json:"equivalence_groups"`
}

type SegmentMetadataSnapshotRow struct {
	ID                string          `json:"id"`
	CreatedBy         string          `json:"created_by"`
	Name              string          `json:"name"`
	SegmentType       string          `json:"segment_type"`
	CourseKind        string          `json:"course_kind"`
	SportGroup        string          `json:"sport_group"`
	AllowedPredicates json.RawMessage `json:"allowed_predicates,omitempty"`
	Bidirectional     bool            `json:"bidirectional"`
	Visibility        string          `json:"visibility"`
	ElevationKind     string          `json:"elevation_kind"`
	TerrainType       *string         `json:"terrain_type,omitempty"`
	ClimbType         *string         `json:"climb_type,omitempty"`
	SegmentTypeMeta   json.RawMessage `json:"segment_type_meta"`
}

// Use the precision of the public line. The reverse digest is needed only
// to distinguish a new course from a direction change during the transaction.
type segmentLineSummary struct {
	DistanceM     float64 `json:"distance_m"`
	TrackSHA256   string  `json:"track_sha256"`
	reverseSHA256 string
	pointCount    int
}

// Use the precision exposed by the detail response for both requests and snapshots.
func segmentTrackHashSQL(expr string) string {
	return `encode(sha256(convert_to(ST_AsGeoJSON(ST_Force2D(` + expr + `)), 'UTF8')), 'hex')`
}

var segmentLineSummarySQL = `ST_Length(sv.track::geography), ` +
	segmentTrackHashSQL("sv.track") + ", " + segmentTrackHashSQL("ST_Reverse(sv.track)")

func (line segmentLineSummary) sameLine(other segmentLineSummary) bool {
	return line.TrackSHA256 == other.TrackSHA256 || line.TrackSHA256 == other.reverseSHA256
}

type SegmentVersionSnapshotRow struct {
	changeNote              *string
	ID                      string     `json:"id"`
	VersionNumber           int        `json:"version_number"`
	ValidFromAt             *time.Time `json:"valid_from_at,omitempty"`
	ValidUntilAt            *time.Time `json:"valid_until_at,omitempty"`
	ValidityBasis           string     `json:"validity_basis"`
	MatchingContractKey     string     `json:"matching_contract_key"`
	MatchingContractVersion int        `json:"matching_contract_version"`
	segmentLineSummary
	EligibilitySegmentType          string                    `json:"eligibility_segment_type"`
	EligibilitySportGroup           string                    `json:"eligibility_sport_group"`
	EligibilityAllowedPredicates    json.RawMessage           `json:"eligibility_allowed_predicates,omitempty"`
	EligibilityAllowedPredicatesSet bool                      `json:"eligibility_allowed_predicates_set"`
	EligibilityBidirectional        bool                      `json:"eligibility_bidirectional"`
	EligibilityVisibility           string                    `json:"eligibility_visibility"`
	EligibilityElevationKind        string                    `json:"eligibility_elevation_kind"`
	ClimbType                       string                    `json:"climb_type"`
	TerrainType                     string                    `json:"terrain_type"`
	Controls                        []model.CheckpointControl `json:"controls,omitempty"`
}

type SegmentEquivalenceSnapshotRow struct {
	GroupID            string          `json:"group_id"`
	SegmentVersionID   string          `json:"segment_version_id"`
	LeaderboardSurface string          `json:"leaderboard_surface"`
	RetiredAt          *time.Time      `json:"retired_at,omitempty"`
	JoinReason         string          `json:"join_reason"`
	ChangeKey          string          `json:"change_key"`
	PolicyKey          string          `json:"policy_key"`
	PolicyVersion      int             `json:"policy_version"`
	EquivalenceKind    string          `json:"equivalence_kind"`
	Metadata           json.RawMessage `json:"metadata"`
}

func LoadSegmentVersionSnapshotTx(ctx context.Context, tx pgx.Tx, segmentID string) (SegmentVersionSnapshot, error) {
	var snapshot SegmentVersionSnapshot
	snapshot.SegmentID = segmentID

	var allowedPredicates, segmentTypeMeta []byte
	if err := tx.QueryRow(ctx, `
		SELECT id, created_by, name, segment_type, course_kind, sport_group,
		       COALESCE(allowed_predicates, 'null'::jsonb),
		       bidirectional, COALESCE(visibility, 'public'), elevation_kind,
		       terrain_type, climb_type, COALESCE(segment_type_meta, '{}'::jsonb)
		FROM segments
		WHERE id = $1
	`, segmentID).Scan(
		&snapshot.Segment.ID,
		&snapshot.Segment.CreatedBy,
		&snapshot.Segment.Name,
		&snapshot.Segment.SegmentType,
		&snapshot.Segment.CourseKind,
		&snapshot.Segment.SportGroup,
		&allowedPredicates,
		&snapshot.Segment.Bidirectional,
		&snapshot.Segment.Visibility,
		&snapshot.Segment.ElevationKind,
		&snapshot.Segment.TerrainType,
		&snapshot.Segment.ClimbType,
		&segmentTypeMeta,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return snapshot, ErrSegmentNotFound
		}
		return snapshot, fmt.Errorf("load segment snapshot metadata: %w", err)
	}
	snapshot.Segment.AllowedPredicates = cloneRawMessage(allowedPredicates)
	snapshot.Segment.SegmentTypeMeta = cloneRawMessage(segmentTypeMeta)

	rows, err := tx.Query(ctx, `
		SELECT id, version_number, valid_from_at, valid_until_at, validity_basis,
		       matching_contract_key, matching_contract_version, change_note, ST_NPoints(sv.track),
		       `+segmentLineSummarySQL+`,
		       eligibility_segment_type, eligibility_sport_group,
		       COALESCE(eligibility_allowed_predicates, 'null'::jsonb),
		       eligibility_allowed_predicates_set, eligibility_bidirectional,
		       eligibility_visibility, eligibility_elevation_kind,
		       climb_type, terrain_type
		FROM segment_versions sv
		WHERE segment_id = $1
		ORDER BY version_number, id
	`, segmentID)
	if err != nil {
		return snapshot, fmt.Errorf("load segment version snapshot rows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row SegmentVersionSnapshotRow
		var predicates []byte
		if err := rows.Scan(
			&row.ID,
			&row.VersionNumber,
			&row.ValidFromAt,
			&row.ValidUntilAt,
			&row.ValidityBasis,
			&row.MatchingContractKey,
			&row.MatchingContractVersion, &row.changeNote, &row.pointCount,
			&row.DistanceM, &row.TrackSHA256, &row.reverseSHA256,
			&row.EligibilitySegmentType,
			&row.EligibilitySportGroup,
			&predicates,
			&row.EligibilityAllowedPredicatesSet,
			&row.EligibilityBidirectional,
			&row.EligibilityVisibility,
			&row.EligibilityElevationKind,
			&row.ClimbType,
			&row.TerrainType,
		); err != nil {
			return snapshot, fmt.Errorf("scan segment version snapshot row: %w", err)
		}
		row.EligibilityAllowedPredicates = cloneRawMessage(predicates)
		snapshot.Versions = append(snapshot.Versions, row)
	}
	if err := rows.Err(); err != nil {
		return snapshot, fmt.Errorf("segment version snapshot rows: %w", err)
	}
	for i := range snapshot.Versions {
		if snapshot.Versions[i].MatchingContractKey != CheckpointSequenceV1Key {
			continue
		}
		controls, err := getCheckpointControlsTx(ctx, tx, snapshot.Versions[i].ID)
		if err != nil {
			return snapshot, err
		}
		snapshot.Versions[i].Controls = controls
	}

	groupRows, err := tx.Query(ctx, `
		SELECT gv.group_id, gv.segment_version_id, gv.leaderboard_surface,
		       gv.retired_at, gv.join_reason,
		       g.change_key, g.policy_key, g.policy_version, g.equivalence_kind,
		       COALESCE(g.metadata, '{}'::jsonb)
		FROM segment_leaderboard_equivalence_group_versions gv
		JOIN segment_leaderboard_equivalence_groups g ON g.id = gv.group_id
		WHERE g.segment_id = $1
		ORDER BY gv.segment_version_id, gv.leaderboard_surface, gv.retired_at NULLS FIRST, gv.group_id
	`, segmentID)
	if err != nil {
		return snapshot, fmt.Errorf("load segment equivalence snapshot rows: %w", err)
	}
	defer groupRows.Close()
	for groupRows.Next() {
		var row SegmentEquivalenceSnapshotRow
		var metadata []byte
		if err := groupRows.Scan(
			&row.GroupID,
			&row.SegmentVersionID,
			&row.LeaderboardSurface,
			&row.RetiredAt,
			&row.JoinReason,
			&row.ChangeKey,
			&row.PolicyKey,
			&row.PolicyVersion,
			&row.EquivalenceKind,
			&metadata,
		); err != nil {
			return snapshot, fmt.Errorf("scan segment equivalence snapshot row: %w", err)
		}
		row.Metadata = cloneRawMessage(metadata)
		snapshot.EquivalenceGroups = append(snapshot.EquivalenceGroups, row)
	}
	if err := groupRows.Err(); err != nil {
		return snapshot, fmt.Errorf("segment equivalence snapshot rows: %w", err)
	}
	return snapshot, nil
}

func canonicalSnapshotJSON(snapshot SegmentVersionSnapshot) ([]byte, string, error) {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]), nil
}

func cloneRawMessage(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	return json.RawMessage(out)
}
