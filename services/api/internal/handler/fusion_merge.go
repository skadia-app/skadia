package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	sporttax "github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ErrAlreadyFused is returned when a FusionMerge attempt includes a source
// activity that is already a member of another merged activity. The preflight
// check inside each merge tx (after advisory-lock acquisition) rejects this
// case, which protects against concurrent merges of the same [A, B] set.
var ErrAlreadyFused = errors.New("one or more sources already belong to a fusion")

// fusionMergeResponse is the JSON body returned by FusionMerge on success.
// Warnings carries non-fatal issues (gear copy failed, title-source nil, etc.)
// that the frontend should surface to the user via toast. The field is omitted
// when empty so clients that only read "id" continue to work unchanged.
type fusionMergeResponse struct {
	ID       string   `json:"id"`
	Warnings []string `json:"warnings,omitempty"`
}

// validStreamFields mappt logische Feld-Namen auf activity_streams-Spaltennamen.
var validStreamFields = map[string]string{
	// Kern
	"hr":          "heart_rate",
	"power":       "power_w",
	"cadence":     "cadence",
	"temperature": "temperature_c",
	"gps":         "gps",
	"altitude":    "altitude_m",
	"speed":       "speed_ms",
	// Running Dynamics
	"gct":                  "ground_contact_time_ms",
	"vertical_oscillation": "vertical_oscillation_mm",
	"stance_time":          "stance_time_percent",
	"step_length":          "step_length_mm",
	"left_right_balance":   "left_right_balance",
	// Pedal Analytics
	"torque_effectiveness_l": "left_torque_effectiveness_pct",
	"torque_effectiveness_r": "right_torque_effectiveness_pct",
	"pedal_smoothness_l":     "left_pedal_smoothness_pct",
	"pedal_smoothness_r":     "right_pedal_smoothness_pct",
}

// deriveFusionMemberships builds the membership list from the merge request.
// "fuse"-literal (GPS stitching) expands to one row per source in allSources.
// Concrete source-ids produce exactly one row each.
// userID is the owner — same for merged + all sources (fusion across users is rejected upstream).
//
// Every source in allSources is guaranteed to appear in the output at least once.
// Sources that contribute no specific field receive a sentinel row with field_key="_".
// This ensures the AFTER INSERT trigger on activity_fusion_memberships fires for every
// source, which is required for recording_group_members cleanup (trigger 000313/000314).
func deriveFusionMemberships(mergedID, userID string, fieldMap map[string]string, allSources []string) []database.FusionMembership {
	out := make([]database.FusionMembership, 0, len(fieldMap)+len(allSources))
	covered := make(map[string]bool, len(allSources))
	for fieldKey, srcID := range fieldMap {
		if srcID == "fuse" {
			for _, s := range allSources {
				out = append(out, database.FusionMembership{
					MergedID: mergedID,
					SourceID: s,
					FieldKey: fieldKey,
					UserID:   userID,
				})
				covered[s] = true
			}
			continue
		}
		out = append(out, database.FusionMembership{
			MergedID: mergedID,
			SourceID: srcID,
			FieldKey: fieldKey,
			UserID:   userID,
		})
		covered[srcID] = true
	}
	for _, s := range allSources {
		if !covered[s] {
			out = append(out, database.FusionMembership{
				MergedID: mergedID,
				SourceID: s,
				FieldKey: "_",
				UserID:   userID,
			})
		}
	}
	return out
}

// loadAndVerifyActivities loads all activities in ids, checks ownership against userID,
// and returns a map of id → *model.Activity.
// On any error it writes the appropriate HTTP response and returns (nil, false).
func (h *Handler) loadAndVerifyActivities(w http.ResponseWriter, r *http.Request, userID string, ids []string) (map[string]*model.Activity, bool) {
	activities := make(map[string]*model.Activity, len(ids))
	for _, id := range ids {
		act, err := h.DB.GetActivity(r.Context(), id)
		if err != nil || act == nil {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", fmt.Sprintf("activity %s not found", id), r.URL.Path)
			return nil, false
		}
		if act.UserID != userID {
			httputil.WriteError(w, http.StatusForbidden, "Forbidden", "not your activity", r.URL.Path)
			return nil, false
		}
		activities[id] = act
	}
	return activities, true
}

// fusionFinalizeParams holds all inputs needed by finalizeFusionActivity.
type fusionFinalizeParams struct {
	// userID is the authenticated user.
	userID string
	// merged is the newly created merged activity (result of createMergedActivity).
	merged *model.Activity
	// allSourceIDs is the list of all source activity IDs from req.Sources.
	allSourceIDs []string
	// activities is the full activity map for title/gear lookups.
	activities map[string]*model.Activity
	// fieldMap maps stream fields to source IDs.
	fieldMap map[string]string
	// titleSource, if non-nil, designates the source for the title.
	titleSource *string
	// tagsMerge, if true, merges tags from all sources.
	tagsMerge bool
	// tagsSource, if non-nil, designates a single source activity whose tags
	// overwrite the merged activity's tags. Ignored when tagsMerge is true
	// (fuse wins over single-source pick).
	tagsSource *string
	// gearSource, if non-nil, designates the source for gear.
	gearSource *string
	// metadataSourceID is the source whose metadata createMergedActivity copied
	// (richest source ID). Used as default tag source.
	metadataSourceID string
	// fitLevel, if true, triggers a FIT-protocol-level merge post-commit.
	fitLevel bool
	// fitLevelTargetID is the "target" activity for fitLevelMerge (Sources[0]).
	fitLevelTargetID string
	// fitLevelSourceIDs are the extra sources for fitLevelMerge (Sources[1:]).
	fitLevelSourceIDs []string
	// auditData is marshalled JSON for the activity_edits record.
	auditData []byte
	// groupFlagsBefore holds is_group_secondary of the sources and their group
	// members before the merge changed group membership or the group primary.
	groupFlagsBefore database.RecordingGroupFlagSnapshot
}

