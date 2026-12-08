package geodata

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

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
// come from: the settings geodata.derived_rebuild and geodata.brouter_mode
// as they apply on this server.
type Policy struct {
	// DerivedRebuild is manual, monthly or with_updates; "" reads as manual.
	DerivedRebuild string
	// BRouterMode is BRouterModeDownload or BRouterModeBuild; "" reads as
	// download.
	BRouterMode string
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

// BRouterModesOffered returns the values of geodata.brouter_mode this
// server offers: settings.OfferedBRouterModes, without build when the
// segment build capability is not configured. configured nil counts every
// capability as configured.
func BRouterModesOffered(configured func(capability string) bool) []string {
	var out []string
	for _, m := range settings.OfferedBRouterModes {
		if m == BRouterModeBuild && configured != nil && !configured(capabilities.KeyBRouterSegmentBuild) {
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
// value of geodata.brouter_mode this server offers (BRouterModesOffered).
func CheckBRouterMode(v string, configured func(capability string) bool) error {
	if !slices.Contains(BRouterModesOffered(configured), v) {
		return fmt.Errorf("%w: %s %q", ErrNotOffered, BRouterModeKey, v)
	}
	return nil
}

// PolicyExclusions returns the combinations of policy values this server
// does not offer together: those of settings.GeodataPolicyExclusions whose
// two values it offers on their own. configured as for BRouterModesOffered.
func PolicyExclusions(configured func(capability string) bool) []settings.GeodataPolicyPair {
	rebuild, modes := DerivedRebuildOffered(), BRouterModesOffered(configured)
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

// excludedPolicyLogged is set while the stored policy is a combination not
// offered together and that has been logged, so that the policy, which is
// read often, logs it once per occurrence.
var excludedPolicyLogged atomic.Bool

// ReadPolicy returns the policy from the settings. A stored value this
// server does not offer (any more) reads as the default: manual, download.
// A stored combination of values not offered together
// (CheckPolicyCombination) reads derived_rebuild as manual and keeps the
// segment mode, so that the segment source does not change behind the
// admin's back; it is logged once. src nil gives the defaults; configured
// as for BRouterModesOffered.
func ReadPolicy(src tasks.SettingsSource, configured func(capability string) bool) Policy {
	p := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload}
	if src == nil {
		return p
	}
	if v := src.Get(DerivedRebuildKey).Value; CheckDerivedRebuild(v) == nil {
		p.DerivedRebuild = v
	}
	if v := src.Get(BRouterModeKey).Value; CheckBRouterMode(v, configured) == nil {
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
