package handler

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// BackfillDeveloperFieldColumns promotes Suunto developer-field values from
// activity_streams.developer_fields JSONB into dedicated activity columns.
//
// Stream columns (radar_vehicle_count, radar_nearest_range_m, etc.) cannot be
// backfilled via direct SQL UPDATE because activity_streams uses TimescaleDB
// columnar compression; UPDATEs on compressed chunks are not supported.
// For those columns, a full recompute from the original FIT file is needed.
//
// POST /api/v1/admin/backfill-developer-field-columns
// Optional query param: ?user_id= to restrict to a single user.
func (h *Handler) BackfillDeveloperFieldColumns(w http.ResponseWriter, r *http.Request) {
	_, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	if !h.DB.Accounts.AllowsAdminWork(ctx) {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "admin required", r.URL.Path)
		return
	}

	// Resolve the set of user IDs to process.
	targetUserID := r.URL.Query().Get("user_id")
	var userIDs []string
	if targetUserID != "" {
		userIDs = []string{targetUserID}
	} else {
		var err error
		userIDs, err = h.DB.ListActiveUserIDs(dbaccount.System(ctx, dbaccount.Upkeep))
		if err != nil {
			slog.Error("backfill dev columns: list active users failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list users", r.URL.Path)
			return
		}
	}

	if len(userIDs) == 0 {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"updated_activities": 0})
		return
	}

	// Return immediately; run backfill in background.
	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"users_queued": len(userIDs),
		"note":         "stream columns (radar, running_smoothness, glucose) require a full recompute from FIT — only activity-level Suunto columns are backfilled here",
	})

	shutdown.Go("backfill-dev-columns", func(bgCtx context.Context) {
		totalUpdated := int64(0)

		_, err := h.DB.RunUserWork(bgCtx, userIDs, func(account context.Context, uid string) (bool, error) {
			userCtx, cancel := context.WithTimeout(account, 5*time.Minute)
			updated, err := backfillSuuntoColumnsForUser(userCtx, h, uid)
			cancel()
			totalUpdated += updated
			return err == nil, err
		})
		if err != nil {
			slog.Error("backfill dev columns: failed", "error", err)
			return
		}

		slog.Info("backfill dev columns: completed",
			"users", len(userIDs),
			"updated_activities", totalUpdated,
		)
	})
}

// backfillSuuntoColumnsForUser runs the Suunto CTE-based UPDATE for a single user.
// Returns the number of activity rows updated.
//
// Stream values are used as stored: the importer applies developer field
// Scale and Offset and marks the rows, and RunDeveloperFieldReimport re-reads
// older imports from their original FIT files. A value is skipped when its row
// lacks the scaled-format marker and any known definition of the field is an
// integer field with a Scale or Offset, because such a value may still be raw.
// This is not narrowed per activity via activity_developer_apps: that table
// lists known apps only, stream keys do not record their app, and one app can
// define the same field both scaled and unscaled.
//
// recovery_time is converted to hours using the units declared by the
// activity's developer field definition, mirroring normalizeRecoveryTimeHours
// in the FIT importer: seconds and minutes are converted, any other unit is
// taken as hours.
func backfillSuuntoColumnsForUser(ctx context.Context, h *Handler, userID string) (int64, error) {
	tag, err := h.DB.Pool.Exec(ctx, `
		WITH possibly_raw AS (
		    -- Fields with an integer definition that applies Scale or Offset.
		    SELECT
		        COALESCE(bool_or(d.field_name = 'estimated_vo2_max'), false) AS vo2max,
		        COALESCE(bool_or(d.field_name = 'peak_epoc'), false) AS epoc,
		        COALESCE(bool_or(d.field_name = 'recovery_time'), false) AS recovery
		    FROM developer_field_definitions d
		    WHERE d.field_name IN ('estimated_vo2_max', 'peak_epoc', 'recovery_time')
		      AND `+database.DeveloperFieldScalesIntegerSQL+`
		),
		suunto_raw AS (
		    SELECT s.activity_id,
		        (array_agg(s.developer_fields->>'estimated_vo2_max' ORDER BY s.time DESC)
		            FILTER (WHERE s.developer_fields->>'estimated_vo2_max' IS NOT NULL
		                      AND (s.developer_fields ? $2 OR NOT pr.vo2max)))[1]::real AS vo2max,
		        (array_agg(s.developer_fields->>'peak_epoc' ORDER BY s.time DESC)
		            FILTER (WHERE s.developer_fields->>'peak_epoc' IS NOT NULL
		                      AND (s.developer_fields ? $2 OR NOT pr.epoc)))[1]::real AS epoc,
		        (array_agg(s.developer_fields->>'recovery_time' ORDER BY s.time DESC)
		            FILTER (WHERE s.developer_fields->>'recovery_time' IS NOT NULL
		                      AND (s.developer_fields ? $2 OR NOT pr.recovery)))[1]::real AS recovery
		    FROM activity_streams s
		    CROSS JOIN possibly_raw pr
		    WHERE s.activity_id IN (
		        SELECT id FROM activities
		        WHERE user_id = $1
		          AND (suunto_vo2max IS NULL OR suunto_peak_epoc IS NULL OR suunto_recovery_time_h IS NULL)
		    )
		      AND s.developer_fields IS NOT NULL
		    GROUP BY s.activity_id
		),
		suunto_vals AS (
		    SELECT r.activity_id, r.vo2max, r.epoc,
		        CASE
		            WHEN u.units IN ('s', 'sec', 'secs', 'second', 'seconds') THEN r.recovery / 3600.0
		            WHEN u.units IN ('min', 'mins', 'minute', 'minutes') THEN r.recovery / 60.0
		            ELSE r.recovery
		        END AS recovery
		    FROM suunto_raw r
		    LEFT JOIN LATERAL (
		        SELECT lower(btrim(d.units)) AS units
		        FROM activity_developer_apps ada
		        JOIN developer_field_definitions d ON d.application_id = ada.application_id
		        WHERE ada.activity_id = r.activity_id
		          AND d.field_name = 'recovery_time'
		        ORDER BY d.id
		        LIMIT 1
		    ) u ON true
		)
		UPDATE activities a SET
		    suunto_vo2max          = COALESCE(sv.vo2max,   a.suunto_vo2max),
		    suunto_peak_epoc       = COALESCE(sv.epoc,     a.suunto_peak_epoc),
		    suunto_recovery_time_h = COALESCE(sv.recovery, a.suunto_recovery_time_h)
		FROM suunto_vals sv
		WHERE a.id = sv.activity_id
		  AND (sv.vo2max IS NOT NULL OR sv.epoc IS NOT NULL OR sv.recovery IS NOT NULL)
	`, userID, model.DeveloperFieldsFormatKey)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
