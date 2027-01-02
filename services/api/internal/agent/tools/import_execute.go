package tools

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agentimport"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// The audit keeps only fixed results in request order. No names from a
// file, service IDs, titles or descriptions are needed for a replay.
type importResult struct {
	entryStatus
	Ignored bool         `json:"ignored,omitempty"`
	Lines   int          `json:"line_count,omitempty"`
	Choices []lineChoice `json:"lines,omitempty"`
}

type lineChoice struct {
	Number   int     `json:"number"`
	Points   int     `json:"points"`
	Distance float64 `json:"distance_m"`
}

func invalidImport(reason string) importResult {
	return importResult{State: "rejected", Reason: reason}
}

func refusedImport(err error) importResult {
	if choice, ok := errors.AsType[*agentimport.LineError](err); ok {
		out := invalidImport("choose_line")
		out.Lines = len(choice.Lines)
		for _, l := range choice.Lines[:min(len(choice.Lines), 100)] {
			out.Choices = append(out.Choices, lineChoice{l.Number, l.Points, l.DistanceM})
		}
		return out
	}
	switch {
	case errors.Is(err, database.ErrImportEntryTwice):
		return invalidImport("duplicate_external_id")
	case errors.Is(err, database.ErrImportEntryName):
		return invalidImport("invalid_external_id")
	case errors.Is(err, database.ErrAgentFileUnknown):
		return invalidImport("unknown_file")
	case errors.Is(err, database.ErrGPXTags):
		return invalidImport("tags_gone")
	case errors.Is(err, database.ErrNotRecording):
		return invalidImport("not_a_recording")
	case errors.Is(err, agentimport.ErrNotGPX):
		return invalidImport("not_gpx")
	case errors.Is(err, routing.ErrGPXSize):
		return invalidImport("too_large")
	case errors.Is(err, agentimport.ErrRouteDetails), errors.Is(err, database.ErrImportDetails):
		return invalidImport("invalid_details")
	default:
		return invalidImport("invalid_gpx")
	}
}

func noImports(results []importResult) error {
	data, _ := json.Marshal(results)
	return agent.ToolInputError("no usable entries: " + string(data))
}

func executeImports(ctx context.Context, d *WriteExecutionDeps, user string, _ json.RawMessage) (any, error) {
	b := d.imports
	if b == nil || b.access == "" || agent.AccessFrom(ctx).ExternalID() != b.access {
		return nil, agent.ErrToolForbidden
	}
	results := slices.Clone(b.results)
	// File storage and origins are private to the account role. Return to it
	// inside the same transaction, before recording the result of the call.
	_, err := dbaccount.FollowUp(ctx, d.Tx, func(account context.Context) error {
		return b.save(account, d, user, results)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"entries": results}, nil
}

func (b *importBatch) save(ctx context.Context, d *WriteExecutionDeps, user string, results []importResult) error {
	var accepted []database.ImportAcceptance
	var err error
	if b.routes != nil {
		accepted, err = b.routes.SaveTx(ctx, d.Tx, b.source)
	} else {
		accepted, err = database.AcceptRecordingsTx(ctx, d.Tx, user, b.access, b.source, b.recordings)
	}
	if err != nil {
		return err
	}
	usable, waiting := false, false
	for i, a := range accepted {
		pos := b.positions[i]
		if a.Err != nil {
			results[pos] = refusedImport(a.Err)
			continue
		}
		usable = true
		waiting = waiting || a.State == database.ImportWaiting || a.State == database.ImportFinishing
		results[pos] = importResult{entryStatus: statusOf("", a.ImportStatus), Ignored: a.Ignored}
	}
	if !usable {
		return noImports(results)
	}
	if waiting && b.routes == nil {
		*d.AfterCommit = append(*d.AfterCommit, func(call context.Context) {
			if _, err := tasks.StartUserRun(call, user, agentimport.TaskKey, nil); err != nil && !errors.Is(err, tasks.ErrNoEngine) {
				slog.Warn("start recording import", "error", err)
			}
		})
	}
	return nil
}