// applyFusionTxExtras applies the shared in-transaction finalization steps to the merged activity:
// title update (step 4), gear copy (step 5), tags merge (step 6),
// RebuildActivityTrack + RebuildHeatmapData + InvalidateTerraIncognitaCache (pre-commit rebuilds),
// and audit log insert.
// Must be called before tx.Commit. Does not commit.
// Returns (warnings, totals, nil) on success; warnings is non-nil when non-fatal steps
// failed. totals are the merged activity's governed totals (distance, speeds, elevation)
// computed from the merged streams, or the metadata-source values where the streams carry
// none; the caller stores them through the totals write path once the merged activity's
// time window and memberships are final. Returns (nil, nil, err) if any fatal step fails
// (e.g. related-tables union-copy). The caller must roll back the transaction on non-nil
// error return.
func (h *Handler) applyFusionTxExtras(ctx context.Context, tx database.Querier, p fusionFinalizeParams) ([]string, *database.FileTotals, error) {
	var warnings []string

	// Step 4: Title from designated source.
	// "Source not found in activities map" is fatal — titleSource must be one of
	// the merge sources (bug in caller if missing). "Source found but title is nil"
	// is non-fatal — the user legitimately selected an auto-imported activity
	// without a title; we warn and leave the title from the metadata source.
	if p.titleSource != nil {
		if src, ok := p.activities[*p.titleSource]; !ok {
			return nil, nil, fmt.Errorf("title-source %s not found in activities map", *p.titleSource)
		} else if src.Title == nil {
			slog.Warn("fusion-merge: title-source has no title, merged activity retains metadata-source title",
				"title_source", *p.titleSource)
			warnings = append(warnings, "title-source has no title — merged activity retains its default title")
		} else {
			if _, err := tx.Exec(ctx,
				`UPDATE activities SET title = $2, has_edits = true WHERE id = $1`,
				p.merged.ID, *src.Title,
			); err != nil {
				// Non-fatal: title is user-reassignable after merge; consistent with
				// gear/tags/elevation error handling.
				slog.Warn("fusion-merge: title-source copy failed",
					"action", "fusion_merge_title_copy_nonfatal",
					"title_source", *p.titleSource, "error", err)
				warnings = append(warnings, "title copy failed — merged activity retains metadata-source title")
			}
		}
	}

	// Step 5: Gear from designated source.
	// Non-fatal: gear is user-visible but manually reassignable after merge.
	if p.gearSource != nil {
		if src, ok := p.activities[*p.gearSource]; ok {
			if src.GearID != nil {
				if w := h.copyGearIfPresent(ctx, tx, p.merged.ID, src.ID, src.GearID); w != "" {
					warnings = append(warnings, w)
				}
			} else {
				slog.Info("fusion-merge: gearSource has no gear_id set, merged activity retains metadata-source gear",
					"gear_source", *p.gearSource)
			}
		}
	}

	// Step 6: Tags — three mutually exclusive modes:
	//   1. tagsMerge=true                     → union of all sources' tags (fuse)
	//   2. tagsSource!=nil && !tagsMerge      → overwrite with tags from the designated source
	//   3. default                            → Junction-Rows aus metadata-Source kopieren
	if p.tagsMerge {
		seenTagWarns := make(map[string]bool)
		tagFailCount := 0
		for _, srcID := range p.allSourceIDs {
			tagWarns, err := fusionMergeActivityTags(ctx, tx, p.merged.ID, srcID)
			if err != nil {
				// Accumulate failures instead of emitting a separate warning per source.
				// N transient DB failures for the same root cause would otherwise produce
				// N nearly-identical entries in the response. A single summary is emitted
				// after the loop. (R4-12)
				slog.Warn("fusion-merge: merge tags failed",
					"action", "fusion_merge_tags_union_nonfatal",
					"source", srcID, "error", err)
				tagFailCount++
			}
			for _, w := range tagWarns {
				if !seenTagWarns[w] {
					seenTagWarns[w] = true
					warnings = append(warnings, w)
				}
			}
		}
		if tagFailCount > 0 {
			warnings = append(warnings, fmt.Sprintf("tags merge failed for %d source(s) — tags may be incomplete", tagFailCount))
		}
		// Recompute tags.activity_count for all tags now linked to the merged activity.
		// fusionMergeActivityTags updates per-tag counts individually but does not handle
		// the denormalized TEXT[] cache sync on the activity itself (done via SQL inside
		// fusionMergeActivityTags already). We must still update activity_count here to
		// account for the merged activity being newly linked via the tagsMerge path.
		if _, err := tx.Exec(ctx,
			`UPDATE tags SET activity_count = (
			    SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = tags.id
			 ) WHERE id IN (SELECT tag_id FROM activity_tags WHERE activity_id = $1)`,
			p.merged.ID,
		); err != nil {
			slog.Warn("fusion-merge: recompute tags.activity_count after tagsMerge failed",
				"action", "fusion_merge_tag_count_recompute_nonfatal",
				"merged_id", p.merged.ID, "error", err)
		}
	} else if p.tagsSource != nil {
		// Keep activities.tags TEXT[] AND activity_tags junction in sync, otherwise
		// tag-filter queries (which go through the junction) will not find this activity.
		if _, err := tx.Exec(ctx,
			`UPDATE activities t SET tags = s.tags, has_edits = true
			 FROM activities s WHERE t.id = $1 AND s.id = $2`,
			p.merged.ID, *p.tagsSource,
		); err != nil {
			slog.Warn("fusion-merge: set tags TEXT[] from source failed",
				"action", "fusion_merge_tags_text_array_nonfatal",
				"source", *p.tagsSource, "error", err)
			warnings = append(warnings, "tags could not be copied from the selected source")
		} else {
			// Populate junction: copy all activity_tags rows from source to merged.
			// ON CONFLICT DO NOTHING because createMergedActivity's INSERT-SELECT
			// doesn't create junction rows (activity_tags is a separate table), so
			// the junction is empty at this point — the conflict guard is defensive.
			if _, err := tx.Exec(ctx,
				`INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
				 SELECT $1, tag_id, 'merge' FROM activity_tags WHERE activity_id = $2
				 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
				p.merged.ID, *p.tagsSource,
			); err != nil {
				slog.Warn("fusion-merge: copy activity_tags junction from source failed",
					"action", "fusion_merge_tags_junction_nonfatal",
					"source", *p.tagsSource, "error", err)
				warnings = append(warnings, "tags junction copy failed — tag filters may not include this activity")
			}
			// Increment tags.activity_count for each tag now linked to the merged activity.
			if _, err := tx.Exec(ctx,
				`UPDATE tags SET activity_count = (
				    SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = tags.id
				 ) WHERE id IN (SELECT tag_id FROM activity_tags WHERE activity_id = $1)`,
				p.merged.ID,
			); err != nil {
				slog.Warn("fusion-merge: recompute tags.activity_count failed",
					"action", "fusion_merge_tag_count_recompute_nonfatal",
					"merged_id", p.merged.ID, "error", err)
			}
		}
	} else if p.metadataSourceID != "" {
		// Default: keine explizite Wahl → Junction-Rows aus metadata-Source kopieren.
		// createMergedActivity kopiert activities.tags TEXT[] per INSERT-SELECT, aber
		// activity_tags (Junction) ist eine separate Tabelle — sie muss manuell befüllt werden.
		if _, err := tx.Exec(ctx,
			`INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
			 SELECT $1, tag_id, 'merge' FROM activity_tags WHERE activity_id = $2
			 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
			p.merged.ID, p.metadataSourceID,
		); err != nil {
			slog.Warn("fusion-merge: copy default tags junction failed",
				"action", "fusion_merge_tags_junction_nonfatal",
				"merged_id", p.merged.ID, "error", err)
		} else {
			// activity_count neu berechnen: Tag war bisher an metadata-Source → count +1 (merged).
			if _, err := tx.Exec(ctx,
				`UPDATE tags SET activity_count = (
				    SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = tags.id
				 ) WHERE id IN (SELECT tag_id FROM activity_tags WHERE activity_id = $1)`,
				p.merged.ID,
			); err != nil {
				slog.Warn("fusion-merge: recompute default tags.activity_count failed",
					"action", "fusion_merge_tag_count_recompute_nonfatal",
					"merged_id", p.merged.ID, "error", err)
			}
		}
	}

	// NOTE: Track + heatmap rebuild was moved to postCommitFusionCleanup.
	// These calls run on db.Pool (not tx) and therefore cannot see rows inserted
	// inside this still-open transaction. They must execute AFTER tx.Commit().

	// Step 7a: has_gps aus tatsächlich vorhandenen Streams ableiten.
	// Muss NACH dem Stream-Merge (Steps 2/3) und VOR dem Aggregate-Recompute (Step 7b)
	// laufen, damit der Wert auf den fusionierten Streams basiert — nicht auf der
	// Metadata-Source oder dem fieldMap (der User könnte "gps" auf eine GPS-lose
	// Source gesetzt haben oder "fuse" ohne GPS in irgendeiner Source).
	if _, err := tx.Exec(ctx, `
		UPDATE activities SET has_gps = EXISTS(
			SELECT 1 FROM activity_streams
			WHERE activity_id = $1 AND lat IS NOT NULL AND lng IS NOT NULL
		) WHERE id = $1`, p.merged.ID,
	); err != nil {
		slog.Warn("fusion-merge: has_gps recompute from streams failed",
			"action", "fusion_merge_has_gps_recompute_nonfatal",
			"merged_id", p.merged.ID, "error", err)
	}

	// Step 7b: aggregates recomputed from the merged streams.
	// COALESCE(sub.X, a.X): a NULL stream value (field not in the FieldMap)
	// keeps the value copied from the metadata source. elapsed_time_s is not
	// recomputed (MAX-MIN time is the span, not the moving time); step 9
	// corrects started_at/ended_at separately. The governed totals
	// (distance, average/maximum speed, elevation gain/loss) are not written
	// here: the statement returns the stream values and the caller stores
	// them through the totals write path (fusionTotals).
	cur, err := readFusionTotalsColumns(ctx, tx, p.merged.ID, p.metadataSourceID, p.fieldMap)
	if err != nil {
		return nil, nil, fmt.Errorf("read merged totals: %w", err)
	}
	totals := cur
	aggOk := true
	if streamTotals, err := recomputeFusionAggregates(ctx, tx, p.merged.ID); err != nil {
		slog.Warn("fusion-merge: aggregate recompute from streams failed",
			"action", "fusion_merge_aggregate_recompute_nonfatal",
			"merged_id", p.merged.ID, "error", err)
		warnings = append(warnings, "aggregate recompute failed — merged activity retains metadata-source stats")
		aggOk = false
	} else {
		totals.DistanceM = coalesceF64(streamTotals.DistanceM, cur.DistanceM)
		totals.AvgSpeedMS = coalesceF64(streamTotals.AvgSpeedMS, cur.AvgSpeedMS)
		totals.MaxSpeedMS = coalesceF64(streamTotals.MaxSpeedMS, cur.MaxSpeedMS)
	}

	// Step 7b.1: elevation from the merged streams (3 m dead band) replaces
	// the metadata-source value when the streams carry altitude; otherwise
	// the metadata-source value stays. Only after a successful aggregate
	// step: either both come from the streams or neither does.
	if aggOk {
		elevGain, elevLoss, hasElevData, elevErr := h.computeElevationFromStreams(ctx, tx, p.merged.ID)
		if elevErr != nil {
			slog.Warn("fusion-merge: elevation compute failed",
				"action", "fusion_merge_elevation_compute_nonfatal",
				"merged_id", p.merged.ID, "error", elevErr)
			warnings = append(warnings, "elevation could not be computed from streams — values may be approximate")
		} else if hasElevData {
			totals.ElevationGainM, totals.ElevationLossM = &elevGain, &elevLoss
			slog.Debug("fusion-merge: elevation computed from streams",
				"activity_id", p.merged.ID, "gain_m", elevGain, "loss_m", elevLoss)
		}
	}

	// Step 7c: Phase 4b — union-copy related tables (photos, geo_tags, privacy_sections,
	// tag_removals, developer_apps, best_effort_exclusions) from all sources into merged.
	// Must run AFTER the merged activity row exists and streams are written so FK constraints hold.
	// Runs inside the same TX to keep atomicity.
	// FATAL: if any sub-operation fails (e.g. photos reassigned but geo_tags failed), the
	// TX must be rolled back — partial related-table state is worse than none at all.
	if err := copyRelatedTablesUnion(ctx, tx, p.merged.ID, p.allSourceIDs, p.metadataSourceID, p.userID); err != nil {
		return nil, nil, fmt.Errorf("related-tables union-copy: %w", err)
	}

	// Step 7d: Propagate soft-rejected lift candidates from source activities to the
	// merged activity so that the async re-enrichment pass (postCommitFusionCleanup)
	// does not resurrect candidates the user already rejected on a source activity.
	//
	// Why this is needed: re-enrichment calls InsertHeuristicCandidateIfNotRejected,
	// which suppresses any new detection whose boundaries fall within ±5 s of a
	// rejected row for the *same* activity_id. The merged activity starts with zero
	// rejected rows, so without this copy every previously-rejected lift would
	// reappear. Copying the source-activity rejected rows before commit ensures
	// the suppression guard has data to match against when the goroutine starts.
	//
	// Timestamp translation: not needed. The unified timeline preserves source
	// timestamps verbatim (insertUnifiedTimelineInto uses UNION of raw source times),
	// so started_at/ended_at from the source candidates map 1:1 into the merged
	// activity's stream range.
	//
	// segment_effort_id is set to NULL: the source's effort ID references a
	// segment_effort row owned by the source activity. The merged activity gets its
	// own segment_efforts from re-enrichment.
	//
	// Non-fatal semantics: a failure here degrades gracefully — the user may see
	// re-appeared rejected candidates after merge, but no data is lost or corrupted.
	// This must be truly non-fatal (i.e. must not abort the surrounding Postgres
	// transaction). A SQL error inside an active Postgres Tx sets the entire Tx to
	// "aborted" and all subsequent statements fail with
	// "current transaction is aborted". We use a SAVEPOINT to isolate any failure so
	// the rest of the Tx (including the mandatory audit-log INSERT) can still proceed.
	{
		// Count eligible source rows first so we can detect the ON CONFLICT DO NOTHING
		// silent-drop case (F28: two sources with identical started_at but different
		// ended_at — only one row survives the UNIQUE constraint).
		//
		// TODO(F28-same-start): if this warning fires in practice we should add a
		// follow-up INSERT with a +1 s offset for the dropped rows so the ±5 s
		// suppression window still catches both. Tracked as an architecture decision
		// rather than an inline fix — the identical-started_at case requires knowledge
		// of which source window should take precedence.
		var sourceCount int64
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM activity_lift_candidates alc
			JOIN activities a ON a.id = alc.activity_id
			WHERE alc.activity_id = ANY($1)
			  AND alc.rejected_by_user = true
			  AND a.user_id = $2
		`, p.allSourceIDs, p.userID).Scan(&sourceCount); err != nil {
			slog.Warn("fusion-merge: could not count source soft-rejected lift candidates",
				"action", "fusion_merge_lift_soft_reject_count_nonfatal",
				"merged_id", p.merged.ID, "error", err)
			// Non-fatal — proceed without the count check.
			sourceCount = -1
		}

		if _, err := tx.Exec(ctx, "SAVEPOINT lift_reject_copy"); err != nil {
			// SAVEPOINT itself failed — extremely unusual (e.g. nested Tx not supported).
			// Log and skip the copy entirely rather than risk aborting the outer Tx.
			slog.Warn("fusion-merge: SAVEPOINT lift_reject_copy failed, skipping soft-rejected candidate copy",
				"action", "fusion_merge_lift_soft_reject_savepoint_failed",
				"merged_id", p.merged.ID, "error", err)
			warnings = append(warnings, "soft-rejected lift candidates could not be copied — previously rejected lifts may reappear after merge")
		} else {
			tag, insertErr := tx.Exec(ctx, `
				INSERT INTO activity_lift_candidates
					(activity_id, started_at, ended_at, duration_s, ascent_m, descent_m,
					 distance_m, confidence, confirmed, source, rejected_by_user, segment_effort_id)
				SELECT
					$1,
					alc.started_at,
					alc.ended_at,
					alc.duration_s,
					alc.ascent_m,
					alc.descent_m,
					alc.distance_m,
					alc.confidence,
					false,
					alc.source,
					true,
					NULL
				FROM activity_lift_candidates alc
				JOIN activities a ON a.id = alc.activity_id
				WHERE alc.activity_id = ANY($2)
				  AND alc.rejected_by_user = true
				  AND a.user_id = $3
				ON CONFLICT (activity_id, started_at) DO NOTHING
			`, p.merged.ID, p.allSourceIDs, p.userID)
			if insertErr != nil {
				// Roll back only the candidate copy; the outer Tx remains valid.
				if rbErr := func() error {
					_, e := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT lift_reject_copy")
					return e
				}(); rbErr != nil {
					// ROLLBACK TO SAVEPOINT failed — outer Tx is now in an unknown state.
					// Propagate as fatal so the caller rolls back the whole merge.
					return nil, nil, fmt.Errorf("ROLLBACK TO SAVEPOINT lift_reject_copy after copy failure: %w (original: %v)", rbErr, insertErr)
				}
				slog.Warn("fusion-merge: copy source soft-rejected lift candidates failed, rolled back to savepoint",
					"action", "fusion_merge_lift_soft_reject_copy_nonfatal",
					"merged_id", p.merged.ID, "error", insertErr)
				warnings = append(warnings, "soft-rejected lift candidates could not be copied — previously rejected lifts may reappear after merge")
			} else {
				// INSERT succeeded — release the savepoint and check for silent drops.
				if _, relErr := tx.Exec(ctx, "RELEASE SAVEPOINT lift_reject_copy"); relErr != nil {
					slog.Warn("fusion-merge: RELEASE SAVEPOINT lift_reject_copy failed",
						"action", "fusion_merge_lift_soft_reject_release_nonfatal",
						"merged_id", p.merged.ID, "error", relErr)
				}
				inserted := tag.RowsAffected()
				if sourceCount >= 0 && inserted < sourceCount {
					// Some source rows were silently dropped by ON CONFLICT DO NOTHING.
					// The most likely cause: two sources share an identical started_at
					// (different ended_at) — the UNIQUE(activity_id, started_at) constraint
					// keeps only the first row. The suppression window (±5 s) will still
					// cover the dropped candidate in most cases, but precision may be lost.
					slog.Warn("fusion-merge: soft-rejected lift candidate copy: ON CONFLICT dropped rows",
						"action", "fusion_merge_lift_soft_reject_copy_conflict_drop",
						"merged_id", p.merged.ID,
						"source_count", sourceCount,
						"inserted", inserted,
						"dropped", sourceCount-inserted)
				}
			}
		}
	}

	// Audit log (inside transaction).
	// FATAL: the audit record is required for GDPR accountability. A failed INSERT
	// here would commit the merge without any audit trail, breaking the export/import
	// round-trip (postCommitFusionCleanup reads the latest audit record to populate
	// the sidecar). Roll back the entire merge rather than silently lose the record.
	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
		 VALUES ($1, $2, 'fusion_merge', $3)`,
		p.merged.ID, p.userID, p.auditData,
	); err != nil {
		return nil, nil, fmt.Errorf("audit record insert: %w", err)
	}

	return warnings, &totals, nil
}

// readFusionTotalsColumns returns the governed totals the merged activity
// starts from: those copied from the metadata source, with the totals of
// each FieldMap field (fieldMapTotals) taken from the source chosen for it
// when that is neither the metadata source nor "fuse". They are written
// only through the totals write path. Fused totals count as
// parser_derived: they are not a device's session values but derived from
// the merged streams.
func readFusionTotalsColumns(ctx context.Context, q database.Querier, mergedID, metadataSourceID string, fieldMap map[string]string) (database.FileTotals, error) {
	ft := database.FileTotals{
		Origins: model.TotalsOrigins{
			Distance:   model.OriginParserDerived,
			Elevation:  model.OriginParserDerived,
			MovingTime: model.OriginParserDerived,
		},
		Only: []valuecheck.Metric{valuecheck.MetricDistance, valuecheck.MetricElevation},
	}
	const totalsSQL = `
		SELECT distance_m, avg_speed_ms, max_speed_ms, elevation_gain_m, elevation_loss_m
		FROM activities WHERE id = $1`
	if err := q.QueryRow(ctx, totalsSQL, mergedID).Scan(
		&ft.DistanceM, &ft.AvgSpeedMS, &ft.MaxSpeedMS, &ft.ElevationGainM, &ft.ElevationLossM); err != nil {
		return ft, err
	}
	for field, sourceID := range fieldMap {
		fields, ok := fieldMapTotals[field]
		if !ok || sourceID == metadataSourceID || sourceID == "fuse" {
			continue
		}
		var src database.FileTotals
		if err := q.QueryRow(ctx, totalsSQL, sourceID).Scan(
			&src.DistanceM, &src.AvgSpeedMS, &src.MaxSpeedMS, &src.ElevationGainM, &src.ElevationLossM); err != nil {
			return ft, fmt.Errorf("read %s totals of source %s: %w", field, sourceID, err)
		}
		dst, from := fields(&ft), fields(&src)
		for i := range dst {
			*dst[i] = *from[i]
		}
	}
	return ft, nil
}

// recomputeFusionAggregates writes the non-governed aggregates of the merged
// activity from its merged streams and returns the stream distance and
// speeds (nil where the streams carry none). The governed totals go through
// the totals write path instead.
func recomputeFusionAggregates(ctx context.Context, q database.Querier, mergedID string) (database.FileTotals, error) {
	var ft database.FileTotals
	rows, err := q.Query(ctx, `
		UPDATE activities a SET
			min_speed_ms          = COALESCE(sub.min_speed, a.min_speed_ms),
			avg_heart_rate        = COALESCE(sub.avg_hr,    a.avg_heart_rate),
			max_heart_rate        = COALESCE(sub.max_hr,    a.max_heart_rate),
			min_heart_rate        = COALESCE(sub.min_hr,    a.min_heart_rate),
			avg_power_w           = COALESCE(sub.avg_pw,    a.avg_power_w),
			max_power_w           = COALESCE(sub.max_pw,    a.max_power_w),
			min_power_w           = COALESCE(sub.min_pw,    a.min_power_w),
			avg_cadence           = COALESCE(sub.avg_cad,   a.avg_cadence),
			max_cadence           = COALESCE(sub.max_cad,   a.max_cadence),
			avg_temperature_c     = COALESCE(sub.avg_temp,  a.avg_temperature_c),
			min_temperature_c     = COALESCE(sub.min_temp,  a.min_temperature_c),
			max_temperature_c     = COALESCE(sub.max_temp,  a.max_temperature_c),
			avg_altitude_m        = COALESCE(sub.avg_alt,   a.avg_altitude_m),
			max_elevation_m       = COALESCE(sub.max_alt,   a.max_elevation_m),
			min_elevation_m       = COALESCE(sub.min_alt,   a.min_elevation_m)
		FROM (
			SELECT
				MAX(distance_m)::double precision                            AS max_dist,
				AVG(speed_ms) FILTER (WHERE speed_ms IS NOT NULL)::real      AS avg_speed,
				MAX(speed_ms)                                                AS max_speed,
				MIN(speed_ms) FILTER (WHERE speed_ms > 0)                    AS min_speed,
				AVG(heart_rate) FILTER (WHERE heart_rate IS NOT NULL)::int   AS avg_hr,
				MAX(heart_rate)                                              AS max_hr,
				MIN(heart_rate) FILTER (WHERE heart_rate > 0)                AS min_hr,
				AVG(power_w) FILTER (WHERE power_w IS NOT NULL)::int         AS avg_pw,
				MAX(power_w)                                                 AS max_pw,
				MIN(power_w) FILTER (WHERE power_w > 0)                      AS min_pw,
				AVG(cadence) FILTER (WHERE cadence IS NOT NULL)::int         AS avg_cad,
				MAX(cadence)                                                 AS max_cad,
				AVG(temperature_c) FILTER (WHERE temperature_c IS NOT NULL)::real AS avg_temp,
				MIN(temperature_c) FILTER (WHERE temperature_c IS NOT NULL)   AS min_temp,
				MAX(temperature_c) FILTER (WHERE temperature_c IS NOT NULL)   AS max_temp,
				AVG(altitude_m) FILTER (WHERE altitude_m IS NOT NULL)::real   AS avg_alt,
				MAX(altitude_m)    FILTER (WHERE altitude_m IS NOT NULL)      AS max_alt,
				MIN(altitude_m)    FILTER (WHERE altitude_m IS NOT NULL)      AS min_alt
			FROM activity_streams WHERE activity_id = $1
		) sub
		WHERE a.id = $1
		RETURNING sub.max_dist, sub.avg_speed::double precision, sub.max_speed::double precision`,
		mergedID,
	)
	if err != nil {
		return ft, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return ft, err
		}
		return ft, fmt.Errorf("merged activity %s not found", mergedID)
	}
	if err := rows.Scan(&ft.DistanceM, &ft.AvgSpeedMS, &ft.MaxSpeedMS); err != nil {
		return ft, err
	}
	rows.Close()
	return ft, rows.Err()
}

// applyFusionTotals stores the merged activity's totals through the totals
// write path: it carries the GPS source's distance decision over
// (gpsSourceID is empty for fused GPS) and re-evaluates the merged
// activity on its own stream. It must run after the time window (step 9),
// the memberships (step 9b) and the group integration, so the check sees
// the final window, the fused sources are not taken for multisport
// children and group siblings are current.
func (h *Handler) applyFusionTotals(ctx context.Context, tx pgx.Tx, mergedID, gpsSourceID string, totals *database.FileTotals) (database.TotalsChange, error) {
	if gpsSourceID != "" {
		if _, err := database.CarryOverDistanceDecisionTx(ctx, tx, gpsSourceID, mergedID); err != nil {
			return database.TotalsChange{}, fmt.Errorf("carry over distance decision: %w", err)
		}
	}
	return h.DB.ApplyActivityTotalsTx(ctx, tx, mergedID, database.TotalsOptions{File: totals})
}

func coalesceF64(a, b *float64) *float64 {
	if a != nil {
		return a
	}
	return b
}

