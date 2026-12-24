package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (s *Service) reloadImported(ctx context.Context, userID, activityID string) (*model.Activity, error) {
	a, err := s.DB.GetActivity(ctx, activityID)
	if err != nil {
		return nil, fmt.Errorf("reload imported activity: %w", err)
	}
	if a == nil || a.UserID != userID {
		return nil, pgx.ErrNoRows
	}
	return a, nil
}

func (s *Service) applyImportRules(ctx context.Context, a *model.Activity, fresh bool, phase automation.Occasion) error {
	rules, err := s.DB.ListRules(ctx, a.UserID)
	if err != nil {
		return fmt.Errorf("load %s rules: %w", phase, err)
	}
	if len(rules) == 0 {
		return nil
	}
	opts := automation.ApplyOptions{DeferGearTotals: true, AllowExternal: fresh}
	if _, err = automation.ApplyRulesToActivityWithOptions(ctx, s.DB, a.ID, a.UserID, rules, phase, opts); errors.Is(err, automation.ErrRulesEnginePaused) {
		slog.Info("import rules paused", "activity_id", a.ID, "phase", phase)
		return nil
	}
	return err
}

// Use a bounded cleanup context for rollback after cancellation. A failed
// completion must never turn into a delivery on the cleanup path.
func (s *Service) abortGearImport(ctx context.Context, userID, activityID string) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.DB.FinishRuleGearImport(cleanup, userID, activityID, false); err != nil {
		slog.Error("finish aborted gear import", "activity_id", activityID, "reason", importdiag.LogReason(err))
	}
}

