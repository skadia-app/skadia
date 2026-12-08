package geodata

import (
	"errors"
	"fmt"
	"slices"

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

// ReadPolicy returns the policy from the settings. A stored value this
// server does not offer (any more) reads as the default: manual, download.
// src nil gives the defaults; configured as for BRouterModesOffered.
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
	return p
}

// PolicyReader returns a function that reads the policy from src on every
// call (PlanEnv.Policy).
func PolicyReader(src tasks.SettingsSource, configured func(capability string) bool) func() Policy {
	return func() Policy { return ReadPolicy(src, configured) }
}
