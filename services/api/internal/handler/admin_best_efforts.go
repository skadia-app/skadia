// All handlers in this file MUST be registered inside the admin middleware group.
// They do NOT perform their own admin role check — they rely on RequireAdmin() middleware.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

type allUsersBestEffortsDB interface {
	ForEachUser(ctx context.Context, fn func(context.Context, string) error) error
	UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error
	UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error
	UpdateBackgroundJobMetadata(ctx context.Context, jobID string, metadata []byte) error
	CompleteBackgroundJob(ctx context.Context, jobID string, failed bool, errorText string) error
}

type allUsersBestEffortsService interface {
	RecalcAll(ctx context.Context, userID string, progressFn bestefforts.RecalcProgressFunc) error
	RecalcAllFromCheckpoint(ctx context.Context, userID, afterActivityID string, progressFn bestefforts.RecalcProgressFunc) error
}

type allUsersBestEffortsCheckpoint struct {
	LastUserID     string   `json:"last_user_id,omitempty"`
	LastActivityID string   `json:"last_activity_id,omitempty"`
	UserDone       int      `json:"user_done,omitempty"`
	UserTotal      int      `json:"user_total,omitempty"`
	DoneUsers      int      `json:"done_users"`
	TotalUsers     int      `json:"total_users"`
	FailedUsers    int      `json:"failed_users,omitempty"`
	DoneUserIDs    []string `json:"done_user_ids,omitempty"`
}

// RecalcAllUsersBestEfforts starts a background job that recomputes best efforts
// for every user. Uses a fixed "system" user ID as job guard so only one run can
// be active at a time regardless of which admin triggers it.
//
// POST /api/v1/admin/best-efforts/recalc-all
func (h *Handler) RecalcAllUsersBestEfforts(w http.ResponseWriter, r *http.Request) {
	if h.BestEfforts == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "best efforts service not available", r.URL.Path)
		return
	}

	entityName := "Bestleistungen (alle User)"
	// Use fixed "system" user so the job guard prevents parallel runs regardless of which admin triggers it.
	systemUser := "00000000-0000-0000-0000-000000000000"
	jobID, created, err := h.registerJobGuarded(dbaccount.System(r.Context(), dbaccount.Jobs), systemUser,
		"recalc_best_efforts_all", nil, &entityName, 0)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Job creation failed", publicerr.Text(err), r.URL.Path)
		return
	}
	if !created {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "already_running",
			"job_id": jobID,
		})
		return
	}

	svc := h.BestEfforts
	h.goLegacyJob(context.Background(), jobID, "recalc_best_efforts_all", systemUser, func(ctx context.Context) {
		runAllUsersBestEffortsRecalc(ctx, h.DB, svc, jobID)
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status": "started",
		"job_id": jobID,
	})
}

func runAllUsersBestEffortsRecalc(ctx context.Context, db allUsersBestEffortsDB, svc allUsersBestEffortsService, jobID string) {
	runAllUsersBestEffortsRecalcFromCheckpoint(ctx, db, svc, jobID, allUsersBestEffortsCheckpoint{})
}