func sameValue[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// Only inputs to derived calculations belong here. A rule changing the
// title or intensity must not cause another enrichment pass.
func computationChanged(a, b *model.Activity) bool {
	return a.SportType != b.SportType || !sameValue(a.SubType, b.SubType) || a.IsIndoor != b.IsIndoor ||
		a.IsVirtual != b.IsVirtual || a.IsElectric != b.IsElectric || a.IsManualEntry != b.IsManualEntry ||
		a.ExcludeLiftSubtraction != b.ExcludeLiftSubtraction || !sameValue(a.DistanceM, b.DistanceM) ||
		!sameValue(a.MovingTimeS, b.MovingTimeS) || !sameValue(a.ElevationGainM, b.ElevationGainM) ||
		!sameValue(a.ElevationLossM, b.ElevationLossM)
}

func (s *Service) afterImportRules(ctx context.Context, before *model.Activity, data *model.ActivityData) (*model.Activity, error) {
	a, err := s.reloadImported(ctx, before.UserID, before.ID)
	if err != nil {
		return nil, err
	}
	if !computationChanged(before, a) {
		return a, nil
	}
	pending := []string{"totals", "load", "stops", "ascents", "intervals", "lift", "segments", "laps", "geo", "summits", "borders", "surfaces"}
	if before.IsVirtual != a.IsVirtual {
		pending = append(pending, "light", "weather")
	}
	if err := s.DB.SetRuleSourcesUnavailable(ctx, a.UserID, a.ID, true, pending...); err != nil {
		return nil, err
	}
	if _, err := s.DB.ApplyActivityTotals(ctx, a.ID, database.TotalsOptions{ExistingOnly: true, DerivedFollows: true}); err != nil {
		return nil, fmt.Errorf("apply rule-adjusted totals: %w", err)
	}
	ready := []string{"totals"}
	if before.IsVirtual != a.IsVirtual {
		d := *data
		d.IsVirtual = a.IsVirtual
		if err := enrichment.RefreshImportLight(ctx, s.DB, a.ID, &d); err != nil {
			slog.Warn("update light after import rule", "activity_id", a.ID, "reason", importdiag.LogReason(err))
		} else {
			ready = append(ready, "light")
		}
	}
	if err := s.DB.SetRuleSourcesUnavailable(ctx, a.UserID, a.ID, false, ready...); err != nil {
		return nil, err
	}
	return s.reloadImported(ctx, a.UserID, a.ID)
}

func (s *Service) matchImported(ctx context.Context, a *model.Activity) error {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	if err := s.DB.SetRuleSourcesUnavailable(ctx, a.UserID, a.ID, true, "segments", "laps"); err != nil {
		return err
	}
	var matchErr, lapErr error
	if !a.HasGPS {
		matchErr = s.DB.RetireActivitySegments(ctx, a.UserID, a.ID)
		if matchErr == nil {
			matchErr = s.DB.SetRuleSourcesUnavailable(ctx, a.UserID, a.ID, false, "segments")
		}
		enabled, err := s.DB.LapDetectionEnabled(ctx, a.UserID)
		if err != nil {
			return err
		}
		if enabled {
			lapErr = s.DB.ReplaceDetectedLaps(ctx, a.UserID, a.ID, nil)
			if lapErr == nil {
				lapErr = s.DB.SetRuleSourcesUnavailable(ctx, a.UserID, a.ID, false, "laps")
			}
		}
	} else if s.SegmentMatcher != nil {
		matchErr, lapErr = s.SegmentMatcher(ctx, a)
	} else {
		slog.Warn("no segment matcher configured", "activity_id", a.ID)
	}
	if matchErr != nil {
		slog.Warn("segment matching failed", "activity_id", a.ID, "reason", importdiag.LogReason(matchErr))
	}
	if lapErr != nil {
		slog.Warn("lap detection failed", "activity_id", a.ID, "reason", importdiag.LogReason(lapErr))
	}
	return nil
}

// Refresh only derived data. A reconciliation never reruns rules or
// regenerates a title, and only changes weather if applicability changed.
func (s *Service) deriveImported(ctx context.Context, a *model.Activity, data *model.ActivityData, initial, weather bool) (*model.Activity, error) {
	id, user := a.ID, a.UserID
	d := *data
	d.HasGPS, d.IsVirtual = a.HasGPS, a.IsVirtual
	locationErr := enrichment.RefreshImportLocations(ctx, s.DB, user, id, &d, s.Stage1Deps)
	if locationErr != nil {
		slog.Warn("import location lookup failed", "activity_id", id, "reason", importdiag.LogReason(locationErr))
	} else if err := s.DB.SetRuleSourcesUnavailable(ctx, user, id, false, "geo"); err != nil {
		return nil, err
	}
	if a.HasGPS {
		settings, err := s.DB.GetEnrichmentSettings(ctx, user)
		if err == nil {
			stream := enrichment.StreamSettingsFromModel(settings)
			stream.DerivedFollows = true
			stream.ReplaceLifts = true
			stream.FailOnModuleError = true
			stream.SkipGearRefresh = true
			stream.PublishRuleSources = true
			err = enrichment.RunStreamEnrichment(ctx, s.DB, user, id, stream)
		}
		if err != nil {
			slog.Warn("import stream enrichment failed", "activity_id", id, "reason", importdiag.LogReason(err))
		}
		geoErr := enrichment.RunImportGeo(ctx, s.DB, user, id, a.SportType, a.IsVirtual, s.graphReader())
		countriesErr := s.DB.RefreshActivityVisitedCountries(ctx, id)
		if err := errors.Join(geoErr, countriesErr); err != nil {
			slog.Warn("import geo failed", "activity_id", id, "reason", importdiag.LogReason(err))
		}
	} else {
		// The recording can replace one with GPS.
		if err := enrichment.ClearLifts(ctx, s.DB, user, id, enrichment.StreamEnrichmentSettings{DerivedFollows: true, PublishRuleSources: true}); err != nil {
			slog.Warn("clear lifts of import", "activity_id", id, "reason", importdiag.LogReason(err))
		}
		if err := s.DB.RefreshActivityVisitedCountries(ctx, id); err != nil {
			slog.Warn("refresh visited countries", "activity_id", id, "reason", importdiag.LogReason(err))
		}
	}
	if initial {
		if err := enrichment.RunAutoTitle(ctx, s.DB, user, id); err != nil {
			slog.Warn("generate import title", "activity_id", id, "reason", importdiag.LogReason(err))
		}
	}
	a, err := s.reloadImported(ctx, user, id)
	if err != nil {
		return nil, err
	}
	if weather {
		if err := s.DB.SetRuleSourcesUnavailable(ctx, user, id, true, "weather"); err != nil {
			return nil, err
		}
		if err := enrichment.RefreshImportWeather(ctx, s.DB, user, id, &d, s.Stage1Deps); err != nil {
			slog.Warn("import weather failed", "activity_id", id, "reason", importdiag.LogReason(err))
		} else if err := s.DB.SetRuleSourcesUnavailable(ctx, user, id, false, "weather"); err != nil {
			return nil, err
		}
	}
	if s.PMC != nil {
		if err := s.PMC.ComputeOrQueueTSS(ctx, user, id); err != nil {
			slog.Warn("compute import training load", "activity_id", id, "reason", importdiag.LogReason(err))
		}
	}
	if err := s.matchImported(ctx, a); err != nil {
		return nil, err
	}
	return s.reloadImported(ctx, user, id)
}

func (s *Service) processRulePhases(ctx context.Context, userID, activityID string, data *model.ActivityData, fresh bool) (*model.Activity, error) {
	a, err := s.reloadImported(ctx, userID, activityID)
	if err != nil {
		return nil, err
	}
	if err := s.applyImportRules(ctx, a, fresh, automation.Import); err != nil {
		return nil, err
	}
	a, err = s.afterImportRules(ctx, a, data)
	if err != nil {
		return nil, err
	}
	before, err := s.deriveImported(ctx, a, data, true, true)
	if err != nil {
		return nil, err
	}
	if err := s.applyImportRules(ctx, before, fresh, automation.Enriched); err != nil {
		return nil, err
	}
	after, err := s.afterImportRules(ctx, before, data)
	if err != nil {
		return nil, err
	}
	if computationChanged(before, after) {
		return s.deriveImported(ctx, after, data, false, before.IsVirtual != after.IsVirtual)
	}
	if !sameValue(before.GearID, after.GearID) {
		if err := s.matchImported(ctx, after); err != nil {
			return nil, err
		}
		return s.reloadImported(ctx, userID, activityID)
	}
	return after, nil
}