// postCommitFusionCleanup runs the shared post-commit steps for a newly merged
// activity: track/heatmap rebuild, FIT-level merge (if requested), sidecar
// .meta write, recording-group flag refresh, fusion candidate cache cleanup,
// best efforts, segment efforts, and re-enrichment.
//
// Per-activity steps run in bounded phases under AcquireActivityPostProcessLock
// for p.merged.ID so RevertFusion or DeleteActivity can preempt between phases
// without waiting for the entire enrichment pipeline. Cross-activity steps
// (recording-group refresh and source candidate cleanup) always run once
// outside p.merged.ID's lock, even when the merged activity was already deleted.
func (h *Handler) postCommitFusionCleanup(ctx context.Context, p fusionFinalizeParams) {
	cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	var crossOnce sync.Once
	runCrossActivityCleanup := func() {
		crossOnce.Do(func() {
			crossCtx, crossCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer crossCancel()
			if err := h.DB.RefreshRecordingGroupFlagChanges(crossCtx, p.groupFlagsBefore); err != nil {
				slog.Warn("fusion-merge: refresh group gear and heatmap failed", "merged_id", p.merged.ID, "error", err)
			}
			for _, id := range p.allSourceIDs {
				if err := h.DB.DeleteFusionCandidatesForActivity(crossCtx, id); err != nil {
					slog.Warn("fusion-merge: delete cached candidates failed", "id", id, "error", err)
				}
			}
		})
	}
	defer runCrossActivityCleanup()

	// Phase 1: track, heatmap, FIT-level merge, and .meta sidecar.
	proceed := func() bool {
		unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(cleanupCtx, p.merged.ID)
		if lockErr != nil {
			if cleanupCtx.Err() == nil {
				slog.Warn("fusion-merge: acquire postprocess lock failed, skipping post-commit cleanup",
					"id", p.merged.ID, "error", lockErr)
			}
			return false
		}
		defer unlockPostProcess()

		freshMerged, freshErr := h.DB.GetActivity(cleanupCtx, p.merged.ID)
		if freshErr != nil {
			if cleanupCtx.Err() == nil {
				slog.Warn("fusion-merge: reload merged activity failed, skipping post-commit cleanup",
					"id", p.merged.ID, "error", freshErr)
			}
			return false
		}
		if freshMerged == nil {
			slog.Debug("fusion-merge: post-commit cleanup skipped, merged activity already deleted",
				"id", p.merged.ID)
			return false
		}

		// Rebuild track + heatmap AFTER commit — only now can db.Pool see the new
		// merged activity and its streams. EnsureActivityTrack is used because
		// RebuildActivityTrack only UPDATEs an existing row (which doesn't exist yet).
		if freshMerged.HasGPS {
			if err := h.DB.EnsureActivityTrack(cleanupCtx, p.merged.ID); err != nil {
				if cleanupCtx.Err() == nil {
					slog.Warn("fusion-merge: ensure track failed", "error", err)
				}
			}
			if cleanupCtx.Err() != nil {
				return false
			}
			if !freshMerged.ExcludeFromHeatmap {
				if err := h.DB.RebuildHeatmapData(cleanupCtx, p.merged.ID); err != nil {
					if cleanupCtx.Err() == nil {
						slog.Warn("fusion-merge: rebuild heatmap failed", "error", err)
					}
				}
			}
			if cleanupCtx.Err() != nil {
				return false
			}
			h.DB.InvalidateTerraIncognitaCache(cleanupCtx, p.userID)
		}

		// FIT-level merge (non-DB, after commit, non-fatal).
		if p.fitLevel && p.fitLevelTargetID != "" {
			if err := h.fitLevelMerge(cleanupCtx, p.userID, p.fitLevelTargetID, p.merged.ID, p.fitLevelSourceIDs, p.fieldMap, p.activities, freshMerged); err != nil {
				slog.Error("fusion-merge: FIT-level merge failed", "target", p.merged.ID, "error", err)
			} else {
				slog.Info("fusion-merge: FIT-level merge completed", "target", p.merged.ID)
				if reloaded, reloadErr := h.DB.GetActivity(cleanupCtx, p.merged.ID); reloadErr == nil && reloaded != nil {
					freshMerged = reloaded
				} else {
					slog.Warn("fusion-merge: reload merged activity after fitLevelMerge failed, sidecar may use stale file_id",
						"id", p.merged.ID, "error", reloadErr)
				}
			}
		}

		h.writeFusionMeta(cleanupCtx, freshMerged)
		return true
	}()

	// Run cross-activity repairs promptly after Phase 1 (outside mergedID's lock)
	// before slower best-effort, segment, and enrichment steps.
	runCrossActivityCleanup()
	if !proceed || cleanupCtx.Err() != nil {
		return
	}

	// Phase 2a: best efforts and segment efforts under a fresh lock window.
	proceed = func() bool {
		unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(cleanupCtx, p.merged.ID)
		if lockErr != nil {
			if cleanupCtx.Err() == nil {
				slog.Warn("fusion-merge: acquire postprocess lock for efforts failed", "id", p.merged.ID, "error", lockErr)
			}
			return false
		}
		defer unlockPostProcess()

		act, err := h.DB.GetActivity(cleanupCtx, p.merged.ID)
		if err != nil {
			slog.Warn("fusion-merge: reload merged activity for efforts failed", "id", p.merged.ID, "error", err)
			return false
		}
		if act == nil {
			return false
		}

		if h.BestEfforts != nil {
			info, err := h.DB.GetBestEffortActivityInfo(cleanupCtx, p.merged.ID)
			if err != nil {
				slog.Warn("fusion-merge: get best effort info failed", "id", p.merged.ID, "error", err)
			} else if info != nil {
				stream, _, err := h.DB.GetEffectiveStreamPoints(cleanupCtx, p.merged.ID)
				if err != nil {
					slog.Warn("fusion-merge: get stream points for best efforts failed", "id", p.merged.ID, "error", err)
				} else if _, err := h.BestEfforts.ComputeForActivity(cleanupCtx, *info, stream); err != nil {
					slog.Warn("fusion-merge: compute best efforts failed", "id", p.merged.ID, "error", err)
				}
			}
		}

		if err := h.RecomputeEffortsForActivity(cleanupCtx, p.merged.ID, p.userID); err != nil {
			slog.Warn("fusion-merge: segment effort recompute failed",
				"activity_id", p.merged.ID, "err", err)
		}
		return true
	}()
	if !proceed || cleanupCtx.Err() != nil {
		return
	}

	// Phase 2b: Stage-1 + geo + stream + track-analysis enrichment (non-fatal).
	// RunStage1 with skipGeo=false runs scalar enrichment, geo enrichment (for
	// GPS activities), stream enrichment, and track analysis.
	func() {
		unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(cleanupCtx, p.merged.ID)
		if lockErr != nil {
			if cleanupCtx.Err() == nil {
				slog.Warn("fusion-merge: acquire postprocess lock for re-enrich failed", "id", p.merged.ID, "error", lockErr)
			}
			return
		}
		defer unlockPostProcess()

		act, err := h.DB.GetActivity(cleanupCtx, p.merged.ID)
		if err != nil {
			slog.Warn("fusion-merge: re-enrich: reload merged activity failed", "id", p.merged.ID, "error", err)
			return
		}
		if act == nil {
			return
		}

		var gr routing.GraphReader
		if h.GraphManager != nil {
			gr = h.GraphManager.Reader()
		}
		data := &model.ActivityData{
			SportType:  act.SportType,
			SubType:    derefString(act.SubType),
			StartedAt:  act.StartedAt,
			IsElectric: act.IsElectric,
			IsVirtual:  act.IsVirtual,
			IsIndoor:   act.IsIndoor,
			HasGPS:     act.HasGPS,
		}
		if act.EndedAt != nil {
			data.EndedAt = *act.EndedAt
		}
		if act.ElapsedTimeS != nil {
			data.ElapsedTimeS = *act.ElapsedTimeS
		}
		if act.MovingTimeS != nil {
			data.MovingTimeS = *act.MovingTimeS
		}
		if act.DistanceM != nil {
			data.DistanceM = *act.DistanceM
		}
		if act.ElevationGainM != nil {
			data.ElevationGainM = *act.ElevationGainM
		}
		if act.ElevationLossM != nil {
			data.ElevationLossM = *act.ElevationLossM
		}
		if act.MinElevationM != nil {
			data.MinElevationM = *act.MinElevationM
		}
		if act.MaxElevationM != nil {
			data.MaxElevationM = *act.MaxElevationM
		}
		if act.AvgSpeedMS != nil {
			data.AvgSpeedMS = *act.AvgSpeedMS
		}
		if act.MaxSpeedMS != nil {
			data.MaxSpeedMS = *act.MaxSpeedMS
		}
		if act.AvgHeartRate != nil {
			data.AvgHeartRate = *act.AvgHeartRate
		}
		if act.MaxHeartRate != nil {
			data.MaxHeartRate = *act.MaxHeartRate
		}
		if act.AvgPowerW != nil {
			data.AvgPowerW = *act.AvgPowerW
		}
		if act.MaxPowerW != nil {
			data.MaxPowerW = *act.MaxPowerW
		}
		if act.NormalizedPowerW != nil {
			data.NormalizedPowerW = *act.NormalizedPowerW
		}
		if act.StartLat != nil {
			data.StartLat = *act.StartLat
		} else if act.LocationLat != nil {
			data.StartLat = *act.LocationLat
		}
		if act.StartLon != nil {
			data.StartLng = *act.StartLon
		} else if act.LocationLng != nil {
			data.StartLng = *act.LocationLng
		}
		if act.EndLat != nil {
			data.EndLat = *act.EndLat
		}
		if act.EndLon != nil {
			data.EndLng = *act.EndLon
		}
		if err := h.runFusionEnrichment(cleanupCtx, p.userID, p.merged.ID, data, gr); err != nil {
			slog.Warn("fusion-merge: enrichment and rules", "id", p.merged.ID, "error", err)
		}
	}()
}

// The post-commit owner holds the activity lock across weather and rules.
// Keep failed weather unavailable while allowing independent rules to run.
func (h *Handler) runFusionEnrichment(ctx context.Context, userID, id string, data *model.ActivityData, gr routing.GraphReader) error {
	// A failed weather marker must leave the activity pending for another attempt.
	tag, err := h.DB.Pool.Exec(ctx, `UPDATE activities SET enrichment_status='running',
		rule_unavailable_sources=ARRAY(SELECT DISTINCT k FROM
			unnest(rule_unavailable_sources || ARRAY['weather']) k ORDER BY k)
		WHERE user_id=$1 AND id=$2 AND enrichment_status='pending'`, userID, id)
	if err != nil {
		return fmt.Errorf("claim fusion enrichment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if err := enrichment.RunFusionStage1(ctx, h.DB, userID, id, data, gr, h.Stage1Deps); err != nil {
		return err
	}
	weatherErr := enrichment.RefreshImportWeather(ctx, h.DB, userID, id, data, h.Stage1Deps)
	if weatherErr == nil {
		if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, id, false, "weather"); err != nil {
			return err
		}
	}
	allRules, err := h.DB.ListRules(ctx, userID)
	if err != nil {
		return errors.Join(weatherErr, err)
	}
	changed, applyErr := h.applyRulesAndReconcile(ctx, id, userID, allRules, automation.Enriched,
		automation.ApplyOptions{}, activitysync.ReconcileOptions{SyncBestEfforts: true, SkipSidecar: true})
	if changed {
		publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		fresh, err := h.DB.GetActivity(publish, id)
		if err != nil {
			return errors.Join(weatherErr, applyErr, err)
		}
		if fresh != nil && fresh.UserID == userID {
			h.writeFusionMeta(publish, fresh)
		}
	}
	return errors.Join(weatherErr, applyErr)
}

func (h *Handler) writeFusionMeta(cleanupCtx context.Context, freshMerged *model.Activity) {
	if h.ShadowFS == nil {
		return
	}
	// Write .meta companion for merged activity (ShadowFS).
	memberships, _ := h.DB.GetFusionMembershipsForMerged(cleanupCtx, freshMerged.ID)
	sourceIDs := make([]string, len(memberships))
	for i, m := range memberships {
		sourceIDs[i] = m.SourceID
	}
	var titles map[string]string
	if len(sourceIDs) > 0 {
		var titlesErr error
		titles, titlesErr = h.DB.GetActivityTitles(cleanupCtx, sourceIDs)
		if titlesErr != nil {
			slog.Warn("post-commit: batch titles failed — sidecar will omit titles",
				"action", "sidecar_titles_partial",
				"merged_id", freshMerged.ID,
				"error", titlesErr)
			titles = map[string]string{}
		}
	} else {
		titles = map[string]string{}
	}
	snapshots := make([]sidecar.FusionMemberSnapshot, len(memberships))
	for i, m := range memberships {
		snapshots[i] = sidecar.FusionMemberSnapshot{
			SourceID:    m.SourceID,
			SourceTitle: titles[m.SourceID],
			FieldKey:    m.FieldKey,
		}
	}
	editData, _ := h.DB.GetLatestEditData(cleanupCtx, freshMerged.ID, "fusion_merge")
	meta := sidecar.GenerateMetaFusion(freshMerged.ID, freshMerged, snapshots, editData)
	sidecar.WriteMetaCompanionFor(cleanupCtx, h.ShadowFS, h.DB, freshMerged.UserID, freshMerged.ID, freshMerged.FileID, meta)
}

// fusionMergeStreamColumn kopiert eine einzelne Stream-Spalte von sourceID → tempName.
// tempName ist die TEMP TABLE (kein Hypertable), UPDATE funktioniert zuverlässig.
// s liest aus activity_streams (kann compressed sein) → nur JOIN/SELECT, kein UPDATE dort.
func fusionMergeStreamColumn(ctx context.Context, q database.Querier, tempName, sourceID, column string) error {
	query := fmt.Sprintf(`
		UPDATE %s t
		SET %s = s.%s
		FROM (
			SELECT DISTINCT ON (time) time, %s
			FROM activity_streams
			WHERE activity_id = $1
			  AND %s IS NOT NULL
			ORDER BY time, %s DESC
		) s
		WHERE t.time = s.time`,
		tempName, column, column, column, column, column)
	_, err := q.Exec(ctx, query, sourceID)
	return err
}

// fusionMergeGPSFromSource kopiert lat/lng von sourceID → tempName (timestamp-matched).
// tempName ist die TEMP TABLE (kein Hypertable), UPDATE funktioniert zuverlässig.
// s liest aus activity_streams (kann compressed sein) → nur JOIN/SELECT, kein UPDATE dort.
func fusionMergeGPSFromSource(ctx context.Context, q database.Querier, tempName, sourceID string) error {
	// Copy the whole GPS package (position + derived metrics) in one UPDATE.
	// Without distance_m/speed_ms/altitude_m the merged activity's stream chart has
	// no x-axis (all points collapse at distance=0) and no speed/pace curve.
	// altitude_m is included here even though it has its own FieldMap key — the
	// separate "altitude" overlay runs afterwards and overwrites this value when
	// the user picked a different source for altitude.
	_, err := q.Exec(ctx, fmt.Sprintf(`
		UPDATE %s t
		SET lat            = s.lat,
		    lng            = s.lng,
		    altitude_m     = COALESCE(s.altitude_m,     t.altitude_m),
		    distance_m     = COALESCE(s.distance_m,     t.distance_m),
		    speed_ms       = COALESCE(s.speed_ms,       t.speed_ms),
		    gps_accuracy_m = COALESCE(s.gps_accuracy_m, t.gps_accuracy_m),
		    heading        = COALESCE(s.heading,        t.heading)
		FROM (
			SELECT DISTINCT ON (time)
			       time, lat, lng, altitude_m, distance_m, speed_ms, gps_accuracy_m, heading
			FROM activity_streams
			WHERE activity_id = $1
			  AND lat IS NOT NULL
			  AND lng IS NOT NULL
			ORDER BY time,
			         altitude_m DESC NULLS LAST,
			         distance_m DESC NULLS LAST,
			         speed_ms DESC NULLS LAST,
			         gps_accuracy_m ASC NULLS LAST,
			         heading DESC NULLS LAST,
			         lat, lng
		) s
		WHERE t.time = s.time`, tempName),
		sourceID)
	return err
}

