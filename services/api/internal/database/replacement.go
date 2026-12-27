package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ReplaceActivityMetrics commits the parser snapshot, pending file identity and
// governed totals together. It uses the reprocess conversion for every metric,
// including the distinction between absent and explicitly measured zeroes.
// The caller holds the post-process lock and has registered the previous gear.
// When preserveSport is true, a specific stored tuple stays authoritative;
// only agreeing missing details are added. The parsed reference follows those
// additions so reprocessing cannot introduce a sport the activity did not take
// over. Manual choices and their modifiers always remain unchanged.
func (db *DB) ReplaceActivityMetrics(ctx context.Context, userID, id string, data *model.ActivityData, replacedFile, preserveSport bool) error {
	return db.replaceActivityMetrics(ctx, userID, id, data, replacementOptions{
		replacedFile: replacedFile, preserveSport: preserveSport, postProcess: true,
	})
}

// ErrRestoreManaged marks a recording the standalone restore must skip.
var ErrRestoreManaged = errors.New("recording managed by activity import")

// RestoreActivityMetrics keeps the stored streams. Check the new totals
// against them in the same transaction, without opening a pending import.
func (db *DB) RestoreActivityMetrics(ctx context.Context, userID, id string, data *model.ActivityData, replacedFile bool) error {
	return db.replaceActivityMetrics(ctx, userID, id, data, replacementOptions{replacedFile: replacedFile})
}

type replacementOptions struct {
	replacedFile, preserveSport, postProcess bool
}

func (db *DB) replaceActivityMetrics(ctx context.Context, userID, id string, data *model.ActivityData, opt replacementOptions) error {
	snapshot := *data
	var change TotalsChange
	err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
		stored, err := lockImportedActivity(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		change, err = db.replaceActivityMetricsTx(ctx, tx, stored, &snapshot, opt)
		return err
	})
	if err != nil {
		return err
	}
	db.ActivityImported()
	data.MovingTimeS, data.TotalsOrigins = snapshot.MovingTimeS, snapshot.TotalsOrigins
	data.ImportPendingHash = snapshot.ImportPendingHash
	if !opt.postProcess {
		return db.afterParserMetrics(ctx, id, change)
	}
	return db.AfterTotalsChange(ctx, change)
}

func (db *DB) replaceActivityMetricsTx(ctx context.Context, tx pgx.Tx, stored *model.Activity, data *model.ActivityData, opt replacementOptions) (TotalsChange, error) {
	var pending string
	var unavailable []string
	if opt.postProcess {
		pending = data.FileHash
		unavailable = ImportRuleSources()
	}
	data.ImportPendingHash = pending
	userID, id := stored.UserID, stored.ID
	var err error
	var windowChanged bool
	if !opt.postProcess {
		if !stored.CanRestoreStandalone() {
			return TotalsChange{}, ErrRestoreManaged
		}
		windowChanged, err = parserWindowChangedTx(ctx, tx, id, data)
		if err != nil {
			return TotalsChange{}, err
		}
	}
	preserveSport := opt.preserveSport && !sport.IsUnspecified(stored.SportType)
	if preserveSport {
		stored, _, err = addImportedSportDetails(ctx, tx, stored, data, true)
		if err != nil {
			return TotalsChange{}, err
		}
	}
	file, keepSport := prepareReplacementSnapshot(data, stored, preserveSport)
	query, args := buildActivityMetricsUpdateSQL(id, data, !keepSport)
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return TotalsChange{}, fmt.Errorf("replace parser metrics: %w", err)
	}
	// These minima can come from a fused recording and have no parser
	// equivalent. A part of the same recording keeps them. Only invalidate
	// import sources when a follow-up import will populate them.
	if _, err := tx.Exec(ctx, `UPDATE activities SET
			min_power_w=CASE WHEN $4 THEN min_power_w END, min_speed_ms=CASE WHEN $4 THEN min_speed_ms END,
			rule_unavailable_sources=ARRAY(SELECT DISTINCT k FROM
				unnest(rule_unavailable_sources || $3::text[]) k ORDER BY k)
			WHERE id=$1 AND user_id=$2`, id, userID, unavailable, data.Partial); err != nil {
		return TotalsChange{}, fmt.Errorf("invalidate replacement inputs: %w", err)
	}
	if err := setReplacedFileIdentity(ctx, tx, id, data.FileHash, data.FileFormat, data.OriginalName, pending); err != nil {
		return TotalsChange{}, err
	}
	// Only defer the check when PostProcess will replace the streams.
	change, err := db.ApplyActivityTotalsTx(ctx, tx, id, TotalsOptions{
		File: file, ReplacedFile: opt.replacedFile, SkipCheck: opt.postProcess,
	})
	if err != nil {
		return change, err
	}
	// The new recording can contain lap totals that its points cannot
	// reproduce. A pending recalculation must not replace them.
	if err := retireMovingTimeRequestTx(ctx, tx, userID, id, file); err != nil {
		return change, err
	}
	if windowChanged {
		return QueueWindowChangeTx(ctx, tx, change)
	}
	return change, nil
}

// prepareReplacementSnapshot computes movement for the effective sport. When
// keeping that sport, the parsed tuple only updates the parser reference.
func prepareReplacementSnapshot(snapshot *model.ActivityData, stored *model.Activity, preserveSport bool) (*FileTotals, bool) {
	snapshot.IsCommute = stored.IsCommute
	finalSport, finalSub := snapshot.SportType, snapshot.SubType
	keepSport := stored.SportTypeIsManual || preserveSport
	if keepSport {
		finalSport, finalSub = stored.SportType, derefOr(stored.SubType, "")
	}
	activityutil.RecomputeMovingTimeForSport(snapshot, finalSport, finalSub)
	file := FileTotalsFromData(snapshot)
	if file != nil && snapshot.FileFormat != "" {
		file.Origins = file.Origins.OrDefault(snapshot.FileFormat, false)
	}
	if preserveSport {
		if stored.ParsedSportType != nil {
			snapshot.SportType, snapshot.SubType = *stored.ParsedSportType, derefOr(stored.ParsedSubType, "")
		} else if !stored.SportTypeIsManual {
			snapshot.SportType, snapshot.SubType = finalSport, finalSub
		}
	}
	return file, keepSport
}