func runAllUsersBestEffortsRecalcFromCheckpoint(ctx context.Context, db allUsersBestEffortsDB, svc allUsersBestEffortsService, jobID string, checkpoint allUsersBestEffortsCheckpoint) {
	var users []string
	iterErr := db.ForEachUser(ctx, func(_ context.Context, userID string) error {
		users = append(users, userID)
		return nil
	})
	totalUsers := len(users)
	_ = db.UpdateBackgroundJobTotal(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(totalUsers))

	var doneUsers int
	failedUsers := checkpoint.FailedUsers
	var firstUserErr string
	doneUserIDs := append([]string(nil), checkpoint.DoneUserIDs...)
	doneUserSet := make(map[string]bool, len(doneUserIDs))
	for _, userID := range doneUserIDs {
		doneUserSet[userID] = true
	}

	resumeUserID := checkpoint.LastUserID
	legacy := len(doneUserIDs) == 0 && slices.Contains(users, resumeUserID)
	resumeAfterActivityID := checkpoint.LastActivityID
	for _, userID := range users {
		if ctx.Err() != nil {
			iterErr = ctx.Err()
			break
		}
		if doneUserSet[userID] {
			doneUsers++
			continue
		}
		afterActivityID := ""
		if resumeUserID != "" {
			if userID != resumeUserID {
				if legacy && doneUsers < checkpoint.DoneUsers {
					doneUsers++
					doneUserIDs = append(doneUserIDs, userID)
					doneUserSet[userID] = true
					continue
				}
			} else {
				if checkpoint.UserTotal > 0 && checkpoint.UserDone >= checkpoint.UserTotal {
					doneUsers++
					doneUserIDs = append(doneUserIDs, userID)
					doneUserSet[userID] = true
					resumeUserID = ""
					resumeAfterActivityID = ""
					continue
				}
				afterActivityID = resumeAfterActivityID
				resumeUserID = ""
				resumeAfterActivityID = ""
			}
		}
		var lastProgress bestefforts.RecalcProgress
		if err := svc.RecalcAllFromCheckpoint(dbaccount.As(ctx, userID), userID, afterActivityID, func(ctx context.Context, progress bestefforts.RecalcProgress) {
			lastProgress = progress
			updateAllUsersBestEffortsCheckpoint(ctx, db, jobID, allUsersBestEffortsCheckpoint{
				LastUserID:     userID,
				LastActivityID: progress.LastProcessedActivityID,
				UserDone:       progress.Done,
				UserTotal:      progress.Total,
				DoneUsers:      doneUsers,
				TotalUsers:     totalUsers,
				FailedUsers:    failedUsers,
				DoneUserIDs:    doneUserIDs,
			})
		}); err != nil {
			if ctx.Err() != nil {
				// Stopped mid-user: the user is not done; the checkpoint
				// written by the progress callback stays the resume point.
				iterErr = ctx.Err()
				break
			}
			failedUsers++
			if firstUserErr == "" {
				firstUserErr = publicerr.Text(err)
			}
			slog.Warn("all-users best-efforts recalc failed for user", "user_id", userID, "error", err)
		}
		doneUsers++
		if !doneUserSet[userID] {
			doneUserIDs = append(doneUserIDs, userID)
			doneUserSet[userID] = true
		}
		_ = db.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(doneUsers))
		updateAllUsersBestEffortsCheckpoint(dbaccount.System(ctx, dbaccount.Jobs), db, jobID, allUsersBestEffortsCheckpoint{
			LastUserID:     userID,
			LastActivityID: lastProgress.LastProcessedActivityID,
			UserDone:       lastProgress.Done,
			UserTotal:      lastProgress.Total,
			DoneUsers:      doneUsers,
			TotalUsers:     totalUsers,
			FailedUsers:    failedUsers,
			DoneUserIDs:    doneUserIDs,
		})
	}

	if keepRowForHandOver(ctx) {
		// recalc_best_efforts_all is resumable: the reaper hands the row to a
		// live worker, which continues from the checkpoint.
		slog.Info("all-users best-efforts recalc stopped, left for resume", "job_id", jobID, "reason", legacyJobStopCode(ctx))
		return
	}
	if code := legacyJobStopCode(ctx); code != "" {
		_ = db.CompleteBackgroundJob(dbaccount.System(context.Background(), dbaccount.Jobs), jobID, true, code)
		return
	}
	failed := iterErr != nil || failedUsers > 0
	errText := allUsersBestEffortsErrorText(failedUsers, firstUserErr, iterErr)
	_ = db.CompleteBackgroundJob(dbaccount.System(context.Background(), dbaccount.Jobs), jobID, failed, errText)
}

func updateAllUsersBestEffortsCheckpoint(ctx context.Context, db allUsersBestEffortsDB, jobID string, checkpoint allUsersBestEffortsCheckpoint) {
	encoded, err := json.Marshal(checkpoint)
	if err != nil {
		slog.Warn("all-users best-efforts checkpoint marshal failed", "error", err)
		return
	}
	if err := db.UpdateBackgroundJobMetadata(ctx, jobID, encoded); err != nil {
		slog.Warn("all-users best-efforts checkpoint update failed", "job_id", jobID, "error", err)
	}
}

func allUsersBestEffortsErrorText(failedUsers int, firstUserErr string, iteratorErr error) string {
	switch {
	case failedUsers == 0 && iteratorErr == nil:
		return ""
	case failedUsers == 0:
		return publicerr.Text(iteratorErr)
	}

	userSummary := fmt.Sprintf("%d user recalcs failed; first error: %s", failedUsers, firstUserErr)
	if failedUsers == 1 {
		userSummary = fmt.Sprintf("1 user recalc failed; first error: %s", firstUserErr)
	}
	if firstUserErr == "" {
		userSummary = fmt.Sprintf("%d user recalcs failed", failedUsers)
		if failedUsers == 1 {
			userSummary = "1 user recalc failed"
		}
	}
	if iteratorErr != nil {
		return fmt.Sprintf("%s; iteration error: %v", userSummary, publicerr.Text(iteratorErr))
	}
	return userSummary
}
