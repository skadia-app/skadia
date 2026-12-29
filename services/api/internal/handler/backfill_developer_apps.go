package handler

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// backfillDeveloperAppsRow is the result of a single backfill query row.
type backfillDeveloperAppsRow struct {
	ActivityID string
	AppIDHex   string
	UserID     string
}

// BackfillDeveloperApps backfills activity_developer_apps for all activities
// that have developer field definitions with known application IDs but no
// corresponding entry in activity_developer_apps yet.
//
// POST /api/v1/admin/backfill-developer-apps
func (h *Handler) BackfillDeveloperApps(w http.ResponseWriter, r *http.Request) {
	_, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	if !h.DB.Accounts.AllowsAdminWork(ctx) {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "admin required", r.URL.Path)
		return
	}

	// Load all activity IDs that have developer_fields in streams
	// and have matching developer_field_definitions with application_id,
	// but lack an activity_developer_apps entry.
	type activityUser struct {
		ActivityID string
		UserID     string
		StartedAt  time.Time
	}

	// Discovery query: find activities that have developer fields with known
	// application_ids but no activity_developer_apps entry yet.
	//
	// Fix #3: The inner subquery uses DISTINCT ON (activity_id) so
	// jsonb_object_keys is evaluated on only ONE stream row per activity,
	// instead of the full 10k+ rows that TimescaleDB-compressed chunks can have.
	activities, err := database.CollectWork[activityUser](ctx, h.DB.Pool, `
		SELECT DISTINCT a.id::text, a.user_id::text, a.started_at
		FROM activities a
		WHERE EXISTS (
			SELECT 1
			FROM (
			    SELECT DISTINCT ON (activity_id) activity_id, developer_fields
			    FROM activity_streams
			    WHERE activity_id = a.id
			      AND developer_fields IS NOT NULL
			    ORDER BY activity_id
			) s
			JOIN developer_field_definitions dfd
			    ON dfd.field_name IN (SELECT jsonb_object_keys(s.developer_fields - $1::text))
			WHERE dfd.application_id IS NOT NULL
		)
		AND NOT EXISTS (
			SELECT 1 FROM activity_developer_apps ada WHERE ada.activity_id = a.id
		)
		ORDER BY a.started_at DESC
	`, model.DeveloperFieldsFormatKey)
	if err != nil {
		slog.Error("backfill developer apps: failed to list activities", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activities", r.URL.Path)
		return
	}

	if len(activities) == 0 {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"processed": 0, "inserted": 0})
		return
	}

	// Return immediately; run backfill in background.
	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"queued": len(activities),
	})

	shutdown.Go("developer-apps:"+uuid.NewString(), func(worker context.Context) {
		processed, inserted, failed, skipped := 0, 0, 0, 0
		for batchStart := 0; batchStart < len(activities); {
			if worker.Err() != nil {
				break
			}
			owner := activities[batchStart].UserID
			end := batchStart + 1
			for end < len(activities) && end-batchStart < 50 && activities[end].UserID == owner {
				end++
			}
			batch := activities[batchStart:end]
			batchStart = end
			bgCtx := dbaccount.As(worker, owner)
			// Collect activity IDs for this batch.
			activityIDs := make([]string, len(batch))
			for i, au := range batch {
				activityIDs[i] = au.ActivityID
			}

			// Build user/startedAt lookup for this batch.
			userByActivity := make(map[string]activityUser, len(batch))
			for _, au := range batch {
				userByActivity[au.ActivityID] = au
			}

			// Query developer app matches for this batch.
			//
			// Fix #3: Use DISTINCT ON (activity_id) to read only ONE row per activity
			// instead of evaluating jsonb_object_keys on every stream row (up to 10k+
			// rows per activity). This is critical for TimescaleDB-compressed chunks.
			//
			// Fix #15: ORDER BY activity_id for deterministic results.
			//
			// Note (#2 limitation): developer_field_definitions has no activity_id
			// column, so we still join by field_name. Field-name collisions across
			// apps (e.g. two apps both named "Power") are a V1 limitation — they will
			// produce extra rows that may match additional apps beyond the actual one.
			// Mitigated in practice because LookupDeveloperApp filters to known apps.
			batchRows, err := h.DB.Pool.Query(bgCtx, `
				SELECT DISTINCT
				    s.activity_id::text,
				    encode(dfd.application_id, 'hex') AS app_id_hex,
				    a.user_id::text
				FROM (
				    SELECT DISTINCT ON (activity_id) activity_id, developer_fields
				    FROM activity_streams
				    WHERE activity_id = ANY($1::uuid[])
				      AND developer_fields IS NOT NULL
				    ORDER BY activity_id
				) s
				JOIN developer_field_definitions dfd
				    ON dfd.field_name IN (SELECT jsonb_object_keys(s.developer_fields - $2::text))
				JOIN activities a ON a.id = s.activity_id
				WHERE dfd.application_id IS NOT NULL AND a.user_id=$3
				ORDER BY s.activity_id
			`, activityIDs, model.DeveloperFieldsFormatKey, owner)
			var batchResults []backfillDeveloperAppsRow
			if err == nil {
				batchResults, err = pgx.CollectRows(batchRows, pgx.RowToStructByPos[backfillDeveloperAppsRow])
			}
			if worker.Err() != nil {
				break
			}
			if err != nil {
				slog.Error("backfill developer apps: batch query failed", "batch_start", batchStart-len(batch), "error", err)
				failed += len(batch)
				continue
			}

			// Process each (activity, app) pair.
			outcomes := make(map[string]bool, len(batch))
			for _, row := range batchResults {
				if worker.Err() != nil {
					break
				}
				appName, appCategory, known := fitimport.LookupDeveloperApp(row.AppIDHex)
				if !known {
					// Unknown app — skip device resolution but still record what we found.
					slog.Debug("backfill developer apps: unknown app, skipping",
						"activity_id", row.ActivityID, "app_id_hex", row.AppIDHex)
					continue
				}

				if _, seen := outcomes[row.ActivityID]; !seen {
					outcomes[row.ActivityID] = true
				}
				// Determine seenAt from the activity.
				var seenAt time.Time
				if au, ok := userByActivity[row.ActivityID]; ok {
					seenAt = au.StartedAt
				} else {
					seenAt = time.Now()
				}

				added, err := h.recordDeveloperApp(bgCtx, row, appName, appCategory, seenAt)
				if added {
					inserted++
				}
				if err != nil {
					outcomes[row.ActivityID] = false
					slog.Error("backfill developer apps: record failed", "activity_id", row.ActivityID, "app_id_hex", row.AppIDHex, "error", err)
				}
			}

			if worker.Err() != nil {
				break
			}
			skipped += len(batch) - len(outcomes)
			for _, ok := range outcomes {
				if ok {
					processed++
				} else {
					failed++
				}
			}
		}
		attrs := []any{"total", len(activities), "processed_activities", processed, "skipped", skipped, "failed", failed, "unfinished", len(activities) - processed - skipped - failed, "inserted", inserted}
		switch {
		case worker.Err() != nil:
			slog.Warn("backfill developer apps: stopped", attrs...)
		case failed > 0:
			slog.Error("backfill developer apps: incomplete", attrs...)
		default:
			slog.Info("backfill developer apps: completed", attrs...)
		}
	})
}

// A device or link error can follow a successful app insert. Report both
// so the batch counts the insert and still marks the activity incomplete.
func (h *Handler) recordDeveloperApp(ctx context.Context, row backfillDeveloperAppsRow, name, category string, seenAt time.Time) (bool, error) {
	appID, err := hex.DecodeString(row.AppIDHex)
	if err != nil {
		return false, fmt.Errorf("decode application id: %w", err)
	}
	apps := []model.DeveloperAppRecord{{ApplicationID: appID, AppName: name, AppCategory: category}}
	if err := h.DB.InsertDeveloperApps(ctx, row.ActivityID, apps); err != nil {
		return false, fmt.Errorf("insert app: %w", err)
	}
	deviceID, err := h.DB.UpsertHWDevice(ctx, model.DeviceUpsert{UserID: row.UserID, Type: "sensor", ProductName: name, SeenAt: seenAt})
	if err != nil {
		return true, fmt.Errorf("upsert device: %w", err)
	}
	if deviceID != "" {
		if err := h.DB.SetDeveloperAppDeviceID(ctx, row.ActivityID, appID, deviceID); err != nil {
			return true, fmt.Errorf("link device: %w", err)
		}
	}
	return true, nil
}
