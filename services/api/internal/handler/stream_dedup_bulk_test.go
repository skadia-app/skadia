package handler

import (
	"testing"
)

// srQueuedBulk returns whether the activity has a queued derived recompute
// and whether it is marked as bulk work.
func (e *rvtEnv) srQueuedBulk(id string) (queued, bulk bool) {
	e.t.Helper()
	rows := e.srRows(`SELECT bulk::text FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
	if len(rows) == 0 {
		return false, false
	}
	return true, rows[0] == "true"
}

// The stream dedup batch runs over many activities: when its lift step
// re-evaluates the totals, the derived recompute it queues is bulk work,
// while a single lift reprocess of the activity queues it as interactive.
func TestStreamDedup_LiftReevaluationQueuesBulkRecompute(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	id, applied := e.staleAutoGPS()
	e.exec(`UPDATE user_enrichment_settings SET enable_lift_detection = true WHERE user_id = $1`, e.userID)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID)

	if err := e.h.recomputeDerivedFromStoredStreams(e.ctx, id, e.userID, "hiking", true, nil); err != nil {
		t.Fatalf("recomputeDerivedFromStoredStreams: %v", err)
	}
	e.assertReevaluated(id, applied, "stream dedup")
	if queued, bulk := e.srQueuedBulk(id); !queued || !bulk {
		t.Fatalf("stream dedup: queued %v bulk %v, want a bulk derived recompute", queued, bulk)
	}

	// Control: the same re-evaluation from a single reprocess is not bulk.
	e.makeStale(id)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID)
	if err := e.h.reprocessActivity(e.ctx, id, e.userID, map[string]bool{"lifts": true}, 0, false, nil); err != nil {
		t.Fatalf("interactive lift reprocess: %v", err)
	}
	e.assertReevaluated(id, applied, "lifts reprocess")
	if queued, bulk := e.srQueuedBulk(id); !queued || bulk {
		t.Fatalf("lifts reprocess: queued %v bulk %v, want an interactive derived recompute", queued, bulk)
	}
}
