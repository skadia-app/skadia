package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Settings keys and values of the derived data policy (settings package).
const (
	DerivedRebuildKey         = settings.GeodataDerivedRebuildKey
	BRouterModeKey            = settings.GeodataBRouterModeKey
	DerivedRebuildManual      = settings.DerivedRebuildManual
	DerivedRebuildMonthly     = settings.DerivedRebuildMonthly
	DerivedRebuildWithUpdates = settings.DerivedRebuildWithUpdates
)

// ErrNotOffered is returned for a policy value this server does not offer.
var ErrNotOffered = errors.New("geodata: value not offered")

// ErrCombinationNotOffered is returned for two policy values this server
// offers but not together (settings.GeodataPolicyExclusions).
var ErrCombinationNotOffered = errors.New("geodata: value combination not offered")

// Policy is how derived data follows map data updates and where segments
// come from: the stored settings geodata.derived_rebuild and
// geodata.brouter_mode, the same in every process, plus whether the reading
// process can build segments.
type Policy struct {
	// DerivedRebuild is manual, monthly or with_updates; "" reads as manual.
	DerivedRebuild string
	// BRouterMode is BRouterModeDownload or BRouterModeBuild; "" reads as
	// download.
	BRouterMode string
	// SegmentBuildUnavailable reports that the reading process lacks the
	// segment build capability. A run there in build mode does not switch
	// to downloads: the segment step fails the cells it would build with
	// CodeBuildUnavailable and keeps their files.
	SegmentBuildUnavailable bool
}

// WithUpdates reports whether a refresh pass continues with the outdated
// cells of the derived data.
func (p Policy) WithUpdates() bool { return p.DerivedRebuild == DerivedRebuildWithUpdates }

// Monthly reports whether the monthly built-in task rebuilds outdated cells.
func (p Policy) Monthly() bool { return p.DerivedRebuild == DerivedRebuildMonthly }

// BuildsSegments reports whether segments are built here instead of
// downloaded.
func (p Policy) BuildsSegments() bool { return p.BRouterMode == BRouterModeBuild }

// VersionEnv returns env with the segment mode of the policy.
func (p Policy) VersionEnv(env VersionEnv) VersionEnv {
	env.Mode = BRouterModeDownload
	if p.BuildsSegments() {
		env.Mode = BRouterModeBuild
	}
	return env
}

// DerivedRebuildOffered returns the values of geodata.derived_rebuild this
// version offers (settings.OfferedDerivedRebuild), in display order.
func DerivedRebuildOffered() []string { return slices.Clone(settings.OfferedDerivedRebuild) }

// BRouterModesOffered returns the values of geodata.brouter_mode the
// cluster offers: settings.OfferedBRouterModes, without build unless a task
// worker that runs the geodata work recorded that it can build segments
// (ReadSegmentBuild).
func BRouterModesOffered(buildAvailable bool) []string {
	var out []string
	for _, m := range settings.OfferedBRouterModes {
		if m == BRouterModeBuild && !buildAvailable {
			continue
		}
		out = append(out, m)
	}
	return out
}

// CheckDerivedRebuild returns an error wrapping ErrNotOffered unless v is an
// offered value of geodata.derived_rebuild.
func CheckDerivedRebuild(v string) error {
	if !slices.Contains(settings.OfferedDerivedRebuild, v) {
		return fmt.Errorf("%w: %s %q", ErrNotOffered, DerivedRebuildKey, v)
	}
	return nil
}

// CheckBRouterMode returns an error wrapping ErrNotOffered unless v is a
// value of geodata.brouter_mode this version offers. Whether the cluster
// can build segments is checked when build is stored (checkPolicyWrite).
func CheckBRouterMode(v string) error {
	if !slices.Contains(settings.OfferedBRouterModes, v) {
		return fmt.Errorf("%w: %s %q", ErrNotOffered, BRouterModeKey, v)
	}
	return nil
}

// PolicyExclusions returns the combinations of policy values not offered
// together: those of settings.GeodataPolicyExclusions whose two values are
// offered on their own. buildAvailable as for BRouterModesOffered.
func PolicyExclusions(buildAvailable bool) []settings.GeodataPolicyPair {
	rebuild, modes := DerivedRebuildOffered(), BRouterModesOffered(buildAvailable)
	out := []settings.GeodataPolicyPair{}
	for _, pair := range settings.GeodataPolicyExclusions {
		if slices.Contains(rebuild, pair.DerivedRebuild) && slices.Contains(modes, pair.BRouterMode) {
			out = append(out, pair)
		}
	}
	return out
}

// CheckPolicyCombination returns an error wrapping ErrCombinationNotOffered
// when the two values are not offered together.
func CheckPolicyCombination(derivedRebuild, brouterMode string) error {
	if settings.GeodataPolicyExcluded(derivedRebuild, brouterMode) {
		return fmt.Errorf("%w: %s %q with %s %q", ErrCombinationNotOffered,
			DerivedRebuildKey, derivedRebuild, BRouterModeKey, brouterMode)
	}
	return nil
}

