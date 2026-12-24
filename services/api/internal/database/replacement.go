package database

import (
	"context"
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
	snapshot := *data
	var change TotalsChange
	err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
		stored, err := lockImportedActivity(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		preserveSport = preserveSport && !sport.IsUnspecified(stored.SportType)
		if preserveSport {
			stored, _, err = addImportedSportDetails(ctx, tx, stored, data, true)
			if err != nil {
				return err
			}
		}
		manual := stored.SportTypeIsManual
		storedSport, storedSubType := new(stored.SportType), stored.SubType
		var parsedSport, parsedSubType *string
		if err := tx.QueryRow(ctx, `SELECT parsed_sport_type,parsed_sub_type FROM activities WHERE id=$1 AND user_id=$2`, id, userID).Scan(&parsedSport, &parsedSubType); err != nil {
			return err
		}
		snapshot.IsCommute = stored.IsCommute
		keepSport := manual || preserveSport
		finalSport, finalSub := data.SportType, data.SubType
		if keepSport {
			finalSport, finalSub = stored.SportType, derefOr(stored.SubType, "")
		}
		activityutil.RecomputeMovingTimeForSport(&snapshot, finalSport, finalSub)
		file := FileTotalsFromData(&snapshot)
		if file != nil && data.FileFormat != "" {
			file.Origins = file.Origins.OrDefault(data.FileFormat, false)
		}
		if parsedSport == nil && !manual {
			parsedSport, parsedSubType = storedSport, storedSubType
		}
		if preserveSport && parsedSport != nil {
			// With the sport kept, the tuple only updates the reference.
			snapshot.SportType, snapshot.SubType = *parsedSport, ""
			if parsedSubType != nil {
				snapshot.SubType = *parsedSubType
			}
		}
		query, args := buildActivityMetricsUpdateSQL(id, &snapshot, !keepSport)
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			return fmt.Errorf("replace parser metrics: %w", err)
		}
		// These minima can come from a fused recording and have no parser
		// equivalent. A part of the same recording keeps them. Invalidate derived rule inputs in the same commit.
		if _, err := tx.Exec(ctx, `UPDATE activities SET
			min_power_w=CASE WHEN $4 THEN min_power_w END, min_speed_ms=CASE WHEN $4 THEN min_speed_ms END,
			rule_unavailable_sources=ARRAY(SELECT DISTINCT k FROM
				unnest(rule_unavailable_sources || $3::text[]) k ORDER BY k)
			WHERE id=$1 AND user_id=$2`, id, userID, ImportRuleSources(), data.Partial); err != nil {
			return fmt.Errorf("invalidate replacement inputs: %w", err)
		}
		if err := setReplacedFileIdentity(ctx, tx, id, data.FileHash, data.FileFormat, data.OriginalName); err != nil {
			return err
		}
		// The incoming streams are installed by PostProcess. Do not compare
		// the new file values against the displaced stream.
		change, err = db.ApplyActivityTotalsTx(ctx, tx, id, TotalsOptions{
			File: file, ReplacedFile: replacedFile, SkipCheck: true,
		})
		return err
	})
	if err != nil {
		return err
	}
	data.MovingTimeS, data.TotalsOrigins = snapshot.MovingTimeS, snapshot.TotalsOrigins
	data.ImportPendingHash = data.FileHash
	return db.AfterTotalsChange(ctx, change)
}
