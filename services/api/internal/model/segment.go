package model

import (
	"cmp"
	"encoding/json"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type Segment struct {
	CourseEditable            *bool             `json:"course_editable,omitempty"`
	CourseLockedReason        string            `json:"course_locked_reason,omitempty"`
	State                     string            `json:"state,omitempty"`
	VersionsReadOnly          bool              `json:"versions_read_only,omitempty"`
	CurrentVersionValidFromAt *time.Time        `json:"current_version_valid_from_at,omitempty"`
	ID                        string            `json:"id" db:"id"`
	CreatedBy                 string            `json:"created_by" db:"created_by"`
	Name                      string            `json:"name" db:"name"`
	Description               *string           `json:"description,omitempty" db:"description"`
	SportGroup                string            `json:"sport_group" db:"sport_group"`
	AllowedPredicates         []sport.Predicate `json:"allowed_predicates" db:"allowed_predicates"`
	SegmentType               string            `json:"segment_type" db:"segment_type"`
	SegmentTypeMeta           json.RawMessage   `json:"segment_type_meta" db:"segment_type_meta"`
	SourceActivityID          *string           `json:"source_activity_id,omitempty" db:"source_activity_id"`
	OsmLiftID                 *int64            `json:"osm_lift_id,omitempty" db:"osm_lift_id"`
	DistanceM                 *float64          `json:"distance_m,omitempty" db:"distance_m"`
	ElevationGainM            *float64          `json:"elevation_gain_m,omitempty" db:"elevation_gain_m"`
	EffortCount               int               `json:"effort_count" db:"effort_count"`
	AthleteCount              int               `json:"athlete_count" db:"athlete_count"`
	RiddenCount               int               `json:"ridden_count" db:"ridden_count"`
	IsFavorite                bool              `json:"is_favorite" db:"is_favorite"`
	Visibility                string            `json:"visibility" db:"visibility"`
	AccessScopeID             *string           `json:"access_scope_id,omitempty" db:"access_scope_id"`
	// ZoneHiddenAt is set for the owner only, while the segment is private
	// because it lies in one of the owner's privacy zones.
	ZoneHiddenAt         *time.Time                    `json:"zone_hidden_at,omitempty" db:"zone_hidden_at"`
	EffectivePermissions []string                      `json:"effective_permissions,omitempty" db:"effective_permissions"`
	RouteHash            *string                       `json:"route_hash,omitempty" db:"route_hash"`
	CreatedAt            time.Time                     `json:"created_at" db:"created_at"`
	TerrainType          *string                       `json:"terrain_type,omitempty" db:"terrain_type"`
	ClimbType            *string                       `json:"climb_type,omitempty" db:"climb_type"`
	ElevationKind        string                        `json:"elevation_kind" db:"elevation_kind"`
	Bidirectional        bool                          `json:"bidirectional" db:"bidirectional"`
	CourseKind           string                        `json:"course_kind" db:"course_kind"`
	ControlSummary       *CheckpointControlSummary     `json:"control_summary,omitempty" db:"control_summary"`
	ControlMapFeatures   []CheckpointControlMapFeature `json:"control_map_features,omitempty" db:"control_map_features"`
	Controls             []CheckpointControl           `json:"controls,omitempty"`
	OverlaySummary       *TargetOverlaySummary         `json:"overlay_summary,omitempty"`
	// Joined field: latest version track as GeoJSON
	TrackGeoJSON *string `json:"track_geojson,omitempty" db:"track_geojson"`
}

// DefaultSegmentVisibility applies to new segments and checkpoint courses
// without a chosen visibility.
const DefaultSegmentVisibility = "private"

// SegmentVisibilityOrDefault returns the chosen visibility of a new segment.
func SegmentVisibilityOrDefault(visibility string) string {
	return cmp.Or(strings.TrimSpace(visibility), DefaultSegmentVisibility)
}

// SegmentRef names a segment in answers about something else.
type SegmentRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type SegmentCreate struct {
	Name              string              `json:"name"`
	SportGroup        string              `json:"sport_group"`
	SegmentType       string              `json:"segment_type"`
	SegmentTypeMeta   json.RawMessage     `json:"segment_type_meta,omitempty"`
	GeoJSONTrack      string              `json:"geojson_track"`
	SourceActivityID  *string             `json:"source_activity_id,omitempty"`
	Description       *string             `json:"description,omitempty"`
	TerrainType       string              `json:"terrain_type"`
	ClimbType         string              `json:"climb_type"`
	ElevationKind     *string             `json:"elevation_kind,omitempty"`
	Visibility        string              `json:"visibility,omitempty"`         // "public" | "private" | "shared"; empty = DefaultSegmentVisibility
	AccessScopeID     *string             `json:"access_scope_id,omitempty"`    // required for shared, forbidden for public/private
	AllowedPredicates []sport.Predicate   `json:"allowed_predicates,omitempty"` // nil = legacy match-all inside stored sport_group; [] = none; entries = tuple predicates
	Bidirectional     *bool               `json:"bidirectional,omitempty"`      // nil = use sport-group default
	CourseKind        string              `json:"course_kind,omitempty"`
	Controls          []CheckpointControl `json:"controls,omitempty"`
	// PrivacyZoneConfirmed answers the 409 "Privacy Confirmation Required" that
	// creating a public or shared segment can return. It holds for this request.
	PrivacyZoneConfirmed bool `json:"privacy_zone_confirmed,omitempty"`
	// SourceActivityPublishConfirmed is the earlier name of PrivacyZoneConfirmed.
	SourceActivityPublishConfirmed bool `json:"source_activity_publish_confirmed,omitempty"`
	// RouteHash identifies an imported segment. Clients cannot set it.
	RouteHash *string `json:"-"`
}

type SegmentUpdate struct {
	Name              *string          `json:"name,omitempty"`
	Description       *string          `json:"description,omitempty"`
	SegmentType       *string          `json:"segment_type,omitempty"` // nil = unchanged
	SegmentTypeMeta   *json.RawMessage `json:"segment_type_meta,omitempty"`
	TerrainType       *string          `json:"terrain_type,omitempty"`
	ClimbType         *string          `json:"climb_type,omitempty"`
	ElevationKind     *string          `json:"elevation_kind,omitempty"`
	Visibility        *string          `json:"visibility,omitempty"`         // "public" | "private" | "shared"
	AccessScopeID     *string          `json:"access_scope_id,omitempty"`    // required for shared, forbidden for public/private
	AllowedPredicates json.RawMessage  `json:"allowed_predicates,omitempty"` // absent = unchanged; null = all sports, unless there was no list before: then the stored sport_group stays; [] = no sports; entries = tuple predicates
	Bidirectional     *bool            `json:"bidirectional,omitempty"`      // nil = unchanged

	// State is the edit state digest returned by GET /segments/{id} or
	// GET /segments/{id}/versions. Required whenever rules, way details, the elevation profile,
	// visibility/access scope change or version_change is sent.
	State string `json:"state,omitempty"`

	// PrivacyZoneConfirmed answers the 409 "Privacy Confirmation Required" that
	// sharing a segment with more people can return. It holds for this request.
	PrivacyZoneConfirmed bool `json:"privacy_zone_confirmed,omitempty"`

	// VersionChange answers the 409 "segment_change_kind_required".
	VersionChange *SegmentVersionChange `json:"version_change,omitempty"`
	// NewVersion is the former field for a new version. Requests with it are
	// refused, because ignoring it would change the version of today instead.
	NewVersion json.RawMessage `json:"new_version,omitempty"`
}

// Kinds of a SegmentVersionChange.
const (
	// SegmentVersionChangeCorrection says that the stored values were wrong. The
	// version of today gets the new ones.
	SegmentVersionChangeCorrection = "correction"
	// SegmentVersionChangeChangedSince says that the new values apply from the
	// given local calendar day on, in a version of their own.
	SegmentVersionChangeChangedSince = "changed_since"
)

type SegmentVersionChange struct {
	Kind         string  `json:"kind"`
	ValidFromDay string  `json:"valid_from_day,omitempty"`
	TimeZone     string  `json:"time_zone,omitempty"`
	Comparable   *bool   `json:"comparable,omitempty"`
	Note         *string `json:"note,omitempty"`
}

// SegmentCourseUpdate replaces the whole line in the current or a new period.
type SegmentCourseUpdate struct {
	State                string                `json:"state"`
	GeoJSONTrack         string                `json:"geojson_track"`
	VersionChange        *SegmentVersionChange `json:"version_change,omitempty"`
	PrivacyZoneConfirmed bool                  `json:"privacy_zone_confirmed,omitempty"`
}

// SegmentVersionUpdate changes the start day and/or note of one segment version.
type SegmentVersionUpdate struct {
	State                string           `json:"state"`
	ValidFromDay         Optional[string] `json:"valid_from_day"`
	TimeZone             Optional[string] `json:"time_zone"`
	Note                 Optional[string] `json:"note"`
	PrivacyZoneConfirmed bool             `json:"privacy_zone_confirmed,omitempty"`
}

// SegmentVersionRemovalRequest carries the edit state for removing the newest
// version of a segment.
type SegmentVersionRemovalRequest struct {
	PrivacyZoneConfirmed bool   `json:"privacy_zone_confirmed,omitempty"`
	State                string `json:"state"`
}

// SegmentVersionRemoval describes whether the newest version can be removed
// and what settings change on the segment when it is, or why removal is blocked.
type SegmentVersionRemoval struct {
	Changed       []SegmentFieldChange
	BlockedReason string
}

func (r SegmentVersionRemoval) MarshalJSON() ([]byte, error) {
	if r.BlockedReason != "" {
		return json.Marshal(struct {
			BlockedReason string `json:"blocked_reason"`
		}{BlockedReason: r.BlockedReason})
	}
	changed := r.Changed
	if changed == nil {
		changed = []SegmentFieldChange{}
	}
	return json.Marshal(struct {
		Changed []SegmentFieldChange `json:"changed"`
	}{Changed: changed})
}

func (r *SegmentVersionRemoval) UnmarshalJSON(data []byte) error {
	var wire struct {
		Changed       []SegmentFieldChange `json:"changed"`
		BlockedReason string               `json:"blocked_reason"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	r.Changed = wire.Changed
	r.BlockedReason = wire.BlockedReason
	return nil
}

// What a SegmentFieldChange is about.
const (
	SegmentChangeConcernsWay   = "way"
	SegmentChangeConcernsRules = "rules"
)

// SegmentFieldChange is one setting that an update changes. An empty detail is
// null, and so are allowed_predicates without a restriction.
type SegmentFieldChange struct {
	Field    string `json:"field"`
	Concerns string `json:"concerns"`
	Old      any    `json:"old"`
	New      any    `json:"new"`
}

// UpdatedSegment is a segment after a change. RecalculationRunID is set when
// the change also evaluates activities again.
type UpdatedSegment struct {
	Segment
	RecalculationRunID *string `json:"recalculation_run_id,omitempty"`
}

type SegmentVersion struct {
	ID            string     `json:"id" db:"id"`
	SegmentID     string     `json:"segment_id" db:"segment_id"`
	VersionNumber int        `json:"version_number" db:"version_number"`
	TrackGeoJSON  string     `json:"track_geojson" db:"track_geojson"`
	ValidFrom     string     `json:"valid_from" db:"valid_from"`
	ValidFromAt   *time.Time `json:"valid_from_at,omitempty" db:"valid_from_at"`
	ValidUntilAt  *time.Time `json:"valid_until_at,omitempty" db:"valid_until_at"`
	ValidityBasis string     `json:"validity_basis,omitempty" db:"validity_basis"`
	ChangeNote    *string    `json:"change_note,omitempty" db:"change_note"`
	CreatedBy     *string    `json:"created_by,omitempty" db:"created_by"`
	CreatedAt     time.Time  `json:"created_at" db:"created_at"`
}

type SegmentVersionRevision struct {
	ID                    string          `json:"id"`
	SegmentID             string          `json:"segment_id"`
	Operation             string          `json:"operation"`
	Reason                *string         `json:"reason,omitempty"`
	SnapshotSchemaKey     string          `json:"snapshot_schema_key"`
	SnapshotSchemaVersion int             `json:"snapshot_schema_version"`
	AffectedFromAt        *time.Time      `json:"affected_from_at,omitempty"`
	AffectedUntilAt       *time.Time      `json:"affected_until_at,omitempty"`
	RecalculationRunID    *string         `json:"recalculation_run_id,omitempty"`
	RollbackOfRevisionID  *string         `json:"rollback_of_revision_id,omitempty"`
	BeforeSnapshot        json.RawMessage `json:"before_snapshot"`
	AfterSnapshot         json.RawMessage `json:"after_snapshot"`
	BeforeSnapshotSHA256  string          `json:"before_snapshot_sha256"`
	AfterSnapshotSHA256   string          `json:"after_snapshot_sha256"`
	CreatedAt             time.Time       `json:"created_at"`
}

type SegmentEffort struct {
	ID               string    `json:"id"`
	SegmentID        string    `json:"segment_id"`
	SegmentVersionID string    `json:"segment_version_id"`
	VersionNumber    int       `json:"version_number,omitempty"`
	ActivityID       string    `json:"activity_id"`
	UserID           string    `json:"user_id"`
	StartedAt        time.Time `json:"started_at"`
	ElapsedTimeS     int       `json:"elapsed_time_s"`
	// IsReverse is relative to the segment's reference version on read endpoints
	// (leaderboard, activity efforts, PRs, global top), and relative to
	// SegmentVersionID on effort history reads.
	IsReverse                      bool       `json:"is_reverse"`
	SportType                      string     `json:"sport_type"`
	SubType                        string     `json:"sub_type"`
	IsIndoor                       bool       `json:"is_indoor"`
	IsVirtual                      bool       `json:"is_virtual"`
	IsElectric                     bool       `json:"is_electric"`
	GearID                         *string    `json:"gear_id,omitempty"`
	AvgPowerW                      *float64   `json:"avg_power_w,omitempty"`
	AvgHeartRate                   *float64   `json:"avg_heart_rate,omitempty"`
	AvgSpeedMs                     *float64   `json:"avg_speed_ms,omitempty"`
	DistanceM                      *float64   `json:"distance_m,omitempty"`
	ElevationGainM                 *float64   `json:"elevation_gain_m,omitempty"`
	MatchingContractKey            string     `json:"matching_contract_key,omitempty"`
	MatchingContractVersion        int        `json:"matching_contract_version,omitempty"`
	MatchSourceType                string     `json:"match_source_type,omitempty"`
	MatchSourceID                  string     `json:"match_source_id,omitempty"`
	MatchIdentityKey               string     `json:"match_identity_key,omitempty"`
	OccurrenceIndex                int        `json:"occurrence_index,omitempty"`
	OccurrenceHash                 *string    `json:"occurrence_hash,omitempty"`
	SupersededByEffortID           *string    `json:"superseded_by_effort_id,omitempty"`
	SupersededAt                   *time.Time `json:"superseded_at,omitempty"`
	SupersededReason               *string    `json:"superseded_reason,omitempty"`
	SupersededByRecalculationRunID *string    `json:"superseded_by_recalculation_run_id,omitempty"`
	CreatedByRecalculationRunID    *string    `json:"created_by_recalculation_run_id,omitempty"`
	LeaderboardEquivalenceGroupID  string     `json:"leaderboard_equivalence_group_id,omitempty"`

	LeaderboardSportType           string    `json:"leaderboard_sport_type,omitempty"`
	LeaderboardSubType             string    `json:"leaderboard_sub_type,omitempty"`
	LeaderboardEquipmentClass      string    `json:"leaderboard_equipment_class,omitempty"`
	LeaderboardAssistClass         string    `json:"leaderboard_assist_class,omitempty"`
	LeaderboardIndoorPolicyState   string    `json:"leaderboard_indoor_policy_state,omitempty"`
	LeaderboardVirtualPolicyState  string    `json:"leaderboard_virtual_policy_state,omitempty"`
	LeaderboardElectricPolicyState string    `json:"leaderboard_electric_policy_state,omitempty"`
	LeaderboardDirection           string    `json:"leaderboard_direction,omitempty"`
	LeaderboardVersionPolicyKey    string    `json:"leaderboard_version_policy_key,omitempty"`
	LeaderboardContractKey         string    `json:"leaderboard_contract_key,omitempty"`
	LeaderboardContractVersion     int       `json:"leaderboard_contract_version,omitempty"`
	ActivityTraitBucketKey         string    `json:"activity_trait_bucket_key,omitempty"`
	EligibilityPolicyKey           string    `json:"eligibility_policy_key,omitempty"`
	EligibilityPolicyVersion       int       `json:"eligibility_policy_version,omitempty"`
	EligibilitySourceHash          string    `json:"eligibility_source_hash,omitempty"`
	RankOverall                    *int      `json:"rank_overall,omitempty"`
	IsPersonalBest                 bool      `json:"is_personal_best"`
	PersonalRank                   *int      `json:"personal_rank,omitempty"`
	IsSegmentRecord                bool      `json:"is_segment_record"`
	InLeaderboard                  bool      `json:"in_leaderboard"`
	CreatedAt                      time.Time `json:"created_at"`
	// ParticipantCount is the number of people in the ranking, on leaderboards and
	// in the list of top places. LocalDate and BestTimeS are set on leaderboards
	// only: the day the activity began, where it began, and the time on the first
	// place.
	ParticipantCount *int   `json:"participant_count,omitempty"`
	LocalDate        string `json:"local_date,omitempty"`
	BestTimeS        *int   `json:"best_time_s,omitempty"`
	// OwnBestTimeS is the rider's fastest time in the ranking the effort counts
	// in, private ones included. It is set for the efforts of an activity and in
	// the lists of best times, and missing for an effort that counts in no ranking.
	OwnBestTimeS *int `json:"own_best_time_s,omitempty"`
	// Course says which course of the segment the ranking of the effort belongs
	// to. It is missing for an effort without a ranking or on a hidden segment.
	Course *SegmentEffortCourse `json:"course,omitempty"`
	// SegmentHidden marks an effort of an activity on a segment its rider no
	// longer sees. Only name, time, direction and the ranks among the rider's own
	// efforts are given then.
	SegmentHidden bool `json:"segment_hidden,omitempty"`
	// Joined fields
	SegmentName     *string                   `json:"segment_name,omitempty"`
	DisplayName     *string                   `json:"display_name,omitempty"`
	GearName        *string                   `json:"gear_name,omitempty"`
	SegmentType     string                    `json:"segment_type,omitempty"`
	SegmentTypeMeta *json.RawMessage          `json:"segment_type_meta,omitempty"`
	CourseKind      string                    `json:"course_kind,omitempty"`
	ControlSummary  *CheckpointControlSummary `json:"control_summary,omitempty"`
}

// SegmentEffortCourse places a ranking among the courses a segment has had.
// Current is set if its times compare with the course of today. Otherwise
// Periods are the times its versions were valid, oldest first and empty if none
// of them is listed any more, and VersionStarts the starts of all listed versions
// of the segment, which decide how exactly a period is written.
type SegmentEffortCourse struct {
	Current       bool                  `json:"current"`
	Periods       []SegmentCoursePeriod `json:"periods,omitempty"`
	VersionStarts []*time.Time          `json:"version_starts,omitempty"`
}

// SegmentCoursePeriod is the time a version was valid. Until is exclusive.
type SegmentCoursePeriod struct {
	From  *time.Time `json:"from"`
	Until *time.Time `json:"until"`
}

// SegmentEffortComparison compares an effort with the ranking it counts in.
// Place is set if the effort is the entry of its rider and among the first
// places that are named.
type SegmentEffortComparison struct {
	EffortID         string `json:"effort_id"`
	Place            *int   `json:"place,omitempty"`
	ParticipantCount int    `json:"participant_count"`
	BestTimeS        int    `json:"best_time_s"`
}

type CourseKind string

const (
	CourseKindLine               CourseKind = "line"
	CourseKindCheckpointSequence CourseKind = "checkpoint_sequence"
)

type CheckpointControlRole string

const (
	CheckpointControlStart      CheckpointControlRole = "start"
	CheckpointControlCheckpoint CheckpointControlRole = "checkpoint"
	CheckpointControlFinish     CheckpointControlRole = "finish"
)

type CheckpointControlPrimitive string

const (
	CheckpointControlPoint CheckpointControlPrimitive = "point"
	CheckpointControlArea  CheckpointControlPrimitive = "area"
)

type CheckpointControlGeometryShape string

const (
	CheckpointControlGeometryPoint        CheckpointControlGeometryShape = "point"
	CheckpointControlGeometryCircle       CheckpointControlGeometryShape = "circle"
	CheckpointControlGeometryPolygon      CheckpointControlGeometryShape = "polygon"
	CheckpointControlGeometryMultiPolygon CheckpointControlGeometryShape = "multipolygon"
)

type CheckpointControl struct {
	ID            string                         `json:"id,omitempty" db:"id"`
	SequenceIndex int                            `json:"sequence_index" db:"sequence_index"`
	Role          CheckpointControlRole          `json:"role" db:"role"`
	Primitive     CheckpointControlPrimitive     `json:"primitive" db:"primitive"`
	GeometryShape CheckpointControlGeometryShape `json:"geometry_shape" db:"geometry_shape"`
	Label         string                         `json:"label,omitempty" db:"label"`
	Geometry      json.RawMessage                `json:"geometry" db:"geometry"`
	HitRadiusM    *float64                       `json:"hit_radius_m,omitempty" db:"hit_radius_m"`
	AreaRadiusM   *float64                       `json:"area_radius_m,omitempty" db:"area_radius_m"`
	Required      bool                           `json:"required" db:"required"`
}

type CheckpointControlSummary struct {
	ControlCount         int      `json:"control_count"`
	RequiredControlCount int      `json:"required_control_count"`
	PrimitiveKinds       []string `json:"primitive_kinds"`
	Labels               []string `json:"labels,omitempty"`
}

type CheckpointControlMapFeature struct {
	SequenceIndex int                            `json:"sequence_index"`
	Role          CheckpointControlRole          `json:"role"`
	Primitive     CheckpointControlPrimitive     `json:"primitive"`
	GeometryShape CheckpointControlGeometryShape `json:"geometry_shape"`
	Label         string                         `json:"label,omitempty"`
	Centroid      json.RawMessage                `json:"centroid"`
	Geometry      json.RawMessage                `json:"geometry,omitempty"`
	HitRadiusM    *float64                       `json:"hit_radius_m,omitempty"`
	AreaRadiusM   *float64                       `json:"area_radius_m,omitempty"`
	Required      bool                           `json:"required"`
}

type CheckpointControlHit struct {
	ControlID           string     `json:"control_id"`
	SequenceIndex       int        `json:"sequence_index"`
	EnteredAt           time.Time  `json:"entered_at"`
	ExitedAt            *time.Time `json:"exited_at,omitempty"`
	ActivityStreamIndex int        `json:"activity_stream_index"`
	NearestDistanceM    *float64   `json:"nearest_distance_m,omitempty"`
	EvidenceHash        string     `json:"evidence_hash"`
}

type CheckpointCourseCreate struct {
	Name              string              `json:"name"`
	Description       *string             `json:"description,omitempty"`
	SportGroup        string              `json:"sport_group"`
	Visibility        string              `json:"visibility,omitempty"`
	AccessScopeID     *string             `json:"access_scope_id,omitempty"`
	AllowedPredicates []sport.Predicate   `json:"allowed_predicates,omitempty"`
	Controls          []CheckpointControl `json:"controls"`
	SourceActivityID  *string             `json:"source_activity_id,omitempty"`
	// PrivacyZoneConfirmed as in SegmentCreate.
	PrivacyZoneConfirmed bool `json:"privacy_zone_confirmed,omitempty"`
}

type CheckpointMatchedEffort struct {
	Effort      *SegmentEffort         `json:"-"`
	ControlHits []CheckpointControlHit `json:"-"`
}

// NoGear as SegmentEffortFilter.GearID asks for activities without gear.
const NoGear = "none"

// SegmentEffortFilter limits which times of a segment belong to a ranking, on
// the leaderboard and among one's own times.
type SegmentEffortFilter struct {
	// IsReverse is relative to the segment's reference version. nil means both
	// directions.
	IsReverse *bool
	// GearID is the primary gear of the activity, or NoGear for activities
	// without one. Empty means any.
	GearID string
	// ElectricMode is all, exclude_electric or only_electric.
	ElectricMode string
	// SubType is the subtype of the activity, or sport.ParentOnlySubTypeSentinel
	// for activities without one. Empty means any.
	SubType string
	// Days limits the day on which the activity began, where it began.
	Days calendar.Range
}

type SegmentLeaderboardQuery struct {
	SegmentEffortFilter
	SegmentID string
	SportType string
	// ViewerID is the signed-in account, or empty for a guest. OnlyOwn limits
	// the rows to its efforts and includes those that others do not see.
	ViewerID                      string
	OnlyOwn                       bool
	Scope                         string
	VersionID                     string
	LeaderboardEquivalenceGroupID string
	// Sort is time or date, Order asc or desc and Limit how many rows come
	// before the viewer's own, at most MaxLeaderboardRows. Empty means the first
	// hundred places. They need a single leaderboard: a sport and a direction, and
	// not OnlyOwn.
	Sort, Order string
	Limit       int
}

// MaxLeaderboardRows is the highest SegmentLeaderboardQuery.Limit.
const MaxLeaderboardRows = 1000

// SegmentPerformanceQuery asks for the times of a user on a segment.
type SegmentPerformanceQuery struct {
	SegmentEffortFilter
	SegmentID string
	UserID    string
	// Scope chooses the course whose times are comparable and have ranks:
	// equivalence_group with LeaderboardEquivalenceGroupID, sport_overall for all
	// versions together, or empty for the course of the reference version.
	Scope                         string
	LeaderboardEquivalenceGroupID string
}

// SegmentVersionPeriod is the public part of a version used to compare times
// and show the version list. Note is set for the owner and admins only.
type SegmentVersionPeriod struct {
	CourseDiffers          *bool                  `json:"course_differs,omitempty"`
	DistanceM              float64                `json:"distance_m"`
	TrackGeoJSON           *string                `json:"track_geojson,omitempty"`
	ID                     string                 `json:"id"`
	Position               int                    `json:"position"`
	ValidFromAt            *time.Time             `json:"valid_from_at"`
	ValidUntilAt           *time.Time             `json:"valid_until_at"`
	IsCurrent              bool                   `json:"is_current"`
	LeaderboardGroupID     string                 `json:"leaderboard_group_id"`
	Surface                string                 `json:"surface,omitempty"`
	SACScale               string                 `json:"sac_scale,omitempty"`
	MTBScale               string                 `json:"mtb_scale,omitempty"`
	DifficultyColor        string                 `json:"difficulty_color,omitempty"`
	ComparableWithPrevious bool                   `json:"comparable_with_previous"`
	Reversed               bool                   `json:"reversed"`
	Note                   *string                `json:"note,omitempty"`
	Removal                *SegmentVersionRemoval `json:"removal,omitempty"`
}

type SegmentLeaderboardDirections struct {
	Forward bool `json:"forward"`
	Reverse bool `json:"reverse"`
}

type SegmentLeaderboardCounts struct {
	Forward int `json:"forward"`
	Reverse int `json:"reverse"`
}

// SegmentLeaderboardChoices is what the times in one direction can be filtered
// by. SubTypes contains sport.ParentOnlySubTypeSentinel for activities without a
// subtype.
type SegmentLeaderboardChoices struct {
	SubTypes    []string `json:"sub_types"`
	Electric    bool     `json:"electric"`
	NonElectric bool     `json:"non_electric"`
}

// SegmentLeaderboardDirectionChoices leaves out a direction without times.
type SegmentLeaderboardDirectionChoices struct {
	Forward *SegmentLeaderboardChoices `json:"forward,omitempty"`
	Reverse *SegmentLeaderboardChoices `json:"reverse,omitempty"`
}

// SegmentLeaderboardFilters is always present: a client recognizes by it that the
// server applies the filters. Own is set for signed-in accounts.
type SegmentLeaderboardFilters struct {
	Public SegmentLeaderboardDirectionChoices  `json:"public"`
	Own    *SegmentLeaderboardDirectionChoices `json:"own,omitempty"`
}

type SegmentLeaderboardGroup struct {
	LeaderboardGroupID string                       `json:"leaderboard_group_id"`
	Public             SegmentLeaderboardDirections `json:"public"`
	Own                *SegmentLeaderboardCounts    `json:"own,omitempty"`
	Filters            SegmentLeaderboardFilters    `json:"filters"`
}

// SegmentLeaderboardSport lists in SubTypes every subtype that one of its groups
// offers, in the order in which to show them.
type SegmentLeaderboardSport struct {
	SportType string                    `json:"sport_type"`
	SubTypes  []string                  `json:"sub_types"`
	Groups    []SegmentLeaderboardGroup `json:"groups"`
}

type SegmentVersions struct {
	State              string                    `json:"state,omitempty"`
	ReferenceVersionID string                    `json:"reference_version_id,omitempty"`
	Versions           []SegmentVersionPeriod    `json:"versions"`
	Sports             []SegmentLeaderboardSport `json:"sports"`
}

// SegmentPerformance represents a single effort on a segment with associated activity metadata.
// IsReverse is relative to the segment's reference version. Comparable says that
// the effort belongs to the course asked for, today's unless the query names
// another, and Ranked that the segment lets the time into its rankings. A time with both has
// OwnRank and OwnBestTimeS: its rank among the user's own times in the same sport
// and direction and the fastest of them. Ranked is always present: a client
// recognizes by it that the server computes the ranks.
type SegmentPerformance struct {
	SegmentEffortID    string    `json:"id"`
	ActivityID         string    `json:"activity_id"`
	ElapsedTimeS       int       `json:"elapsed_time_s"`
	MovingTimeS        *int      `json:"moving_time_s,omitempty"`
	StartedAt          time.Time `json:"started_at"`
	TraversalStartedAt time.Time `json:"traversal_started_at"`
	// Day is the day on which the activity began, where it began.
	Day                  string   `json:"day"`
	SportType            string   `json:"sport_type"`
	SubType              *string  `json:"sub_type,omitempty"`
	IsElectric           bool     `json:"is_electric"`
	LeaderboardSportType string   `json:"leaderboard_sport_type"`
	Comparable           bool     `json:"comparable"`
	Ranked               bool     `json:"ranked"`
	OwnRank              *int     `json:"own_rank,omitempty"`
	OwnBestTimeS         *int     `json:"own_best_time_s,omitempty"`
	Title                string   `json:"title"`
	IsReverse            bool     `json:"is_reverse"`
	AvgHeartRate         *float64 `json:"avg_heart_rate,omitempty"`
	AvgPowerW            *float64 `json:"avg_power_w,omitempty"`
	GearID               *string  `json:"gear_id,omitempty"`
	GearName             *string  `json:"gear_name,omitempty"`
	GearType             *string  `json:"gear_type,omitempty"`
	Timezone             *string  `json:"timezone,omitempty"`
	// OtherCopies are further stored copies of the traversal that match the
	// filter as well and differ from this one in subtype, motor or gear.
	OtherCopies []SegmentPerformanceCopy `json:"other_copies,omitempty"`
}

// SegmentPerformanceCopy is what a stored copy of a traversal can be filtered
// by. SubType is sport.ParentOnlySubTypeSentinel for an activity without one.
type SegmentPerformanceCopy struct {
	SubType    string  `json:"sub_type"`
	IsElectric bool    `json:"is_electric"`
	GearID     *string `json:"gear_id,omitempty"`
	GearName   *string `json:"gear_name,omitempty"`
}

// SameTraits compares what a filter can tell apart.
func (c SegmentPerformanceCopy) SameTraits(other SegmentPerformanceCopy) bool {
	sameGear := c.GearID == nil && other.GearID == nil || c.GearID != nil && other.GearID != nil && *c.GearID == *other.GearID
	return sameGear && c.SubType == other.SubType && c.IsElectric == other.IsElectric
}

// DetectedLap represents an automatically detected lap/round within an activity.
type DetectedLap struct {
	ID            string    `json:"id"`
	ActivityID    string    `json:"activity_id"`
	LapNumber     int       `json:"lap_number"`
	StartTime     time.Time `json:"start_time"`
	EndTime       time.Time `json:"end_time"`
	ElapsedTimeS  int       `json:"elapsed_time_s"`
	DistanceM     *float64  `json:"distance_m,omitempty"`
	AvgSpeedMs    *float64  `json:"avg_speed_ms,omitempty"`
	AvgHeartRate  *float64  `json:"avg_heart_rate,omitempty"`
	AvgPowerW     *float64  `json:"avg_power_w,omitempty"`
	AvgCadence    *float64  `json:"avg_cadence,omitempty"`
	TotalAscentM  *float64  `json:"total_ascent_m,omitempty"`
	TotalDescentM *float64  `json:"total_descent_m,omitempty"`
	StartLat      *float64  `json:"start_lat,omitempty"`
	StartLng      *float64  `json:"start_lng,omitempty"`
}

// ListSegmentsParams buendelt alle Filter- und Paginationsparameter.
type ListSegmentsParams struct {
	UserID          string
	SportGroup      string
	SegmentType     string
	SegmentTypes    string
	Name            string
	BBox            string
	LiftsOnlyRidden bool
	CompletedOnly   bool // only segments UserID has ridden; wins over RiddenOrOwn
	RiddenOrOwn     bool // segments UserID has ridden or created; a lift imported from map data does not count as created
	IncludeGeoJSON  bool
	Cursor          string // base64(created_at|id)
	Limit           int    // 0 = kein Limit
	IsAdmin         bool   // if true: bypass visibility filter

	// NEU (§5 Spec)
	SacScale         string // komma-separiert, z.B. "T2,T3"
	MtbScale         string // komma-separiert
	Surface          string // komma-separiert
	ElevationKind    string // "flat" | "hilly" | "uphill" | "downhill"
	VisibilityFilter string // comma-separated: "public", "shared", "private", combinations, "" (= visible to caller)
	ZoneHidden       bool   // only own segments that a privacy zone made private
	DifficultyMatch  string // "any" | "all" | "" (= Default: "all")
	// VisibleAccessScopeIDs is a pre-resolved viewer scope set for link-token or
	// dynamic-audience reads. Search queries use it as an indexed UUID array and
	// do not resolve social/link rules themselves.
	VisibleAccessScopeIDs     []string
	CourseKind                string
	CourseKinds               []string
	IncludeControlMapFeatures bool
}

// ListSegmentsResult enthaelt die paginierte Segment-Liste.
type ListSegmentsResult struct {
	Segments   []Segment `json:"segments"`
	NextCursor string    `json:"next_cursor,omitempty"`
	HasMore    bool      `json:"has_more"`
}