// Codes of a refused write of the policy settings (PolicyError).
const (
	// CodeValueNotOffered: a value this server does not offer (params
	// field, value).
	CodeValueNotOffered = "value_not_offered"
	// CodeCombinationNotOffered: two values offered on their own but not
	// together (params derived_rebuild, brouter_mode).
	CodeCombinationNotOffered = "value_combination_not_offered"
	// CodeBuildNeedsMapData: build is refused while areas have BRouter
	// routing without map data (params areas: [{id, label}]); segments are
	// built from the areas' map data. The features are not added
	// automatically: that would start large downloads unasked.
	CodeBuildNeedsMapData = "build_needs_map_data"
)

// PolicyError is a write of the policy settings the rules refuse, through
// any route (settings.RegisterWriteCheck). It wraps settings.ErrValidation,
// and ErrNotOffered or ErrCombinationNotOffered by its code.
type PolicyError struct {
	Code    string
	Params  map[string]any
	Message string
}

func (e *PolicyError) Error() string { return e.Message }

func (e *PolicyError) Unwrap() []error {
	errs := []error{settings.ErrValidation}
	switch e.Code {
	case CodeValueNotOffered:
		errs = append(errs, ErrNotOffered)
	case CodeCombinationNotOffered:
		errs = append(errs, ErrCombinationNotOffered)
	}
	return errs
}

func init() { settings.RegisterWriteCheck(checkPolicyWrite) }

// checkPolicyWrite is the settings write check of the policy, judged on the
// stored values plus the write: a write that changes geodata.brouter_mode to
// build needs a cluster that can build segments (ReadSegmentBuild, else
// CodeValueNotOffered) and no area with routing_brouter but without
// osm_data (else CodeBuildNeedsMapData naming them; areas being deleted do
// not count), and a write that changes the pair of
// geodata.derived_rebuild and geodata.brouter_mode must leave a pair offered
// together (CheckPolicyCombination). A write that leaves the values as
// stored passes, so a stored value that became unavailable does not block
// writes of other keys.
func checkPolicyWrite(ctx context.Context, q settings.Querier, w settings.Write) error {
	beforeDerived, beforeMode := w.Before[DerivedRebuildKey], w.Before[BRouterModeKey]
	derived, mode := w.After[DerivedRebuildKey], w.After[BRouterModeKey]
	if derived == beforeDerived && mode == beforeMode {
		return nil
	}
	if mode == BRouterModeBuild && beforeMode != BRouterModeBuild {
		st, err := ReadSegmentBuild(ctx, q)
		if err != nil {
			return err
		}
		if !st.Available {
			return &PolicyError{Code: CodeValueNotOffered,
				Message: fmt.Sprintf("%v: %s %q: no task worker that runs the geodata work can build segments",
					ErrNotOffered, BRouterModeKey, mode),
				Params: map[string]any{"field": "brouter_mode", "value": mode}}
		}
		if err := checkBuildMapData(ctx, q); err != nil {
			return err
		}
	}
	if err := CheckPolicyCombination(derived, mode); err != nil {
		return &PolicyError{Code: CodeCombinationNotOffered, Message: err.Error(),
			Params: map[string]any{"derived_rebuild": derived, "brouter_mode": mode}}
	}
	return nil
}

// AreaRef names an area in an error.
type AreaRef struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// checkBuildMapData returns a *PolicyError CodeBuildNeedsMapData naming the
// areas (not being deleted) that build mode would leave without segments:
// those with routing_brouter but without osm_data (CheckSegmentMode), now or
// after any of their pending planned changes, applied in order (a change
// accepted in download mode would be refused on its day). Areas and planned
// changes are written under the shared settings lock (lockedSegmentMode),
// so none slips in while the write holds the exclusive one.
func checkBuildMapData(ctx context.Context, q Querier) error {
	areas, err := ListAreas(ctx, q)
	if err != nil {
		return err
	}
	planned, err := ListPlannedChanges(ctx, q, areas)
	if err != nil {
		return err
	}
	var refs []AreaRef
	for _, a := range areas {
		if a.HasOp(OpDelete) || buildKeepsMapData(a.Features, planned[a.ID]) {
			continue
		}
		refs = append(refs, AreaRef{ID: a.ID, Label: a.Label})
	}
	if len(refs) == 0 {
		return nil
	}
	ids := make([]string, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	return &PolicyError{Code: CodeBuildNeedsMapData,
		Message: fmt.Sprintf("%s %q: segments are built from the areas' map data; add %s to %s first",
			BRouterModeKey, BRouterModeBuild, FeatureOSMData, strings.Join(ids, ", ")),
		Params: map[string]any{"areas": refs}}
}

// buildKeepsMapData reports whether an area with features fs passes
// CheckSegmentMode in build mode now and after each of its planned changes,
// earliest first, until a planned removal of the area.
func buildKeepsMapData(fs []Feature, changes []PlannedChange) bool {
	if CheckSegmentMode(fs, BRouterModeBuild) != nil {
		return false
	}
	for _, c := range changes {
		if c.Params.Delete {
			return true
		}
		fs = c.Params.features(fs)
		if CheckSegmentMode(fs, BRouterModeBuild) != nil {
			return false
		}
	}
	return true
}

// lockedSegmentMode takes the settings write lock shared in the transaction
// q and returns geodata.brouter_mode as stored (download when missing or
// not a value of this version). Until q ends no settings write commits, so
// a check of an area's features against the mode holds when q commits.
func lockedSegmentMode(ctx context.Context, q Querier) (string, error) {
	if err := settings.LockStoredShared(ctx, q); err != nil {
		return "", fmt.Errorf("lock the stored settings: %w", err)
	}
	var v string
	err := q.QueryRow(ctx, `SELECT value FROM server_settings WHERE key = $1`, BRouterModeKey).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && CheckBRouterMode(v) != nil) {
		return BRouterModeDownload, nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", BRouterModeKey, err)
	}
	return v, nil
}

