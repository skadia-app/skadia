package handler

import (
	"context"
	"errors"

	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agentimport"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// AgentImportTaskDefinition limits concurrent parsing on this server in
// addition to the cluster limit. Each run also holds a database connection.
func (h *Handler) AgentImportTaskDefinition() tasks.Definition {
	slot := new(agentimport.RecordingSlot)
	return tasks.Definition{
		Key: agentimport.TaskKey, Scope: tasks.ScopeUser, Locality: tasks.Cluster, Resource: tasks.ResourceUserFetch,
		MaxRuntime: time.Hour, OwnNotices: true,
		VolumesFn: func(context.Context, pgx.Tx) ([]string, error) { return h.originalVolumes(), nil },
		Run: func(ctx context.Context, rc tasks.RunContext) error {
			service := agentimport.Recordings{Slot: slot, DB: h.DB, Service: h.ImportService, Files: h.ShadowFS, ReadTime: 5 * time.Minute,
				Right: func(a *database.ExternalAccess) bool { return agent.ExternalRights(a).CanChange(agent.ScopeActivities) }}
			result, err := service.Run(ctx, rc.UserID, time.Now().Add(30*time.Minute), func(done, all int) {
				if done == 0 {
					rc.Reporter.SetTotal(int64(all))
				}
				rc.Reporter.SetProgress(int64(done))
			})
			switch {
			case err != nil:
				return err
			case result.Broken:
				return errors.New("recording imports repeatedly failed")
			case result.Tried == 0:
				return tasks.ErrNothingToDo
			default:
				return nil
			}
		},
	}
}

// StartDueAgentImports also collects files for accounts without any pending work.
func (h *Handler) StartDueAgentImports(ctx context.Context) error {
	return h.DB.ForEachAgentImportAccount(ctx, func(ctx context.Context, userID string) error {
		due, err := h.DB.AgentImportDue(ctx, userID)
		if err != nil || !due {
			return err
		}
		_, err = tasks.StartUserRun(ctx, userID, agentimport.TaskKey, nil)
		return err
	})
}
