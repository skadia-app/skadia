package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ReplaceActivityMetrics commits the parser snapshot, pending file identity and
// governed totals together. It uses the reprocess conversion for every metric,
// including the distinction between absent and explicitly measured zeroes.
// The caller holds the post-process lock and has registered the previous gear.
// When preserveSport is true, the stored sport tuple and sport modifiers are
// preserved even if sport_type_is_manual is false. The parsed reference then
// stays as well, so that details a service added to the new data do not reach
// the activity when it is reprocessed.
func (db *DB) ReplaceActivityMetrics(ctx context.Context, userID, id string, data *model.ActivityData, replacedFile, preserveSport bool) error {
	file := FileTotalsFromData(data)
	if data.FileFormat != "" {
		// A stored original retains its format until the new one is linked.
		file.Origins = file.Origins.OrDefault(data.FileFormat, false)
	}

	var change TotalsChange
	err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
		if _, err := loadValueRowsForUpdate(ctx, tx, id); err != nil {
			return err
		}
		// Preserve a manual sport tuple and its modifiers (or any existing sport
		// when the caller requests preservation), and the existing commute
		// decision even when replacing the effective sport.
		snapshot := *data
		var manual bool
		var storedSport, storedSubType, parsedSport, parsedSubType *string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sport_type_is_manual, false), is_commute,
				sport_type, sub_type, parsed_sport_type, parsed_sub_type
			FROM activities WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID).Scan(&manual, &snapshot.IsCommute,
			&storedSport, &storedSubType, &parsedSport, &parsedSubType); err != nil {
			return err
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
		keepSport := manual || preserveSport
		query, args := buildActivityMetricsUpdateSQL(id, &snapshot, !keepSport)
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			return fmt.Errorf("replace parser metrics: %w", err)
		}
		// These minima can come from a fused recording and have no parser
		// equivalent. Invalidate derived rule inputs in the same commit.
		if _, err := tx.Exec(ctx, `UPDATE activities SET min_power_w=NULL, min_speed_ms=NULL,
			exclude_from_heatmap=CASE WHEN $3 THEN exclude_from_heatmap ELSE is_virtual END,
			rule_unavailable_sources=ARRAY(SELECT DISTINCT k FROM
				unnest(rule_unavailable_sources || $4::text[]) k ORDER BY k)
			WHERE id=$1 AND user_id=$2`, id, userID, keepSport, ImportRuleSources()); err != nil {
			return fmt.Errorf("invalidate replacement inputs: %w", err)
		}
		if err := setReplacedFileIdentity(ctx, tx, id, data.FileHash, data.FileFormat, data.OriginalName); err != nil {
			return err
		}
		// The incoming streams are installed by PostProcess. Do not compare
		// the new file values against the displaced stream.
		var err error
		change, err = db.ApplyActivityTotalsTx(ctx, tx, id, TotalsOptions{
			File: file, ReplacedFile: replacedFile, SkipCheck: true,
		})
		return err
	})
	if err != nil {
		return err
	}
	data.ImportPendingHash = data.FileHash
	return db.AfterTotalsChange(ctx, change)
}