// SegmentBuildKey is the server_settings key where the task worker that
// runs the geodata work records at its start whether it can build segments
// (value "true" or "false", updated_at when). It is a property of the
// cluster, not of the process reading it: every process answers the policy
// from it. It is not a registered setting: it is written only through
// RecordSegmentBuild.
const SegmentBuildKey = "geodata.segment_build_available"

// SegmentBuildState is the recorded segment build capability of the
// cluster.
type SegmentBuildState struct {
	// Available: the last recording worker can build segments. False when
	// none recorded yet.
	Available bool `json:"available"`
	// RecordedAt is when it recorded; nil when none did.
	RecordedAt *time.Time `json:"recorded_at"`
}

// RecordSegmentBuild records whether the task worker that runs the geodata
// work can build segments (SegmentBuildKey). The last worker to start wins;
// a deployment whose geodata workers differ in the capability gets the
// value of the one started last.
func RecordSegmentBuild(ctx context.Context, q Querier, available bool) error {
	if _, err := q.Exec(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ($1, $2, false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
		SegmentBuildKey, strconv.FormatBool(available)); err != nil {
		return fmt.Errorf("record segment build capability: %w", err)
	}
	return nil
}

// ReadSegmentBuild returns the recorded segment build capability of the
// cluster; not available when none was recorded.
func ReadSegmentBuild(ctx context.Context, q Querier) (SegmentBuildState, error) {
	var (
		v  string
		at time.Time
	)
	err := q.QueryRow(ctx, `SELECT value, updated_at FROM server_settings WHERE key = $1`, SegmentBuildKey).Scan(&v, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return SegmentBuildState{}, nil
	}
	if err != nil {
		return SegmentBuildState{}, fmt.Errorf("read segment build capability: %w", err)
	}
	ok, _ := strconv.ParseBool(v)
	return SegmentBuildState{Available: ok, RecordedAt: &at}, nil
}

// excludedPolicyLogged is set while the stored policy is a combination not
// offered together and that has been logged, so that the policy, which is
// read often, logs it once per occurrence.
var excludedPolicyLogged atomic.Bool

// ReadPolicy returns the policy from the stored settings, the same in every
// process. A stored value this version does not offer (any more) reads as
// the default: manual, download. A stored combination of values not offered
// together (CheckPolicyCombination; written before the rule) reads
// derived_rebuild as manual and keeps the segment mode, so that the segment
// source does not change behind the admin's back; it is logged once. src nil
// gives the defaults. configured is the capability configuration of the
// reading process (nil: every capability configured); it decides only
// SegmentBuildUnavailable.
func ReadPolicy(src tasks.SettingsSource, configured func(capability string) bool) Policy {
	p := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload,
		SegmentBuildUnavailable: configured != nil && !configured(capabilities.KeyBRouterSegmentBuild)}
	if src == nil {
		return p
	}
	if v := src.Get(DerivedRebuildKey).Value; CheckDerivedRebuild(v) == nil {
		p.DerivedRebuild = v
	}
	if v := src.Get(BRouterModeKey).Value; CheckBRouterMode(v) == nil {
		p.BRouterMode = v
	}
	if err := CheckPolicyCombination(p.DerivedRebuild, p.BRouterMode); err != nil {
		if excludedPolicyLogged.CompareAndSwap(false, true) {
			slog.Warn("geodata: the stored derived data policy is not offered; "+DerivedRebuildKey+" reads as "+
				DerivedRebuildManual, DerivedRebuildKey, p.DerivedRebuild, BRouterModeKey, p.BRouterMode)
		}
		p.DerivedRebuild = DerivedRebuildManual
	} else {
		excludedPolicyLogged.Store(false)
	}
	return p
}

// PolicyReader returns a function that reads the policy from src on every
// call (PlanEnv.Policy).
func PolicyReader(src tasks.SettingsSource, configured func(capability string) bool) func() Policy {
	return func() Policy { return ReadPolicy(src, configured) }
}