// fusionMergeActivityTags copies all tag associations from sourceID to targetID
// using the provided Querier (pool or transaction).
// Returns (warnings, nil) on partial failure (inner-loop INSERT or TEXT[] sync errors).
// Returns (nil, err) only on fatal query errors (SELECT or row-scan).
func fusionMergeActivityTags(ctx context.Context, q database.Querier, targetID, sourceID string) ([]string, error) {
	// Get all tag IDs from source.
	rows, err := q.Query(ctx,
		`SELECT tag_id FROM activity_tags WHERE activity_id = $1`, sourceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tagIDs []string
	for rows.Next() {
		var tagID string
		if err := rows.Scan(&tagID); err != nil {
			return nil, err
		}
		tagIDs = append(tagIDs, tagID)
	}
	rows.Close()

	if len(tagIDs) == 0 {
		return nil, nil
	}

	var warnings []string

	// Link each tag to target (ON CONFLICT DO NOTHING to skip existing links).
	for _, tagID := range tagIDs {
		if _, err := q.Exec(ctx,
			`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'merge')
			 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
			targetID, tagID,
		); err != nil {
			slog.Warn("fusion-merge: link tag failed", "tag_id", tagID, "error", err)
			warnings = append(warnings, fmt.Sprintf("tag %s could not be linked — may be missing from merged activity", tagID))
		}
		// Update denormalized activity_count.
		q.Exec(ctx, //nolint:errcheck
			`UPDATE tags
			 SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = $1)
			 WHERE id = $1`,
			tagID,
		)
	}

	// Sync the denormalized tags TEXT[] cache on the target.
	if _, err := q.Exec(ctx, `
		UPDATE activities a
		SET tags = COALESCE(
			ARRAY(
				SELECT DISTINCT t.name
				FROM activity_tags at_join
				JOIN tags t ON t.id = at_join.tag_id
				WHERE at_join.activity_id = a.id
			), '{}'::TEXT[]
		)
		WHERE a.id = $1`, targetID,
	); err != nil {
		slog.Warn("fusion-merge: sync tags TEXT[] cache failed", "target_id", targetID, "error", err)
		warnings = append(warnings, "tags text-array cache could not be synced — tag display may be stale")
	}
	return warnings, nil
}

// copyGearIfPresent copies the gear from a source activity to the merged activity
// by upserting the merged activity's primary aga row. Also flips has_edits=true.
// Non-fatal: gear is user-visible but can be reassigned manually after merge.
// The guard on gearID prevents an unnecessary write when the source has no gear set.
// Returns a non-empty warning string if the copy failed; returns "" on success.
func (h *Handler) copyGearIfPresent(ctx context.Context, tx database.Querier, mergedID, srcID string, gearID *string) string {
	if gearID == nil || *gearID == "" {
		return ""
	}
	if err := database.SetPrimaryGearForActivityTx(ctx, tx, mergedID, *gearID, "fusion"); err != nil {
		slog.Warn("fusion-merge: gear copy failed",
			"action", "fusion_merge_gear_copy_nonfatal",
			"merged_id", mergedID,
			"src", srcID,
			"error", err)
		return "gear could not be copied — please reassign it manually after merge"
	}
	if _, err := tx.Exec(ctx,
		`UPDATE activities SET has_edits = true WHERE id = $1`,
		mergedID,
	); err != nil {
		slog.Warn("fusion-merge: has_edits flip after gear copy failed",
			"merged_id", mergedID,
			"src", srcID,
			"error", err)
		return "gear could not be copied — please reassign it manually after merge"
	}
	return ""
}

// ─── Phase 4b: Related-Tables Union-Copy ──────────────────────────────────────

// allowedRelatedTables is the exhaustive set of table names that may be used as SQL
// identifiers in copyRelatedTableSingle and copyRelatedTableUnion. Both functions
// format tableName into a TEMP TABLE DDL via fmt.Sprintf; a closed allow-list provides
// defense-in-depth against accidental SQL injection if the call path ever changes to
// accept user-supplied table names.
var allowedRelatedTables = map[string]struct{}{
	"activity_photos":           {},
	"activity_geo_tags":         {},
	"activity_privacy_sections": {},
	"activity_tag_removals":     {},
	"activity_developer_apps":   {},
	"best_effort_exclusions":    {},
}

// copyRelatedTablesUnion union-copies all Phase 4b related tables from source activities
// into the merged activity inside the same transaction. Must be called while the merged
// activity row already exists (FK constraint on activity_id).
//
// Table strategies:
//   - activity_photos            → reassign (UPDATE activity_id to mergedID); see note below
//   - activity_geo_tags          → union, dedup by (activity_id, osm_type, osm_id) WHERE osm_id IS NOT NULL
//   - activity_privacy_sections  → union, no dedup (duplicates harmless for privacy masking)
//   - activity_tag_removals      → union, dedup by PK (activity_id, tag_id)
//   - activity_developer_apps    → metadata-source-wins, then union fallback
//   - best_effort_exclusions     → metadata-source-wins only (user preference, not union)
//
// Photos strategy note: activity_photos has a user-level unique constraint on
// (user_id, file_hash) WHERE file_hash IS NOT NULL. This prevents INSERT-based
// copying because the source rows (with the same user_id + file_hash) already
// occupy the unique slot. We therefore reassign the existing photo rows to the merged
// activity via UPDATE instead of copying. Sources are hidden (parent_id) after merge,
// so the photos remain accessible through the merged activity.
func copyRelatedTablesUnion(ctx context.Context, tx database.Querier, mergedID string, sources []string, metadataSourceID string, userID string) error {
	// Defensive: mergedID is used in SQL identifier construction (TEMP TABLE names).
	// Validate it is a well-formed UUID before any formatting to prevent SQL injection
	// if the call path ever changes to accept external input.
	if _, err := uuid.Parse(mergedID); err != nil {
		return fmt.Errorf("copyRelatedTablesUnion: mergedID not a valid UUID: %w", err)
	}

	// Photos: reassign (UPDATE activity_id) rather than copy — see strategy note above.
	// COALESCE preserves the original source_activity_id if a photo was already reassigned
	// during a previous fusion (transitive). RevertFusion uses source_activity_id to restore
	// activity_id before DeleteActivity triggers CASCADE — preventing data loss.
	// user_id filter: defense-in-depth — only reassign photos owned by the same user,
	// preventing cross-user data bleed if source IDs are ever supplied from untrusted input.
	if _, err := tx.Exec(ctx,
		`UPDATE activity_photos
		 SET activity_id = $1,
		     source_activity_id = COALESCE(source_activity_id, activity_id)
		 WHERE activity_id = ANY($2) AND user_id = $3`,
		mergedID, sources, userID,
	); err != nil {
		return fmt.Errorf("activity_photos reassign: %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_geo_tags",
		`ON CONFLICT (activity_id, osm_type, osm_id) WHERE osm_id IS NOT NULL DO NOTHING`); err != nil {
		return fmt.Errorf("activity_geo_tags: %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_privacy_sections",
		``); err != nil {
		return fmt.Errorf("activity_privacy_sections: %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_tag_removals",
		`ON CONFLICT (activity_id, tag_id) DO NOTHING`); err != nil {
		return fmt.Errorf("activity_tag_removals: %w", err)
	}

	// Metadata-source-wins tables: seed from metadataSource first, then union remainder.
	// The first INSERT claims all rows that might conflict; subsequent union INSERT DO NOTHINGs.
	if err := copyRelatedTableSingle(ctx, tx, mergedID, metadataSourceID, "activity_developer_apps",
		`ON CONFLICT (activity_id, application_id) DO NOTHING`); err != nil {
		return fmt.Errorf("activity_developer_apps (metadata-source seed): %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_developer_apps",
		`ON CONFLICT (activity_id, application_id) DO NOTHING`); err != nil {
		return fmt.Errorf("activity_developer_apps (union fallback): %w", err)
	}

	// best_effort_exclusions: metadata-source-wins only — user explicitly excluded an effort
	// from that source; don't blindly import exclusions from other sources.
	if err := copyRelatedTableSingle(ctx, tx, mergedID, metadataSourceID, "best_effort_exclusions",
		`ON CONFLICT DO NOTHING`); err != nil {
		return fmt.Errorf("best_effort_exclusions: %w", err)
	}

	return nil
}

// copyRelatedTableUnion copies rows from all source activities into mergedID using a
// TEMP TABLE as staging area. The temp table is session-scoped and dropped ON COMMIT.
// The UUID suffix derived from mergedID ensures no collision across parallel merge TXs.
//
// Steps:
//  1. CREATE TEMP TABLE (LIKE source INCLUDING ...) — schema-drift safe.
//  2. INSERT INTO temp from all sources (WHERE activity_id = ANY($sources)).
//  3. UPDATE temp SET activity_id = mergedID, id = gen_random_uuid() (when table has own UUID PK).
//  4. INSERT INTO target from temp with the provided ON CONFLICT clause.
func copyRelatedTableUnion(ctx context.Context, tx database.Querier, mergedID string, sources []string, tableName string, onConflictClause string) error {
	if _, ok := allowedRelatedTables[tableName]; !ok {
		return fmt.Errorf("copyRelatedTableUnion: table %q not in allow-list", tableName)
	}
	tempName := fmt.Sprintf("tmp_merge_%s_%s", tableName, strings.ReplaceAll(mergedID, "-", ""))

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`CREATE TEMP TABLE %s (LIKE %s INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING GENERATED) ON COMMIT DROP`,
		tempName, tableName,
	)); err != nil {
		return fmt.Errorf("create temp %s: %w", tempName, err)
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM %s WHERE activity_id = ANY($1)`,
		tempName, tableName,
	), sources); err != nil {
		return fmt.Errorf("copy sources to %s: %w", tempName, err)
	}

	if relatedTableHasOwnUUIDPK(tableName) {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET activity_id = $1, id = gen_random_uuid()`, tempName),
			mergedID); err != nil {
			return fmt.Errorf("rewrite activity_id+id on %s: %w", tempName, err)
		}
	} else {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET activity_id = $1`, tempName),
			mergedID); err != nil {
			return fmt.Errorf("rewrite activity_id on %s: %w", tempName, err)
		}
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM %s %s`, tableName, tempName, onConflictClause,
	)); err != nil {
		return fmt.Errorf("insert %s from temp: %w", tableName, err)
	}
	return nil
}

// copyRelatedTableSingle is the single-source variant of copyRelatedTableUnion.
// Used for metadata-source-wins tables where only one source's rows should seed the merged activity.
func copyRelatedTableSingle(ctx context.Context, tx database.Querier, mergedID string, sourceID string, tableName string, onConflictClause string) error {
	// Defensive: both IDs are interpolated into SQL identifier strings via fmt.Sprintf.
	// Validate they are well-formed UUIDs to prevent SQL injection if the call path
	// ever changes to accept external input.
	if _, err := uuid.Parse(mergedID); err != nil {
		return fmt.Errorf("copyRelatedTableSingle: mergedID not a valid UUID: %w", err)
	}
	if _, err := uuid.Parse(sourceID); err != nil {
		return fmt.Errorf("copyRelatedTableSingle: sourceID not a valid UUID: %w", err)
	}
	if _, ok := allowedRelatedTables[tableName]; !ok {
		return fmt.Errorf("copyRelatedTableSingle: table %q not in allow-list", tableName)
	}
	tempName := fmt.Sprintf("tmp_single_%s_%s", tableName, strings.ReplaceAll(mergedID, "-", ""))

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`CREATE TEMP TABLE %s (LIKE %s INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING GENERATED) ON COMMIT DROP`,
		tempName, tableName,
	)); err != nil {
		return fmt.Errorf("create temp %s: %w", tempName, err)
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM %s WHERE activity_id = $1`,
		tempName, tableName,
	), sourceID); err != nil {
		return fmt.Errorf("copy source to %s: %w", tempName, err)
	}

	if relatedTableHasOwnUUIDPK(tableName) {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET activity_id = $1, id = gen_random_uuid()`, tempName),
			mergedID); err != nil {
			return fmt.Errorf("rewrite activity_id+id on %s: %w", tempName, err)
		}
	} else {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET activity_id = $1`, tempName),
			mergedID); err != nil {
			return fmt.Errorf("rewrite activity_id on %s: %w", tempName, err)
		}
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM %s %s`, tableName, tempName, onConflictClause,
	)); err != nil {
		return fmt.Errorf("insert %s from temp (single): %w", tableName, err)
	}
	return nil
}

// relatedTableHasOwnUUIDPK returns true when a Phase 4b related table has a standalone
// UUID `id` column that must be re-rolled during the TEMP-pattern INSERT to prevent
// PK or unique-constraint collisions on the target table.
//
// Tables with compound PKs (activity_id, other_col) and NO separate id column
// return false — activity_id rewrite alone suffices.
func relatedTableHasOwnUUIDPK(table string) bool {
	switch table {
	case "activity_photos":
		return true // PK: id UUID
	case "activity_geo_tags":
		return true // PK: id UUID
	case "activity_privacy_sections":
		return true // PK: id UUID
	case "activity_developer_apps":
		return true // id UUID (unique idx), PK (activity_id, application_id)
	default:
		return false // compound PK, no standalone id
	}
}

// fitLevelMerge lädt die Original-FIT-Dateien (via ShadowFS oder S3-Fallback),
// führt sie auf Protokoll-Ebene zusammen und speichert die neue FIT-Datei zurück.
// targetID ist die originale Ziel-Aktivität (für Map-Lookup + FIT-Lesen).
// mergedID ist die neue zusammengefasste Aktivität (wo das Ergebnis gespeichert wird).
// Unterstützt aktuell nur einen Source (den ersten in der Liste).
func (h *Handler) fitLevelMerge(
	ctx context.Context,
	userID, targetID, mergedID string,
	sourceIDs []string,
	fieldMap map[string]string,
	activities map[string]*model.Activity,
	mergedForTags *model.Activity,
) error {
	if h.ShadowFS == nil {
		return fmt.Errorf("ShadowFS not configured")
	}
	if len(sourceIDs) == 0 {
		return fmt.Errorf("no sources for FIT-level merge")
	}

	target := activities[targetID]
	source := activities[sourceIDs[0]]

	// Beide Aktivitäten müssen FIT-Dateien mit gültigem Hash haben.
	if target.FileHash == nil || strings.HasSuffix(*target.FileHash, "-missing") {
		return fmt.Errorf("target activity %s has no original FIT file", targetID)
	}
	if source.FileHash == nil || strings.HasSuffix(*source.FileHash, "-missing") {
		return fmt.Errorf("source activity %s has no original FIT file", sourceIDs[0])
	}

	// Dateiformat prüfen — FIT-Level-Merge nur für FIT-Dateien möglich.
	targetExt := "fit"
	if target.OriginalFileFormat != nil {
		targetExt = *target.OriginalFileFormat
	}
	sourceExt := "fit"
	if source.OriginalFileFormat != nil {
		sourceExt = *source.OriginalFileFormat
	}
	if targetExt != "fit" || sourceExt != "fit" {
		return fmt.Errorf("FIT-level merge requires both files to be FIT format (target=%s, source=%s)", targetExt, sourceExt)
	}

	if len(sourceIDs) > 1 {
		slog.Warn("fusion-merge: FIT-level merge only supports 1 source, ignoring extra sources",
			"used", sourceIDs[0], "ignored", sourceIDs[1:])
	}

	const maxFITSize = 50 * 1024 * 1024 // 50 MB

	// readFITData liest eine FIT-Datei via ShadowFS.
	readFITData := func(activityID, fileHash string) ([]byte, error) {
		var fileID string
		_ = h.DB.Pool.QueryRow(ctx,
			`SELECT COALESCE(file_id::text, '') FROM activities WHERE id = $1 AND user_id = $2`,
			activityID, userID,
		).Scan(&fileID)
		if fileID == "" {
			return nil, fmt.Errorf("no file_id for activity %s", activityID)
		}
		rc, getErr := h.ShadowFS.Get(ctx, userID, fileID)
		if getErr != nil {
			return nil, fmt.Errorf("ShadowFS.Get for activity %s (file_id=%s): %w", activityID, fileID, getErr)
		}
		defer rc.Close()
		d, readErr := io.ReadAll(rc)
		if readErr != nil {
			return nil, fmt.Errorf("read ShadowFS entry %s: %w", fileID, readErr)
		}
		return d, nil
	}

	targetData, err := readFITData(targetID, *target.FileHash)
	if err != nil {
		return fmt.Errorf("read target FIT: %w", err)
	}
	if len(targetData) > maxFITSize {
		return fmt.Errorf("target FIT file too large: %d bytes (max %d)", len(targetData), maxFITSize)
	}

	sourceData, err := readFITData(sourceIDs[0], *source.FileHash)
	if err != nil {
		return fmt.Errorf("read source FIT: %w", err)
	}
	if len(sourceData) > maxFITSize {
		return fmt.Errorf("source FIT file too large: %d bytes (max %d)", len(sourceData), maxFITSize)
	}

	slog.Info("fusion-merge: FIT-level merge starting",
		"target", targetID, "target_bytes", len(targetData),
		"source", sourceIDs[0], "source_bytes", len(sourceData),
	)

	// FIT-Dateien auf Protokoll-Ebene zusammenführen.
	result, err := fusion.MergeFITFiles(targetData, sourceData, fieldMap, sourceIDs[0])
	if err != nil {
		return fmt.Errorf("FIT-level merge failed: %w", err)
	}

	// Neuen Hash für die zusammengeführte Datei berechnen.
	hashBytes := sha256.Sum256(result.Data)
	newHash := hex.EncodeToString(hashBytes[:])

	// Zusammengeführte FIT-Datei via ShadowFS speichern.
	tagActivity := mergedForTags
	if tagActivity == nil {
		tagActivity = target
	}
	rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "activity",
		ContentType: "application/octet-stream",
		FileName:    fmt.Sprintf("%s.fit", newHash),
		SizeBytes:   int64(len(result.Data)),
		FileHash:    newHash,
		Tags:        shadowfs.ActivitySchemaTags(fusionActivitySchemaTagsInput("fit", "fusion_merge", tagActivity)),
	}, bytes.NewReader(result.Data))
	if putErr != nil {
		return fmt.Errorf("ShadowFS.Put merged FIT: %w", putErr)
	}
	mergedFileID := rec.ID
	slog.Info("fusion-merge: FIT-level merge saved via ShadowFS",
		"target", targetID, "records", result.RecordCount, "file_id", mergedFileID)

	// file_hash + file_id der zusammengefassten Aktivität aktualisieren.
	if _, execErr := h.DB.Pool.Exec(ctx,
		`UPDATE activities SET file_hash = $2, file_id = $3, has_edits = true WHERE id = $1`,
		mergedID, newHash, mergedFileID,
	); execErr != nil {
		return fmt.Errorf("update file_hash/file_id: %w", execErr)
	}

	return nil
}

func fusionActivitySchemaTagsInput(format, source string, activity *model.Activity) shadowfs.ActivitySchemaTagsInput {
	input := shadowfs.ActivitySchemaTagsInput{
		Format: format,
		Source: source,
	}
	if activity == nil {
		return input
	}
	input.StartedAt = activity.StartedAt
	input.SportType = activity.SportType
	if activity.SubType != nil {
		input.SubType = *activity.SubType
	}
	input.IsElectric = activity.IsElectric
	input.IsIndoor = activity.IsIndoor
	input.IsVirtual = activity.IsVirtual
	input.IsCommute = activity.IsCommute
	if activity.Title != nil {
		input.Title = *activity.Title
	}
	if activity.StartCity != nil {
		input.City = *activity.StartCity
	}
	if activity.StartCountry != nil {
		input.Country = *activity.StartCountry
	}
	if activity.ElapsedTimeS != nil {
		input.ElapsedTimeS = *activity.ElapsedTimeS
	}
	if activity.DistanceM != nil {
		input.DistanceM = *activity.DistanceM
	}
	if activity.ElevationGainM != nil {
		input.ElevationGainM = *activity.ElevationGainM
	}
	return input
}

// createMergedActivity erstellt eine neue Aktivität als Kopie von src mit einer neuen UUID.
// Streams werden NICHT kopiert — das übernimmt der Aufrufer.
// Alle Spalten aus der activities-Tabelle werden kopiert, außer:
//   - id (neue UUID), created_at/updated_at (auto), enrichment_status ('pending'),
//   - has_edits (TRUE), parent_id (NULL),
//   - is_group_secondary (FALSE, trigger),
//   - file_hash/file_id (NULL oder später per FIT-Merge gesetzt).
func createMergedActivity(ctx context.Context, q database.Querier, src *model.Activity) (*model.Activity, error) {
	newID := uuid.New().String()
	var createdAt, updatedAt time.Time
	err := q.QueryRow(ctx, `
		INSERT INTO activities (
			id, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type,
			fit_sport_id, fit_sub_sport_id,
			title, title_auto, title_is_manual, description,
			started_at, ended_at, elapsed_time_s, moving_time_s,
			distance_m, elevation_gain_m, elevation_loss_m,
			max_elevation_m, min_elevation_m,
			avg_speed_ms, max_speed_ms, min_speed_ms,
			avg_heart_rate, max_heart_rate, min_heart_rate,
			avg_power_w, max_power_w, min_power_w, normalized_power_w,
			avg_cadence, max_cadence,
			avg_temperature_c, min_temperature_c, max_temperature_c,
			tss, trimp,
			is_indoor, has_gps,
			start_location, end_location,
			source, source_device,
			visibility, enrichment_status, has_edits,
			original_file_format, original_filename,
			tags,
			hide_map, data_visibility,
			start_city, end_city, start_state, start_country, start_country_code,
			end_country, end_country_code, location_country, location_country_code, visited_country_codes,
			is_round_trip, intensity, time_of_day,
			sport_type_is_manual,
			sunrise_at, sunset_at,
			total_calories,
				aerobic_training_effect, anaerobic_training_effect,
			training_load_peak,
			avg_spo2_pct, avg_respiration_rate, max_respiration_rate, min_respiration_rate,
			avg_stress_level,
			workout_rpe, workout_feel,
			session_rmssd_ms, sdrr_hrv_ms,
			avg_core_temperature_c, min_core_temperature_c, max_core_temperature_c,
			threshold_power_w,
			variability_index, efficiency_factor, aerobic_decoupling,
			lift_count, lift_distance_m, lift_ascent_m, lift_descent_m, lift_duration_s,
			net_distance_m, net_ascent_m, net_descent_m, exclude_lift_subtraction,
			location_lat, location_lng,
			weather_temp_min_c, weather_temp_max_c, weather_wind_speed_max_ms,
			garmin_activity_id, strava_activity_id, komoot_tour_id,
			edits_applied_at,
			is_commute,
			elevation_source, distance_source,
			is_electric,
			sport_conflict_pending,
			recording_device_id,
			total_cycles, total_work_j, total_fat_calories, metabolic_calories,
			total_moving_time_s,
			swim_stroke, pool_length_m, pool_length_unit,
			num_lengths, num_active_lengths,
			avg_stroke_count, avg_stroke_distance_m, stroke_count,
			zone_count,
			avg_fractional_cadence, max_fractional_cadence, total_fractional_cycles,
			avg_vertical_oscillation_mm,
			avg_stance_time_ms, avg_stance_time_pct, avg_stance_time_balance_pct,
			avg_step_length_mm, avg_vertical_ratio_pct,
			avg_grade_pct, avg_pos_grade_pct, avg_neg_grade_pct,
			max_pos_grade_pct, max_neg_grade_pct,
			avg_pos_vertical_speed_ms, avg_neg_vertical_speed_ms,
			max_pos_vertical_speed_ms, max_neg_vertical_speed_ms,
			avg_vam_ms, avg_altitude_m,
			total_fractional_ascent_m, total_fractional_descent_m,
			avg_left_torque_effectiveness_pct, avg_right_torque_effectiveness_pct,
			avg_left_pedal_smoothness_pct, avg_right_pedal_smoothness_pct,
			avg_combined_pedal_smoothness_pct,
			avg_left_pco_mm, avg_right_pco_mm,
			avg_left_power_phase_start_deg, avg_left_power_phase_end_deg,
			avg_left_power_phase_peak_start_deg, avg_left_power_phase_peak_end_deg,
			avg_right_power_phase_start_deg, avg_right_power_phase_end_deg,
			avg_right_power_phase_peak_start_deg, avg_right_power_phase_peak_end_deg,
			avg_power_position_w, max_power_position_w,
			avg_cadence_position, max_cadence_position,
			time_standing_s, stand_count,
			avg_lev_motor_power_w, max_lev_motor_power_w, lev_battery_consumption_pct,
			total_grit, total_flow, avg_grit, avg_flow,
			jump_count,
			max_ball_speed_ms, avg_ball_speed_ms,
			player_score, opponent_score, opponent_name,
			avg_total_hemoglobin_conc, min_total_hemoglobin_conc, max_total_hemoglobin_conc,
			avg_saturated_hemoglobin_pct, min_saturated_hemoglobin_pct, max_saturated_hemoglobin_pct,
			avg_depth_m, max_depth_m,
			surface_interval_s, dive_number,
			start_cns_pct, end_cns_pct, start_n2_pct, end_n2_pct, o2_toxicity_otu,
			avg_lap_time_s, best_lap_index, num_laps, first_lap_index,
			intensity_factor, left_right_balance,
			sport_profile_name, sport_index,
			nec_lat, nec_lng, swc_lat, swc_lng,
			workout_id,
			is_manual_entry, is_virtual,
			exclude_from_heatmap, exclude_from_stats,
			sidecar_file_id,
			computed_tss, computed_np_w, computed_ngp_mps, tss_method, computed_if,
			timezone,
			num_sessions,
			vo2max_ml_kg_min, vo2max_calibrated, vo2max_hr_source, vo2max_speed_source,
			gps_accuracy_m
		)
		SELECT
			$2, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type,
			fit_sport_id, fit_sub_sport_id,
			title, title_auto, title_is_manual, description,
			started_at, ended_at, elapsed_time_s, moving_time_s,
			distance_m, elevation_gain_m, elevation_loss_m,
			max_elevation_m, min_elevation_m,
			avg_speed_ms, max_speed_ms, min_speed_ms,
			avg_heart_rate, max_heart_rate, min_heart_rate,
			avg_power_w, max_power_w, min_power_w, normalized_power_w,
			avg_cadence, max_cadence,
			avg_temperature_c, min_temperature_c, max_temperature_c,
			tss, trimp,
			is_indoor, has_gps,
			start_location, end_location,
			source, source_device,
			visibility, 'pending', TRUE,
			original_file_format, original_filename,
			tags,
			hide_map, data_visibility,
			start_city, end_city, start_state, start_country, start_country_code,
			end_country, end_country_code, location_country, location_country_code, visited_country_codes,
			is_round_trip, intensity, time_of_day,
			sport_type_is_manual,
			sunrise_at, sunset_at,
			total_calories,
				aerobic_training_effect, anaerobic_training_effect,
			training_load_peak,
			avg_spo2_pct, avg_respiration_rate, max_respiration_rate, min_respiration_rate,
			avg_stress_level,
			workout_rpe, workout_feel,
			session_rmssd_ms, sdrr_hrv_ms,
			avg_core_temperature_c, min_core_temperature_c, max_core_temperature_c,
			threshold_power_w,
			variability_index, efficiency_factor, aerobic_decoupling,
			lift_count, lift_distance_m, lift_ascent_m, lift_descent_m, lift_duration_s,
			net_distance_m, net_ascent_m, net_descent_m, exclude_lift_subtraction,
			location_lat, location_lng,
			weather_temp_min_c, weather_temp_max_c, weather_wind_speed_max_ms,
			NULL::bigint, NULL::bigint, NULL::bigint,
			edits_applied_at,
			is_commute,
			elevation_source, distance_source,
			is_electric,
			sport_conflict_pending,
			recording_device_id,
			total_cycles, total_work_j, total_fat_calories, metabolic_calories,
			total_moving_time_s,
			swim_stroke, pool_length_m, pool_length_unit,
			num_lengths, num_active_lengths,
			avg_stroke_count, avg_stroke_distance_m, stroke_count,
			zone_count,
			avg_fractional_cadence, max_fractional_cadence, total_fractional_cycles,
			avg_vertical_oscillation_mm,
			avg_stance_time_ms, avg_stance_time_pct, avg_stance_time_balance_pct,
			avg_step_length_mm, avg_vertical_ratio_pct,
			avg_grade_pct, avg_pos_grade_pct, avg_neg_grade_pct,
			max_pos_grade_pct, max_neg_grade_pct,
			avg_pos_vertical_speed_ms, avg_neg_vertical_speed_ms,
			max_pos_vertical_speed_ms, max_neg_vertical_speed_ms,
			avg_vam_ms, avg_altitude_m,
			total_fractional_ascent_m, total_fractional_descent_m,
			avg_left_torque_effectiveness_pct, avg_right_torque_effectiveness_pct,
			avg_left_pedal_smoothness_pct, avg_right_pedal_smoothness_pct,
			avg_combined_pedal_smoothness_pct,
			avg_left_pco_mm, avg_right_pco_mm,
			avg_left_power_phase_start_deg, avg_left_power_phase_end_deg,
			avg_left_power_phase_peak_start_deg, avg_left_power_phase_peak_end_deg,
			avg_right_power_phase_start_deg, avg_right_power_phase_end_deg,
			avg_right_power_phase_peak_start_deg, avg_right_power_phase_peak_end_deg,
			avg_power_position_w, max_power_position_w,
			avg_cadence_position, max_cadence_position,
			time_standing_s, stand_count,
			avg_lev_motor_power_w, max_lev_motor_power_w, lev_battery_consumption_pct,
			total_grit, total_flow, avg_grit, avg_flow,
			jump_count,
			max_ball_speed_ms, avg_ball_speed_ms,
			player_score, opponent_score, opponent_name,
			avg_total_hemoglobin_conc, min_total_hemoglobin_conc, max_total_hemoglobin_conc,
			avg_saturated_hemoglobin_pct, min_saturated_hemoglobin_pct, max_saturated_hemoglobin_pct,
			avg_depth_m, max_depth_m,
			surface_interval_s, dive_number,
			start_cns_pct, end_cns_pct, start_n2_pct, end_n2_pct, o2_toxicity_otu,
			avg_lap_time_s, best_lap_index, num_laps, first_lap_index,
			intensity_factor, left_right_balance,
			sport_profile_name, sport_index,
			nec_lat, nec_lng, swc_lat, swc_lng,
			workout_id,
			is_manual_entry, is_virtual,
			exclude_from_heatmap, exclude_from_stats,
			sidecar_file_id,
			computed_tss, computed_np_w, computed_ngp_mps, tss_method, computed_if,
			timezone,
			num_sessions,
			vo2max_ml_kg_min, vo2max_calibrated, vo2max_hr_source, vo2max_speed_source,
			gps_accuracy_m
		FROM activities WHERE id = $1
		RETURNING created_at, updated_at`,
		src.ID, newID,
	).Scan(&createdAt, &updatedAt)
	if err != nil {
		return nil, fmt.Errorf("create merged activity: %w", err)
	}
	// The merged activity is new in this transaction and stores no stream
	// rows yet: finalizeStreamsMerge widens a valid stream time range.
	if err := database.InitNewActivityStreamTimeRangeTx(ctx, q, newID); err != nil {
		return nil, fmt.Errorf("create merged activity: %w", err)
	}
	result := *src
	result.ID = newID
	result.CreatedAt = createdAt
	result.UpdatedAt = updatedAt
	return &result, nil
}

// fieldMapAggregates maps FieldMap keys to the correlated aggregate columns in the
// activities table. When the user chose a stream field from a non-richest source,
// the corresponding aggregates must be overwritten from that source. The
// governed totals of these fields (fieldMapTotals) are not listed: they reach
// the merged activity through the totals write path (readFusionTotalsColumns).
var fieldMapAggregates = map[string][]string{
	"hr":          {"avg_heart_rate", "max_heart_rate", "min_heart_rate"},
	"power":       {"avg_power_w", "max_power_w", "min_power_w", "normalized_power_w", "threshold_power_w"},
	"cadence":     {"avg_cadence", "max_cadence"},
	"speed":       {"min_speed_ms"},
	"altitude":    {"max_elevation_m", "min_elevation_m"},
	"temperature": {"avg_temperature_c", "min_temperature_c", "max_temperature_c"},
	"gps":         {"has_gps", "start_location", "end_location"},
}

// fieldMapTotals maps FieldMap keys to the governed totals that follow the
// chosen source, as fields of the merged activity's file totals.
var fieldMapTotals = map[string]func(ft *database.FileTotals) []**float64{
	"speed":    func(ft *database.FileTotals) []**float64 { return []**float64{&ft.AvgSpeedMS, &ft.MaxSpeedMS} },
	"altitude": func(ft *database.FileTotals) []**float64 { return []**float64{&ft.ElevationGainM, &ft.ElevationLossM} },
	"gps":      func(ft *database.FileTotals) []**float64 { return []**float64{&ft.DistanceM} },
}

// sessionOnlyCOALESCECols are nullable session-only columns that enrichment does NOT
// recompute. They are filled via COALESCE from other sources when the richest source
// has NULL. Excludes: enrichment-computed fields (time_of_day, timezone, sunrise_at,
// sunset_at, start_city, end_city, etc.), FieldMap-correlated fields (handled separately),
// and external IDs (NULLed out explicitly).
var sessionOnlyCOALESCECols = []string{
	// Training / health
	"training_load_peak", "aerobic_training_effect", "anaerobic_training_effect",
	"avg_spo2_pct", "avg_respiration_rate", "max_respiration_rate", "min_respiration_rate",
	"avg_stress_level", "workout_rpe", "workout_feel",
	"session_rmssd_ms", "sdrr_hrv_ms",
	"avg_core_temperature_c", "min_core_temperature_c", "max_core_temperature_c",
	"total_calories",
	// Computed metrics (from enrichment but session-sourced)
	"tss", "trimp",
	"variability_index", "efficiency_factor", "aerobic_decoupling",
	"computed_tss", "computed_np_w", "computed_ngp_mps", "tss_method", "computed_if",
	"intensity_factor", "left_right_balance",
	// Movement / cycles
	"total_cycles", "total_work_j", "total_fat_calories", "metabolic_calories",
	"total_moving_time_s",
	// Swimming
	"swim_stroke", "pool_length_m", "pool_length_unit",
	"num_lengths", "num_active_lengths",
	"avg_stroke_count", "avg_stroke_distance_m", "stroke_count",
	"zone_count",
	// Cadence extended
	"avg_fractional_cadence", "max_fractional_cadence", "total_fractional_cycles",
	// Running dynamics
	"avg_vertical_oscillation_mm",
	"avg_stance_time_ms", "avg_stance_time_pct", "avg_stance_time_balance_pct",
	"avg_step_length_mm", "avg_vertical_ratio_pct",
	// Grade
	"avg_grade_pct", "avg_pos_grade_pct", "avg_neg_grade_pct",
	"max_pos_grade_pct", "max_neg_grade_pct",
	// Vertical speed
	"avg_pos_vertical_speed_ms", "avg_neg_vertical_speed_ms",
	"max_pos_vertical_speed_ms", "max_neg_vertical_speed_ms",
	"avg_vam_ms",
	// Altitude extended
	"avg_altitude_m", "total_fractional_ascent_m", "total_fractional_descent_m",
	// Pedal analytics
	"avg_left_torque_effectiveness_pct", "avg_right_torque_effectiveness_pct",
	"avg_left_pedal_smoothness_pct", "avg_right_pedal_smoothness_pct",
	"avg_combined_pedal_smoothness_pct",
	"avg_left_pco_mm", "avg_right_pco_mm",
	"avg_left_power_phase_start_deg", "avg_left_power_phase_end_deg",
	"avg_left_power_phase_peak_start_deg", "avg_left_power_phase_peak_end_deg",
	"avg_right_power_phase_start_deg", "avg_right_power_phase_end_deg",
	"avg_right_power_phase_peak_start_deg", "avg_right_power_phase_peak_end_deg",
	// Power/cadence by position
	"avg_power_position_w", "max_power_position_w",
	"avg_cadence_position", "max_cadence_position",
	// Standing/sitting
	"time_standing_s", "stand_count",
	// E-Bike
	"avg_lev_motor_power_w", "max_lev_motor_power_w", "lev_battery_consumption_pct",
	// MTB Grit/Flow
	"total_grit", "total_flow", "avg_grit", "avg_flow",
	// Jumps
	"jump_count",
	// Ball sports
	"max_ball_speed_ms", "avg_ball_speed_ms",
	"player_score", "opponent_score", "opponent_name",
	// Hemoglobin
	"avg_total_hemoglobin_conc", "min_total_hemoglobin_conc", "max_total_hemoglobin_conc",
	"avg_saturated_hemoglobin_pct", "min_saturated_hemoglobin_pct", "max_saturated_hemoglobin_pct",
	// Diving
	"avg_depth_m", "max_depth_m",
	"surface_interval_s", "dive_number",
	"start_cns_pct", "end_cns_pct", "start_n2_pct", "end_n2_pct", "o2_toxicity_otu",
	// Laps
	"avg_lap_time_s", "best_lap_index", "num_laps", "first_lap_index",
	// Misc session
	"sport_profile_name", "sport_index",
	"nec_lat", "nec_lng", "swc_lat", "swc_lng",
	// VO2max
	"vo2max_ml_kg_min", "vo2max_calibrated", "vo2max_hr_source", "vo2max_speed_source",
	// GPS metadata
	"gps_accuracy_m",
	// Lift stats
	"lift_count", "lift_distance_m", "lift_ascent_m", "lift_descent_m", "lift_duration_s",
	"net_distance_m", "net_ascent_m", "net_descent_m",
	// Weather
	"weather_temp_min_c", "weather_temp_max_c", "weather_wind_speed_max_ms",
	// Misc
	"num_sessions",
}

// applyFusionMetadataOverrides performs 3 post-INSERT steps on the merged activity:
//  1. NULL out external IDs and set source = 'fusion'
//  2. Override FieldMap-correlated aggregates from designated sources
//  3. COALESCE session-only fields from non-richest sources
//
// allSourceIDs is derived from the keys of allActivities; callers no longer pass it separately.
// Returns (warnings, nil) when non-fatal steps fail (aggregate/COALESCE overrides).
// Returns (nil, err) only for the fatal Step 1 (NULL external IDs).
func applyFusionMetadataOverrides(
	ctx context.Context,
	q database.Querier,
	mergedID string,
	richestSourceID string,
	fieldMap map[string]string,
	allActivities map[string]*model.Activity,
) ([]string, error) {
	// Derive allSourceIDs from the map so callers don't duplicate this.
	allSourceIDs := make([]string, 0, len(allActivities))
	for id := range allActivities {
		allSourceIDs = append(allSourceIDs, id)
	}
	// Step 1: NULL out external IDs + set source = 'fusion'.
	// recording_device_id and original_filename are also cleared: the merged
	// activity wasn't recorded by a single device, so frontends that derive a
	// device label from these fields would otherwise mis-label it as the
	// metadata source's device (e.g. "Garmin Instinct 2X") instead of "Fusion".
	if _, err := q.Exec(ctx, `UPDATE activities SET
		garmin_activity_id = NULL,
		strava_activity_id = NULL,
		komoot_tour_id = NULL,
		source = 'fusion',
		source_device = NULL,
		recording_device_id = NULL,
		original_filename = NULL,
		original_file_format = NULL
	WHERE id = $1`, mergedID); err != nil {
		return nil, fmt.Errorf("null external IDs: %w", err)
	}

	var warnings []string

	// Step 2: FieldMap-correlated aggregates.
	// For each FieldMap entry where the designated source differs from the richest
	// source (the one we INSERT-SELECT'd from), UPDATE the correlated aggregates.
	for field, sourceID := range fieldMap {
		if sourceID == richestSourceID || sourceID == "fuse" {
			continue // already correct from INSERT SELECT, or GPS fuse
		}
		cols, ok := fieldMapAggregates[field]
		if !ok {
			continue
		}
		// Build SET clause: col1 = s.col1, col2 = s.col2, ...
		var setClauses []string
		for _, c := range cols {
			setClauses = append(setClauses, fmt.Sprintf("%s = s.%s", c, c))
		}
		query := fmt.Sprintf(
			`UPDATE activities t SET %s FROM activities s WHERE t.id = $1 AND s.id = $2`,
			strings.Join(setClauses, ", "),
		)
		if _, err := q.Exec(ctx, query, mergedID, sourceID); err != nil {
			slog.Warn("fusion metadata: fieldmap aggregate override failed",
				"field", field, "source", sourceID, "error", err)
			warnings = append(warnings, fmt.Sprintf("aggregate override for field %q failed — values may be from the metadata source", field))
		}
	}

	// Step 3: COALESCE session-only fields from non-richest sources.
	// Build a list of other sources sorted by field-richness DESC (excluding richest).
	type scoredSource struct {
		id    string
		score int
	}
	var otherSources []scoredSource
	for _, id := range allSourceIDs {
		if id == richestSourceID {
			continue
		}
		if act, ok := allActivities[id]; ok {
			otherSources = append(otherSources, scoredSource{id: id, score: activityFieldRichness(act)})
		}
	}
	slices.SortFunc(otherSources, func(a, b scoredSource) int {
		return b.score - a.score // DESC
	})

	if len(otherSources) > 0 && len(sessionOnlyCOALESCECols) > 0 {
		// Build SET clause: col = COALESCE(t.col, s.col) for each session-only column.
		var setClauses []string
		for _, c := range sessionOnlyCOALESCECols {
			setClauses = append(setClauses, fmt.Sprintf("%s = COALESCE(t.%s, s.%s)", c, c, c))
		}
		coalQuery := fmt.Sprintf(
			`UPDATE activities t SET %s FROM activities s WHERE t.id = $1 AND s.id = $2`,
			strings.Join(setClauses, ", "),
		)
		for _, src := range otherSources {
			if _, err := q.Exec(ctx, coalQuery, mergedID, src.id); err != nil {
				slog.Warn("fusion metadata: COALESCE session fields failed",
					"source", src.id, "error", err)
				warnings = append(warnings, fmt.Sprintf("session fields COALESCE from source %s failed — some session data may be missing", src.id))
			}
		}
	}

	return warnings, nil
}

func applyFusionSportSelection(ctx context.Context, q database.Querier, db *database.DB, mergedID string, selection *FusionSportSelection, groupID *string) error {
	if selection == nil {
		return nil
	}
	tuple, patch, err := sporttax.NormalizeSelectableSportTuple(selection.SportType, selection.SubType)
	if err != nil {
		return err
	}
	if tuple.SportType == "multisport" {
		return errors.New("choose a single sport for the merged recording")
	}
	isElectric := boolFromSelection(selection.IsElectric, patch.IsElectric, false)
	isIndoor := boolFromSelection(selection.IsIndoor, patch.IsIndoor, sporttax.IsIndoor(tuple.SportType, tuple.SubType))
	isVirtual := boolFromSelection(selection.IsVirtual, nil, false)
	var subType any
	if tuple.SubType != "" {
		subType = tuple.SubType
	}
	_, err = q.Exec(ctx, `
		UPDATE activities
		SET sport_type = $2,
		    sub_type = $3,
		    is_electric = $4,
		    is_indoor = $5,
		    is_virtual = $6,
		    exclude_from_heatmap = CASE WHEN $6 THEN TRUE ELSE FALSE END,
		    sport_type_is_manual = TRUE,
		    has_edits = TRUE
		WHERE id = $1`,
		mergedID, tuple.SportType, subType, isElectric, isIndoor, isVirtual,
	)
	if err != nil {
		return err
	}
	if groupID != nil && *groupID != "" {
		tx, ok := q.(pgx.Tx)
		if !ok {
			return fmt.Errorf("recording group sport sync requires transaction")
		}
		var subTypePtr *string
		if tuple.SubType != "" {
			subTypePtr = &tuple.SubType
		}
		if err := db.SetRecordingGroupSportTypeTx(ctx, tx, *groupID, database.RecordingGroupSportTuple{
			SportType:  tuple.SportType,
			SubType:    subTypePtr,
			IsElectric: new(isElectric),
			IsIndoor:   new(isIndoor),
			IsVirtual:  new(isVirtual),
		}); err != nil {
			return err
		}
	}
	return nil
}

func boolFromSelection(preferred, fallback *bool, defaultValue bool) bool {
	if preferred != nil {
		return *preferred
	}
	if fallback != nil {
		return *fallback
	}
	return defaultValue
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// FusionMergeRequest describes the body for POST /api/v1/fusion-merge (no target).
// All sources are equal — the unified timeline is built from ALL timestamps.
type FusionMergeRequest struct {
	Sources         []string              `json:"sources"`   // all equal, min 2, max 6
	FieldMap        map[string]string     `json:"field_map"` // "hr" → "uuid-B", "gps" → "fuse"
	GPSFusionConfig *GPSFusionConfig      `json:"gps_fusion_config,omitempty"`
	Sport           *FusionSportSelection `json:"sport,omitempty"`
	TitleSource     *string               `json:"title_source,omitempty"`
	TagsMerge       bool                  `json:"tags_merge"`
	TagsSource      *string               `json:"tags_source,omitempty"`
	GearSource      *string               `json:"gear_source,omitempty"`
	FitLevel        bool                  `json:"fit_level"`
	GroupID         *string               `json:"group_id,omitempty"` // if fusing from a recording group
}

type FusionSportSelection struct {
	SportType  string `json:"sport_type"`
	SubType    string `json:"sub_type,omitempty"`
	IsElectric *bool  `json:"is_electric,omitempty"`
	IsIndoor   *bool  `json:"is_indoor,omitempty"`
	IsVirtual  *bool  `json:"is_virtual,omitempty"`
}

// FusionMerge implements the unified-timeline merge without a target activity.
// POST /api/v1/fusion-merge
// 409 split_in_progress while a split in one step of a source is pending or
// running.
func (h *Handler) FusionMerge(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	req, ok := httputil.DecodeJSON[FusionMergeRequest](w, r)
	if !ok {
		return
	}

	if len(req.Sources) < 2 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "at least 2 sources required", r.URL.Path)
		return
	}
	if len(req.Sources) > 6 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "max 6 sources", r.URL.Path)
		return
	}
	if len(req.FieldMap) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "field_map must not be empty", r.URL.Path)
		return
	}
	if req.TagsMerge && req.TagsSource != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "tags_merge and tags_source are mutually exclusive", r.URL.Path)
		return
	}

	// Load all activities + ownership check.
	activities, ok := h.loadAndVerifyActivities(w, r, userID, req.Sources)
	if !ok {
		return
	}

	// Validate FieldMap.
	for field, sourceID := range req.FieldMap {
		if _, ok := validStreamFields[field]; !ok {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", fmt.Sprintf("unknown field: %s", field), r.URL.Path)
			return
		}
		if sourceID != "fuse" && !slices.Contains(req.Sources, sourceID) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", fmt.Sprintf("source %s not in sources list", sourceID), r.URL.Path)
			return
		}
		if sourceID == "fuse" && field != "gps" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "fuse only allowed for gps field", r.URL.Path)
			return
		}
	}

	// tagsSource / titleSource / gearSource must reference one of the authorized sources.
	// Without this, an attacker could pass another user's activity UUID and leak data.
	if req.TagsSource != nil && !slices.Contains(req.Sources, *req.TagsSource) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "tags_source not in sources list", r.URL.Path)
		return
	}
	if req.TitleSource != nil && !slices.Contains(req.Sources, *req.TitleSource) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "title_source not in sources list", r.URL.Path)
		return
	}
	if req.GearSource != nil && !slices.Contains(req.Sources, *req.GearSource) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "gear_source not in sources list", r.URL.Path)
		return
	}

	// Validate group_id if provided.
	if req.GroupID != nil && *req.GroupID != "" {
		group, err := h.DB.GetRecordingGroup(r.Context(), *req.GroupID)
		if err != nil || group == nil {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "recording group not found", r.URL.Path)
			return
		}
		if group.UserID != userID {
			httputil.WriteError(w, http.StatusForbidden, "Forbidden", "not your recording group", r.URL.Path)
			return
		}
	}

	ctx := r.Context()

	// A merged recording owns its streams directly. Inheriting the
	// multisport container type would make clients look for nonexistent legs.
	var singleSources []string
	for _, id := range req.Sources {
		if activities[id].SportType != "multisport" {
			singleSources = append(singleSources, id)
		}
	}
	if len(singleSources) == 0 {
		if req.Sport == nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "choose a sport for the merged recording", r.URL.Path)
			return
		}
		singleSources = req.Sources
	}
	metadataSource := pickRichestSource(activities, singleSources)

	// Begin transaction.
	tx, err := h.beginTx(ctx)
	if err != nil {
		slog.Error("fusion-merge: begin transaction failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to begin transaction", r.URL.Path)
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Serialise concurrent Merge/Revert for the same user via an advisory lock
	// that is scoped to the transaction (released automatically on Commit/Rollback).
	// pg_try_advisory_xact_lock returns immediately: true = lock acquired, false = contention.
	// On contention we return 409 immediately instead of blocking the connection indefinitely.
	lockKey := dbutil.AdvisoryLockKey("fusion:" + userID)
	var lockAcquired bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, lockKey).Scan(&lockAcquired); err != nil {
		slog.Error("fusion-merge: advisory lock query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "fusion advisory lock: "+err.Error(), r.URL.Path)
		return
	}
	if !lockAcquired {
		slog.Warn("fusion-merge: advisory lock contention — another merge in progress for this user", "user_id", userID)
		httputil.WriteError(w, http.StatusConflict, "Conflict", "another fusion operation is already in progress for this user", r.URL.Path)
		return
	}

	// Preflight: after holding the lock, re-check that no source is already fused.
	// This closes the race window between two parallel FusionMerge calls for the same
	// user: the first commits its memberships, the second (after lock-release wait)
	// sees them and returns 409 Conflict.
	var alreadyFused, hasChild bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activity_fusion_memberships WHERE source_id = ANY($1)),
		        EXISTS(SELECT 1 FROM activities WHERE id = ANY($1) AND user_id = $2 AND parent_id IS NOT NULL)`,
		req.Sources, userID,
	).Scan(&alreadyFused, &hasChild); err != nil {
		slog.Error("fusion-merge: preflight query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "preflight failed", r.URL.Path)
		return
	}
	if alreadyFused {
		httputil.WriteError(w, http.StatusConflict, "Conflict", ErrAlreadyFused.Error(), r.URL.Path)
		return
	}
	// Legacy fusion also uses parent_id, so check memberships first to keep
	// returning a conflict for a source already hidden by an earlier merge.
	if hasChild {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "select the whole recording instead of an individual leg", r.URL.Path)
		return
	}
	// A source that is being split in one step changes its window and
	// altitude meanwhile: merge it once the split is done.
	for _, id := range req.Sources {
		ps, err := database.PendingSplitTransition(ctx, tx, id)
		if err != nil {
			slog.Error("fusion-merge: pending split check failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "preflight failed", r.URL.Path)
			return
		}
		if ps != nil {
			writeSplitInProgress(w, r, *ps)
			return
		}
	}

	// Group mode: every source must be a member of the given group. The group
	// primary moves to the merged activity, and the post-commit group refresh
	// relies on the sources belonging to that group.
	if req.GroupID != nil && *req.GroupID != "" {
		var allMembers bool
		if err := tx.QueryRow(ctx,
			`SELECT bool_and(rgm.activity_id IS NOT NULL)
			   FROM unnest($2::uuid[]) AS src(id)
			   LEFT JOIN recording_group_members rgm
			     ON rgm.group_id = $1 AND rgm.activity_id = src.id`,
			*req.GroupID, req.Sources,
		).Scan(&allMembers); err != nil {
			slog.Error("fusion-merge: group membership check failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "group membership check failed", r.URL.Path)
			return
		}
		if !allMembers {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "all sources must be members of the recording group", r.URL.Path)
			return
		}
	}

	// 1. Create new activity from the richest source's metadata.
	merged, err := createMergedActivity(ctx, tx, metadataSource)
	if err != nil {
		slog.Error("fusion-merge: create merged activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to create merged activity", r.URL.Path)
		return
	}

	// 1b. FieldMap-aware metadata overrides.
	// earlyWarnings is appended to mergeWarnings after applyFusionTxExtras runs.
	earlyWarnings, err := applyFusionMetadataOverrides(ctx, tx, merged.ID, metadataSource.ID, req.FieldMap, activities)
	if err != nil {
		slog.Error("fusion-merge: metadata overrides failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to apply metadata overrides", r.URL.Path)
		return
	}
	if req.Sport != nil {
		if err := applyFusionSportSelection(ctx, tx, h.DB, merged.ID, req.Sport, req.GroupID); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
	}

	// Only the timeline and field overlays use physical legs. Keep the
	// original recording IDs for group membership, audit and revert.
	tracks := make(map[string][]string, len(req.Sources))
	var streamIDs []string
	for _, id := range req.Sources {
		ids := []string{id}
		if activities[id].SportType == "multisport" {
			ids, err = database.FusionTrackIDsOn(ctx, tx, userID, id)
			if err != nil || len(ids) == 0 {
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to resolve multisport sources", r.URL.Path)
				return
			}
		}
		tracks[id] = ids
		streamIDs = append(streamIDs, ids...)
	}

	// 2b. TEMP TABLE erstellen + Unified Timeline hineinfügen.
	// Alle Overlays werden auf der TEMP TABLE gemacht (kein Hypertable → kein Compression-Problem).
	// finalizeStreamsMerge schreibt danach in activity_streams.
	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		slog.Error("fusion-merge: create temp table failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to create temp table", r.URL.Path)
		return
	}

	if err := insertUnifiedTimelineInto(ctx, tx, tempName, merged.ID, streamIDs); err != nil {
		slog.Error("fusion-merge: build unified timeline failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to build unified timeline", r.URL.Path)
		return
	}

	// GPS includes altitude, so a separate altitude selection must always
	// run after it, independently of map iteration order.
	if gps := req.FieldMap["gps"]; gps != "" {
		if gps == "fuse" || len(tracks[gps]) > 1 {
			// Stitch each recording's legs before comparing recorders, so the
			// primary selection applies across every leg of the same recording.
			sources, config := req.Sources, req.GPSFusionConfig
			if gps != "fuse" {
				sources, config = []string{gps}, nil
			}
			if err = h.fuseGPSTracks(ctx, tx, tempName, merged.ID, sources, tracks, config); err != nil {
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
				return
			}
		} else if err := fusionMergeGPSFromSource(ctx, tx, tempName, tracks[gps][0]); err != nil {
			slog.Error("fusion-merge: GPS merge failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "GPS merge failed", r.URL.Path)
			return
		}
	}
	for field, sourceID := range req.FieldMap {
		if field == "gps" {
			continue
		}
		col := validStreamFields[field]
		for _, id := range tracks[sourceID] {
			if err := fusionMergeStreamColumn(ctx, tx, tempName, id, col); err != nil {
				slog.Error("fusion-merge: stream column merge failed", "field", field, "col", col, "error", err)
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", fmt.Sprintf("merge field %s failed", field), r.URL.Path)
				return
			}
		}
	}

	// 3b. TEMP TABLE → activity_streams finalisieren.
	if err := finalizeStreamsMerge(ctx, tx, tempName, merged.ID); err != nil {
		slog.Error("fusion-merge: finalize streams merge failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to finalize streams", r.URL.Path)
		return
	}

	// 4-7 + rebuild + audit log: shared finalization within transaction.
	// "type" normalized to "fusion_merge" (was "fusion_merge_v2" in historical rows).
	// Historical rows retain the v2 suffix — GDPR export and UI handle both by
	// reading the raw JSONB, not matching on this string.
	auditData, _ := json.Marshal(map[string]any{
		"type":      "fusion_merge",
		"sources":   req.Sources,
		"field_map": req.FieldMap,
		"group_id":  req.GroupID,
		"sport":     req.Sport,
	})
	var fitLevelTargetID string
	var fitLevelSourceIDs []string
	if req.FitLevel && len(req.Sources) >= 2 {
		fitLevelTargetID = req.Sources[0]
		fitLevelSourceIDs = req.Sources[1:]
	}
	// Skip redundant title/tags/gear UPDATEs when the user-designated source equals the
	// metadata source — the INSERT-SELECT in createMergedActivity already copied
	// those fields from there.
	titleSource := req.TitleSource
	if titleSource != nil && *titleSource == metadataSource.ID {
		titleSource = nil
	}
	tagsSource := req.TagsSource
	if tagsSource != nil && *tagsSource == metadataSource.ID {
		tagsSource = nil
	}
	gearSource := req.GearSource
	if gearSource != nil && *gearSource == metadataSource.ID {
		gearSource = nil
	}
	fp := fusionFinalizeParams{
		userID:            userID,
		merged:            merged,
		allSourceIDs:      req.Sources,
		activities:        activities,
		fieldMap:          req.FieldMap,
		titleSource:       titleSource,
		tagsMerge:         req.TagsMerge,
		tagsSource:        tagsSource,
		gearSource:        gearSource,
		metadataSourceID:  metadataSource.ID,
		fitLevel:          req.FitLevel,
		fitLevelTargetID:  fitLevelTargetID,
		fitLevelSourceIDs: fitLevelSourceIDs,
		auditData:         auditData,
	}
	mergeWarnings, mergedTotals, err := h.applyFusionTxExtras(ctx, tx, fp)
	if err != nil {
		slog.Error("fusion-merge: applyFusionTxExtras failed, rolling back", "merged_id", merged.ID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "merge finalization failed: "+err.Error(), r.URL.Path)
		return
	}
	// Prepend any warnings from the metadata-override step (runs before applyFusionTxExtras).
	mergeWarnings = append(earlyWarnings, mergeWarnings...)

	// 8. In legacy mode, hide sources via parent_id — single atomic UPDATE.
	// Membership rows (step 9b) are the sole source-of-truth for fusion state.
	legacyMode := req.GroupID == nil || *req.GroupID == ""
	if legacyMode {
		sourcesToHide := make([]string, 0, len(req.Sources))
		for _, id := range req.Sources {
			if id != merged.ID {
				sourcesToHide = append(sourcesToHide, id)
			}
		}
		if len(sourcesToHide) > 0 {
			if _, err := tx.Exec(ctx,
				`UPDATE activities SET parent_id = $1 WHERE id = ANY($2) AND user_id = $3`,
				merged.ID, sourcesToHide, userID,
			); err != nil {
				slog.Error("fusion-merge: hide sources failed", "error", err)
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "hide sources failed: "+err.Error(), r.URL.Path)
				return
			}
		}
	}

	// 9. Update started_at/ended_at from the unified timeline.
	if _, err := tx.Exec(ctx, `
		UPDATE activities SET
			started_at = COALESCE((SELECT MIN(time) FROM activity_streams WHERE activity_id = $1), started_at),
			ended_at   = COALESCE((SELECT MAX(time) FROM activity_streams WHERE activity_id = $1), ended_at)
		WHERE id = $1`, merged.ID); err != nil {
		slog.Warn("fusion-merge: update time bounds failed", "error", err)
	}

	// 9b. Insert into activity_fusion_memberships — the sole source-of-truth for fusion state
	// since Phase 3. parent_id (step 8) is a UI-visibility hint only; memberships own the data.
	//
	// Group-Mode: set the session flag BEFORE the INSERTs so that the
	// AFTER INSERT trigger fn_fusion_source_removes_group_member (000313/000314)
	// skips its DELETE from recording_group_members.  Without this gate, the
	// trigger would remove all source-activities from the group during the TX,
	// causing the deferred trg_group_members_sync to dissolve 2-member groups
	// at commit time — leaving the post-commit AddRecordingGroupMemberFused with
	// a FK violation (R3-2).
	if req.GroupID != nil && *req.GroupID != "" {
		if _, err := tx.Exec(ctx, `SET LOCAL skadia.skip_rgm_cleanup = 'true'`); err != nil {
			slog.Error("fusion-merge: set group-mode skip flag failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "set group-mode flag: "+err.Error(), r.URL.Path)
			return
		}
	}
	// Snapshot group flags before the memberships and the group primary change.
	// The deferred membership trigger settles them only at commit (group mode
	// demotes the old primary; ad-hoc mode removes sources from their groups and
	// may dissolve them), so the gear and heatmap refresh runs post-commit.
	var snapshotGroupIDs []string
	if req.GroupID != nil && *req.GroupID != "" {
		snapshotGroupIDs = []string{*req.GroupID}
	}
	groupFlagsBefore, err := database.SnapshotRecordingGroupFlags(ctx, tx, userID, snapshotGroupIDs, req.Sources)
	if err != nil {
		slog.Error("fusion-merge: snapshot group flags failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "snapshot group flags: "+err.Error(), r.URL.Path)
		return
	}
	fp.groupFlagsBefore = groupFlagsBefore
	// Ad-hoc mode: the membership trigger takes the sources out of their
	// recording groups, which changes the group candidates of every member
	// of those groups. Queue their re-check while the memberships still
	// show the groups.
	adHocRecheck := false
	if req.GroupID == nil || *req.GroupID == "" {
		users, err := database.EnqueueGroupPeersValueRecheckTx(ctx, tx, req.Sources)
		if err != nil {
			slog.Error("fusion-merge: queue re-check of group members failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "queue group re-check: "+err.Error(), r.URL.Path)
			return
		}
		adHocRecheck = len(users) > 0
	}
	memberships := deriveFusionMemberships(merged.ID, userID, req.FieldMap, req.Sources)
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		slog.Error("fusion-merge: insert memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "insert memberships: "+err.Error(), r.URL.Path)
		return
	}

	// Group integration — must run inside the merge TX so that a DB failure
	// rolls back the entire merge rather than leaving a partially-committed
	// state (sources in group with skip-flag, merged activity absent, stale
	// primary_activity_id). R4-5.
	if req.GroupID != nil && *req.GroupID != "" {
		if err := h.DB.AddRecordingGroupMemberFusedTx(ctx, tx, *req.GroupID, merged.ID); err != nil {
			slog.Error("fusion-merge: add fused member to group (in tx) failed", "group", *req.GroupID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "add fused group member: "+err.Error(), r.URL.Path)
			return
		}
		// Merged activity als Primary der Gruppe setzen; der Trigger
		// trg_group_primary_sync setzt is_group_secondary für die anderen Members.
		if err := h.DB.SetRecordingGroupPrimaryTx(ctx, tx, *req.GroupID, merged.ID); err != nil {
			slog.Error("fusion-merge: set group primary (in tx) failed", "group", *req.GroupID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "set group primary: "+err.Error(), r.URL.Path)
			return
		}
	}

	// 10. Totals through the totals write path, with the GPS source's
	// distance decision carried over (fused GPS has no single source).
	gpsSourceID := req.FieldMap["gps"]
	if gpsSourceID == "fuse" {
		gpsSourceID = ""
	}
	totalsChange, err := h.applyFusionTotals(ctx, tx, merged.ID, gpsSourceID, mergedTotals)
	if err != nil {
		slog.Error("fusion-merge: apply totals failed", "merged_id", merged.ID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "apply totals failed", r.URL.Path)
		return
	}

	// Commit transaction.
	if err := tx.Commit(ctx); err != nil {
		slog.Error("fusion-merge: commit transaction failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to commit transaction", r.URL.Path)
		return
	}
	if err := h.DB.AfterTotalsChange(ctx, totalsChange); err != nil {
		slog.Warn("fusion-merge: refresh after totals change failed", "merged_id", merged.ID, "error", err)
	}
	// In group mode the merged activity joined the recording group and the
	// group's sport tuple was synced inside the transaction; the Tx group
	// helpers queued a re-check of the members there. In ad-hoc mode the
	// members of the sources' groups were queued. Start the job now.
	if (req.GroupID != nil && *req.GroupID != "") || adHocRecheck {
		h.DB.StartQueuedRecompute(ctx, userID)
	}

	// Post-commit: FIT-level merge, sidecar write, candidate cache cleanup.
	// Runs in shutdown.Go so that a user cancel or client disconnect after commit
	// does not abort track-rebuild, heatmap, or sidecar writes mid-flight.
	// The cleanup function receives a background context managed by the shutdown
	// supervisor, independent of the request lifetime.
	cleanupFP := fp // copy to avoid fp escaping into request scope after return
	shutdown.Go("post-commit-fusion-cleanup:"+merged.ID, func(bgCtx context.Context) {
		h.postCommitFusionCleanup(bgCtx, cleanupFP)
	})

	slog.Info("fusion-merge: completed", "new_id", merged.ID, "sources", req.Sources)
	httputil.WriteJSON(w, http.StatusCreated, fusionMergeResponse{
		ID:       merged.ID,
		Warnings: mergeWarnings,
	})
}

// createTempMergedStreams erstellt eine TEMP TABLE mit identischer Struktur zu
// activity_streams plus einem UNIQUE INDEX auf (time). Da TEMP-Tables keine
// Hypertable-Compression kennen, funktionieren UPDATE und ON CONFLICT darauf
// zuverlässig — auch wenn die Quell-Daten in compressed TimescaleDB-Chunks liegen.
// ON COMMIT DROP: Die Tabelle wird automatisch am Transaktions-Ende gelöscht.
func createTempMergedStreams(ctx context.Context, q database.Querier) (string, error) {
	tempName := fmt.Sprintf("merged_streams_tmp_%s", strings.ReplaceAll(uuid.New().String(), "-", ""))
	// INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING GENERATED: erbt DEFAULT-Werte,
	// CHECK-Constraints und GENERATED-Spalten. FK-Constraints werden via LIKE nie vererbt
	// (PostgreSQL-Semantik), daher ist das für TEMP-Tables safe. INCLUDING ALL würde
	// zusätzlich Storage-Parameter und Statistiken vererben — nicht sinnvoll für TEMP.
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`CREATE TEMP TABLE %s (LIKE activity_streams INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING GENERATED) ON COMMIT DROP`, tempName,
	)); err != nil {
		return "", fmt.Errorf("create temp table: %w", err)
	}
	// (activity_id, time) statt nur (time): semantisch korrekt, da activity_id
	// in der TEMP TABLE immer mergedID ist, aber verhindert stille Fehler wenn
	// zwei Quellen denselben Timestamp haben.
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`CREATE UNIQUE INDEX ON %s (activity_id, time)`, tempName,
	)); err != nil {
		return "", fmt.Errorf("create unique index on temp table: %w", err)
	}
	return tempName, nil
}

// insertUnifiedTimelineInto fügt UNION-Timestamps aller sourceIDs in die TEMP TABLE ein.
// activity_id wird auf mergedID gesetzt, alle anderen Felder bleiben NULL.
func insertUnifiedTimelineInto(ctx context.Context, q database.Querier, tempName, mergedID string, sourceIDs []string) error {
	if len(sourceIDs) == 0 {
		return nil
	}

	args := make([]any, 0, len(sourceIDs)+1)
	args = append(args, mergedID)

	var unions []string
	for i, id := range sourceIDs {
		paramIdx := i + 2
		unions = append(unions, fmt.Sprintf(
			`SELECT DISTINCT time FROM activity_streams WHERE activity_id = $%d`, paramIdx))
		args = append(args, id)
	}

	query := fmt.Sprintf(`
		INSERT INTO %s (activity_id, time)
		SELECT $1, t.time FROM (
			%s
		) t
		GROUP BY t.time
		ORDER BY t.time ASC`,
		tempName, strings.Join(unions, " UNION ALL "))

	_, err := q.Exec(ctx, query, args...)
	return err
}

// copyTargetStreamsInto kopiert alle Felder der Ziel-Aktivität in die TEMP TABLE.
// Wird als initialer Copy verwendet, bevor Overlays angewendet werden.
//
// Implementiert als zwei Statements ohne Spaltenliste, damit zukünftige
// activity_streams-Erweiterungen (ADD COLUMN) automatisch mitgehen — TEMP wurde
// via `LIKE activity_streams` strukturidentisch erstellt, daher ist `SELECT *`
// safe. Das anschließende UPDATE setzt activity_id auf mergedID um.
func copyTargetStreamsInto(ctx context.Context, q database.Querier, tempName, mergedID, targetID string) error {
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM activity_streams WHERE activity_id = $1 ORDER BY time ASC`,
		tempName,
	), targetID); err != nil {
		return fmt.Errorf("copy target streams: %w", err)
	}
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`UPDATE %s SET activity_id = $1`, tempName,
	), mergedID); err != nil {
		return fmt.Errorf("rewrite activity_id in temp: %w", err)
	}
	return nil
}

// finalizeStreamsMerge kopiert alle Rows aus der TEMP TABLE in activity_streams.
// activity_id ist bereits korrekt gesetzt (mergedID), kein Override nötig.
func finalizeStreamsMerge(ctx context.Context, q database.Querier, tempName, mergedID string) error {
	// The time span of the rows written widens the merged activity's stream
	// time range (min/max are NULL for an empty TEMP TABLE: nothing to widen).
	var lo, hi *time.Time
	if err := q.QueryRow(ctx, fmt.Sprintf(
		`SELECT min(time), max(time) FROM %s`, tempName,
	)).Scan(&lo, &hi); err != nil {
		return fmt.Errorf("stream time span of the merge: %w", err)
	}
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`INSERT INTO activity_streams SELECT * FROM %s ORDER BY time ASC`, tempName,
	)); err != nil {
		return err
	}
	return database.BumpStreamsRevWidenTx(ctx, q, mergedID, lo, hi)
}

// pickRichestSource returns the activity with the most non-nil summary fields.
// This determines which source provides metadata (sport, times, etc.) for the merged activity.
func pickRichestSource(activities map[string]*model.Activity, sourceIDs []string) *model.Activity {
	var best *model.Activity
	bestScore := -1

	for _, id := range sourceIDs {
		act := activities[id]
		if act == nil {
			continue
		}
		score := activityFieldRichness(act)
		if score > bestScore {
			bestScore = score
			best = act
		}
	}
	return best
}

// activityFieldRichness counts how many optional summary fields are non-nil on an activity.
func activityFieldRichness(a *model.Activity) int {
	score := 0
	if a.Title != nil {
		score++
	}
	if a.Description != nil {
		score++
	}
	if a.EndedAt != nil {
		score++
	}
	if a.ElapsedTimeS != nil {
		score++
	}
	if a.MovingTimeS != nil {
		score++
	}
	if a.DistanceM != nil {
		score++
	}
	if a.ElevationGainM != nil {
		score++
	}
	if a.ElevationLossM != nil {
		score++
	}
	if a.AvgSpeedMS != nil {
		score++
	}
	if a.MaxSpeedMS != nil {
		score++
	}
	if a.AvgHeartRate != nil {
		score++
	}
	if a.MaxHeartRate != nil {
		score++
	}
	if a.AvgPowerW != nil {
		score++
	}
	if a.MaxPowerW != nil {
		score++
	}
	if a.NormalizedPowerW != nil {
		score++
	}
	if a.AvgCadence != nil {
		score++
	}
	if a.AvgTemperatureC != nil {
		score++
	}
	if a.TSS != nil {
		score++
	}
	if a.GearID != nil {
		score++
	}
	if a.HasGPS {
		score++
	}
	return score
}

// computeElevationFromStreams berechnet kumulativen elevation_gain_m / _loss_m
// mit 3-m Dead-Band-Smoothing (Garmin/Strava-Konvention) aus activity_streams.
// Returns (gain, loss, hasData). hasData=false wenn keine altitude_m-Samples existieren.
// NULL-altitude-Rows werden VOR dem LAG-Window herausgefiltert (non_null CTE), damit
// Multi-Device-Fusion mit lückenhafter Altitude nicht alle Deltas auf NULL reduziert.
//
// Time-gap guard: deltas spanning > maxElevationGapSec seconds between
// consecutive altitude samples are excluded. In Multi-Device-Fusion two devices
// may cover non-overlapping time ranges (e.g. Device A: 09–12 GPS-only, Device
// B: 12–15 altitude-only). Without this guard, LAG() would bridge the gap and
// interpret the altitude difference across unrelated segments as gain/loss.
//
// maxElevationGapSec = 120 s: covers normal tunnel/cable-car gaps and
// Smart-Recording 10 s samples with occasional 40–60 s dropouts, while still
// rejecting cross-device temporal splits where the gap is tens of minutes.
// The previous value of 30 s was too aggressive — it wrongly excluded 40–60 s
// tunnel gaps that are common in alpine terrain. (R4-9)
func (h *Handler) computeElevationFromStreams(ctx context.Context, tx database.Querier, activityID string) (gain, loss float64, hasData bool, err error) {
	const (
		deadBandM          = 3.0
		maxElevationGapSec = 120.0 // gaps > 120 s between altitude samples are excluded (R4-9)
	)
	err = tx.QueryRow(ctx, `
		WITH non_null AS (
			SELECT altitude_m, time
			FROM activity_streams
			WHERE activity_id = $1 AND altitude_m IS NOT NULL
			ORDER BY time
		),
		diffs AS (
			SELECT
				altitude_m - LAG(altitude_m) OVER (ORDER BY time) AS delta,
				EXTRACT(EPOCH FROM (time - LAG(time) OVER (ORDER BY time))) AS time_delta_s
			FROM non_null
		),
		filtered AS (
			SELECT delta
			FROM diffs
			WHERE delta IS NOT NULL AND ABS(delta) > $2
			  AND time_delta_s IS NOT NULL AND time_delta_s <= $3
		)
		SELECT
			COALESCE(SUM(delta) FILTER (WHERE delta > 0), 0)::double precision,
			COALESCE(-SUM(delta) FILTER (WHERE delta < 0), 0)::double precision,
			COUNT(*) > 0
		FROM filtered
	`, activityID, deadBandM, maxElevationGapSec).Scan(&gain, &loss, &hasData)
	return
}

// RevertFusion löscht eine Fusion-Ergebnis-Aktivität und stellt die Quellen wieder her.
// POST /api/v1/activities/{id}/revert-fusion
func (h *Handler) RevertFusion(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	ctx := r.Context()

	activity, err := h.DB.GetActivity(ctx, id)
	if err != nil || activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Pre-check OUTSIDE the advisory lock for fast-path rejection of non-fusion
	// activities. Running on db.Pool (READ COMMITTED) means this is *best-effort*:
	// a concurrent RevertFusion that just committed will be seen as either empty
	// (→ 400 "not a fusion") or non-empty (→ acquire lock → re-read empty → 409
	// Conflict). Both responses are correct; clients should treat 400/409 as
	// "this fusion is already being reverted or doesn't exist anymore".
	// The authoritative check is inside the advisory lock on the GetFusionMembershipsForMergedTx
	// call below (after pg_advisory_xact_lock).
	// user_id filter: defense-in-depth — a second call-site that omits the prior GetActivity
	// ownership check must not be able to observe another user's memberships.
	var preCheckCount int
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships
		 WHERE merged_id = $1 AND user_id = $2`,
		id, userID,
	).Scan(&preCheckCount); err != nil {
		slog.Error("revert-fusion: pre-check get memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "get memberships failed", r.URL.Path)
		return
	}
	if preCheckCount == 0 {
		// No memberships outside the lock → definitively not a fusion result.
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity is not a fusion result", r.URL.Path)
		return
	}

	// Best-effort cancel any same-pod postCommitFusionCleanup before acquiring
	// the outer per-activity postprocess lock so we don't wait for remaining
	// enrichment phases. Acquiring activity_postprocess:<id> BEFORE flipTx
	// ensures no DB state is mutated if waiting is cancelled or times out,
	// prevents flipTx from racing with DeleteActivity or postCommitFusionCleanup,
	// and preserves the acyclic lock order activity_postprocess -> fusion:<user>
	// (non-blocking try-xact) -> activity_streams.
	shutdown.Cancel("post-commit-fusion-cleanup:" + id)
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, id)
	if lockErr != nil {
		slog.Error("revert-fusion: acquire postprocess lock failed", "id", id, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock fusion result", r.URL.Path)
		return
	}
	defer unlockPostProcess()

	// ── Atomic state-flip: parent_id + memberships ────────────────────────────
	// Advisory lock MUST be acquired BEFORE re-reading memberships to eliminate the
	// race between concurrent RevertFusion calls for the same user:
	//   Without the lock-before-reread, two concurrent requests can both read non-empty
	//   memberships, both enter the flip, and the second hits a 500 on DeleteActivity
	//   (already deleted by the first). With the lock-before-reread, the second request
	//   reads empty memberships under the lock and returns 409 Conflict (idempotent).
	flipTx, err := h.beginTx(ctx)
	if err != nil {
		slog.Error("revert-fusion: begin tx failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to begin revert tx", r.URL.Path)
		return
	}
	defer flipTx.Rollback(ctx)

	// pg_try_advisory_xact_lock returns immediately: true = lock acquired, false = contention.
	// On contention we return 409 immediately instead of blocking the connection indefinitely.
	lockKey := dbutil.AdvisoryLockKey("fusion:" + userID)
	var revertLockAcquired bool
	if err := flipTx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, lockKey).Scan(&revertLockAcquired); err != nil {
		slog.Error("revert-fusion: advisory lock query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "lock failed", r.URL.Path)
		return
	}
	if !revertLockAcquired {
		slog.Warn("revert-fusion: advisory lock contention — another fusion operation in progress for this user", "user_id", userID)
		httputil.WriteError(w, http.StatusConflict, "Conflict", "another fusion operation is already in progress for this user", r.URL.Path)
		return
	}

	// Re-read memberships INSIDE the advisory lock.
	// If empty now but non-empty in the pre-check, a concurrent revert completed
	// while we were waiting for the lock — return 409 Conflict (idempotent).
	memberships, err := h.DB.GetFusionMembershipsForMergedTx(ctx, flipTx, id)
	if err != nil {
		slog.Error("revert-fusion: get memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "get memberships failed", r.URL.Path)
		return
	}
	if len(memberships) == 0 {
		// Pre-check had memberships; under-lock they are gone — concurrent revert won.
		httputil.WriteError(w, http.StatusConflict, "Conflict", "activity already reverted by concurrent request", r.URL.Path)
		return
	}

	// Collect source IDs via zwei Wege:
	// 1. parent_id-Query (V1-Sources haben parent_id = id) — must run inside lock TX
	// 2. Memberships already read above (V2-Sources haben parent_id=NULL)
	seenIDs := make(map[string]struct{})
	var sourceIDs []string

	// Weg 1: parent_id (V1) — read inside the TX so we see consistent state
	v1Rows, qErr := flipTx.Query(ctx,
		`SELECT id FROM activities WHERE parent_id = $1 AND user_id = $2`, id, userID,
	)
	if qErr != nil {
		slog.Error("revert-fusion: query parent_id children failed", "merged_id", id, "error", qErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "query V1 sources failed", r.URL.Path)
		return
	}
	for v1Rows.Next() {
		var sid string
		if err := v1Rows.Scan(&sid); err == nil {
			if _, dup := seenIDs[sid]; !dup {
				seenIDs[sid] = struct{}{}
				sourceIDs = append(sourceIDs, sid)
			}
		}
	}
	v1Rows.Close()

	// Weg 2: Memberships (V2 — sources haben keine parent_id)
	for _, m := range memberships {
		if _, dup := seenIDs[m.SourceID]; !dup {
			seenIDs[m.SourceID] = struct{}{}
			sourceIDs = append(sourceIDs, m.SourceID)
		}
	}

	// (a) Only undo links to this fusion. A group-mode membership may
	// predate the leg guard and still have its original multisport parent.
	// NOT EXISTS guard: if a source is also referenced by another fusion (merged_id != id),
	// its parent_id is left unchanged — it remains hidden under that other merged activity.
	// The cross-fusion guard reads activity_fusion_memberships directly.
	if len(sourceIDs) > 0 {
		if _, err := flipTx.Exec(ctx,
			`UPDATE activities SET parent_id = NULL
			 WHERE id = ANY($1) AND user_id = $2 AND parent_id = $3::uuid
			   AND NOT EXISTS (
			       SELECT 1 FROM activity_fusion_memberships
			       WHERE source_id = activities.id AND merged_id != $3::uuid
			   )`,
			sourceIDs, userID, id,
		); err != nil {
			slog.Error("revert-fusion: reset V2 sources failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "reset V2 failed", r.URL.Path)
			return
		}
	}

	// (b) Reset parent_id on any source that still points at the merged activity.
	// Applies to both V1 (always set parent_id=merged on sources) and V2-legacy-mode
	// (the default V2 path without group context, which also sets parent_id).
	// For V2-group-mode (group_id in the request), parent_id was never set and this UPDATE is a no-op.
	// CASCADE on DELETE activities removes the fusion from recording_group_members; the DEFERRED
	// trigger recomputes is_group_secondary + primary_activity_id.
	if _, err := flipTx.Exec(ctx,
		`UPDATE activities SET parent_id = NULL WHERE parent_id = $1 AND user_id = $2`,
		id, userID,
	); err != nil {
		slog.Error("revert-fusion: restore V1 sources failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "restore V1 failed", r.URL.Path)
		return
	}

	// (c) Restore photos to their original source activities so the subsequent
	// DeleteActivity(mergedID) does NOT CASCADE-delete them. Runs inside flipTx to
	// preserve atomicity — if the restore fails the entire revert rolls back, memberships
	// remain intact, and the user gets a 500 they can retry. Photos without
	// source_activity_id (uploaded directly to the merged activity, not reassigned during
	// fusion) have no origin to restore to and will be CASCADE-deleted when the merged
	// activity row is deleted post-commit.
	// user_id filter: defense-in-depth, mirrors the copyRelatedTablesUnion reassign.
	if _, err := flipTx.Exec(ctx,
		`UPDATE activity_photos
		 SET activity_id = source_activity_id,
		     source_activity_id = NULL
		 WHERE activity_id = $1
		   AND user_id = $2
		   AND source_activity_id IS NOT NULL`,
		id, userID,
	); err != nil {
		slog.Error("revert-fusion: restore photos failed", "merged_id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error",
			"restore photos failed", r.URL.Path)
		return
	}

	// (d) Memberships DELETE runs before DeleteActivity so RevertFusion leaves the DB in a
	// consistent state for any observer (tests, operators) between the two steps.
	if err := database.DeleteFusionMembershipsForMerged(ctx, flipTx, id); err != nil {
		slog.Error("revert-fusion: delete memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "delete memberships failed", r.URL.Path)
		return
	}

	// Commit — parent_id flip + photo-restore + memberships-delete happen atomically.
	// Post-commit work (cleanupActivityFiles, DELETE streams, DeleteActivity,
	// candidate + cache invalidation, best-efforts recompute) runs outside the tx.
	// If the process crashes after this Commit but before DeleteActivity the merged
	// activity is orphaned — the Exit-Gate SQL (Task 8) detects this; recovery is manual.
	if err := flipTx.Commit(ctx); err != nil {
		slog.Error("revert-fusion: commit flip tx failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "commit failed", r.URL.Path)
		return
	}

	// Use a fresh bounded non-cancellable context after flipTx has committed so
	// a client disconnect cannot orphan the merged activity row, and lock wait
	// time never consumes the file/stream/row deletion budget.
	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer deleteCancel()

	// Clean up ShadowFS files before deleting the fusion result.
	h.cleanupActivityFiles(deleteCtx, userID, id)

	// Delete streams explicitly under the activity's stream lock before deleting
	// the activity row (reliable on compressed TimescaleDB chunks). Non-fatal:
	// activity deletion is still attempted on error.
	if err := h.DB.DeleteStreamsLocked(deleteCtx, id); err != nil {
		slog.Warn("revert-fusion: delete streams failed (continuing with activity delete)", "error", err)
	}

	// Delete the merged activity row; activities whose group decision uses
	// it as source are queued for a re-check in the same transaction. Treat
	// ErrActivityNotFound as idempotent success in case an out-of-band
	// deletion removed the row already.
	if err := h.DB.DeleteActivity(deleteCtx, userID, id); err != nil && !errors.Is(err, database.ErrActivityNotFound) {
		slog.Error("revert-fusion: delete result failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete fusion result", r.URL.Path)
		return
	}
	unlockPostProcess()

	// Remove cached fusion candidate entries and invalidate heatmap coverage
	// cache using a fresh short budget independent of deletion duration.
	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cacheCancel()
	if err := h.DB.DeleteFusionCandidatesForActivity(cacheCtx, id); err != nil {
		slog.Warn("revert-fusion: delete cached candidates failed", "id", id, "error", err)
	}
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)

	// Recompute best efforts for restored source activities sequentially in a
	// single background job to avoid competing for the same user lock.
	if h.BestEfforts != nil && len(sourceIDs) > 0 {
		restoreIDs := append([]string(nil), sourceIDs...)
		svc := h.BestEfforts
		shutdown.Go("best-efforts-fusion-restore:"+id, func(bgCtx context.Context) {
			jobCtx, jobCancel := context.WithTimeout(bgCtx, 2*time.Minute)
			defer jobCancel()
			for _, actID := range restoreIDs {
				if jobCtx.Err() != nil {
					return
				}
				func(targetID string) {
					unlockRestore, err := h.DB.AcquireActivityPostProcessLock(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: acquire postprocess lock for best efforts failed", "id", targetID, "error", err)
						return
					}
					defer unlockRestore()

					info, err := h.DB.GetBestEffortActivityInfo(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: get best effort info failed", "id", targetID, "error", err)
						return
					}
					if info == nil {
						return
					}
					stream, _, err := h.DB.GetEffectiveStreamPoints(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: get stream points failed", "id", targetID, "error", err)
						return
					}
					if _, err := svc.ComputeForActivity(jobCtx, *info, stream); err != nil {
						slog.Warn("revert-fusion: compute best efforts failed", "id", targetID, "error", err)
					}
				}(actID)
			}
		})
	}

	w.WriteHeader(http.StatusNoContent)
}
