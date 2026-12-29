package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// Event payloads are JSON objects. Two payloads of one schedule — an event
// that waits in pending_event and one that arrives, or the payload of a run
// that stopped and one that arrived meanwhile — merge key by key: where both
// hold an array under a key the result is the union of both arrays without
// duplicates (elements of the older first, in order); any other value of the
// newer payload replaces the older one. The emitter (eventMergeSQL) and the
// completion (mergeEvents) apply the same rule, so no area of a pending
// event is lost whichever way the payloads meet.

// mergeEvents merges an older payload with a newer one by the rule above.
// A missing or null side yields the other; when a side is not an object the
// newer payload wins.
func mergeEvents(older, newer []byte) []byte {
	if nilIfNull(older) == nil {
		return nilIfNull(newer)
	}
	if nilIfNull(newer) == nil {
		return older
	}
	var a, b map[string]json.RawMessage
	if json.Unmarshal(older, &a) != nil || a == nil || json.Unmarshal(newer, &b) != nil || b == nil {
		return newer
	}
	for k, nv := range b {
		if ov, ok := a[k]; ok {
			if u, ok := unionJSONArrays(ov, nv); ok {
				a[k] = u
				continue
			}
		}
		a[k] = nv
	}
	return mustJSON(a)
}

// unionJSONArrays returns the union of two JSON arrays without duplicates,
// elements of older first; ok is false when either side is not an array.
// Elements are compared by value, as jsonb compares them (1 equals 1.0,
// object key order does not matter).
func unionJSONArrays(older, newer json.RawMessage) (json.RawMessage, bool) {
	if !isJSONArray(older) || !isJSONArray(newer) {
		return nil, false
	}
	var x, y []json.RawMessage
	if json.Unmarshal(older, &x) != nil || json.Unmarshal(newer, &y) != nil {
		return nil, false
	}
	out := make([]json.RawMessage, 0, len(x))
	seen := make(map[string]bool, len(x))
	for _, el := range slices.Concat(x, y) {
		k := canonicalJSON(el)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, el)
	}
	return mustJSON(out), true
}

func isJSONArray(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] == '['
}

// canonicalJSON returns a form of a JSON value that is equal for equal
// values: numbers decoded as float64, object keys sorted.
func canonicalJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// eventMergeSQL returns the SQL expression that merges the jsonb payload
// older with newer by the rule above; newer must be a JSON object, older may
// be NULL. Both arguments are SQL expressions and are evaluated several
// times.
func eventMergeSQL(older, newer string) string {
	return `CASE WHEN ` + older + ` IS NULL OR jsonb_typeof(` + older + `) <> 'object' THEN ` + newer + `
	ELSE COALESCE((
		SELECT jsonb_object_agg(k.key,
		       CASE WHEN jsonb_typeof(` + older + ` -> k.key) = 'array' AND jsonb_typeof(` + newer + ` -> k.key) = 'array'
		            THEN COALESCE((
		                 SELECT jsonb_agg(u.e ORDER BY u.ord)
		                   FROM (SELECT x.e, min(x.ord) AS ord
		                           FROM jsonb_array_elements((` + older + ` -> k.key) || (` + newer + ` -> k.key))
		                                WITH ORDINALITY AS x(e, ord)
		                          GROUP BY x.e) u), '[]'::jsonb)
		            ELSE COALESCE(` + newer + ` -> k.key, ` + older + ` -> k.key)
		       END)
		  FROM (SELECT jsonb_object_keys(` + older + `) UNION SELECT jsonb_object_keys(` + newer + `)) AS k(key)
	), '{}'::jsonb) END`
}

// normalizeEventPayload checks that payload is a JSON object; an empty or
// null payload becomes {} so that the event still counts as pending.
func normalizeEventPayload(payload json.RawMessage) ([]byte, error) {
	if nilIfNull(bytes.TrimSpace(payload)) == nil {
		return []byte(`{}`), nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(payload, &obj); err != nil || obj == nil {
		return nil, errors.New("tasks: event payload must be a JSON object")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, payload); err != nil {
		return nil, fmt.Errorf("tasks: event payload: %w", err)
	}
	return buf.Bytes(), nil
}

// EmitEvent records the event key with payload for every enabled event
// schedule of key whose task is in the catalogue and lists key in its
// EventKeys (§10.4): the payload is
// merged into the schedule's pending_event, and a schedule without a due
// time and without an active run becomes due at
// greatest(now + 10 minutes, last run + the task's EventMinInterval), so
// that the events of one night batch into one run. A schedule whose run is
// active only collects the payload; its completion schedules the next run
// (§4.9). A schedule that is already due keeps its due time. Disabled and
// retired schedules are left alone. It returns the number of schedules that
// received the event.
//
// The payload must be a JSON object (empty or null counts as {}).
func (e *Engine) EmitEvent(ctx context.Context, key string, payload json.RawMessage) (int64, error) {
	if key == "" {
		return 0, errors.New("tasks: empty event key")
	}
	p, err := normalizeEventPayload(payload)
	if err != nil {
		return 0, err
	}
	var keys []string
	var minSecs []float64
	for _, def := range e.cat.All() {
		if def.Locality != Cluster || !slices.Contains(def.EventKeys, key) {
			continue
		}
		keys = append(keys, def.Key)
		minSecs = append(minSecs, def.EventMinInterval.Seconds())
	}
	if len(keys) == 0 {
		return 0, nil
	}
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// Lock the schedules first. The update runs as a statement of its own,
	// so its check for an active run sees the state after a claim or
	// completion this statement waited for (see ActiveRunID).
	rows, err := tx.Query(ctx, `
		SELECT s.id::text FROM task_schedules s
		 WHERE s.kind = 'event' AND s.event_key = $1 AND s.enabled AND NOT s.retired
		   AND s.task_key = ANY($2::text[])
		 ORDER BY s.id
		 FOR UPDATE`, key, keys)
	if err != nil {
		return 0, fmt.Errorf("lock event schedules: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("lock event schedules: %w", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
		WITH t AS (
			SELECT s.id, $2::jsonb AS v, d.min_s,
			       EXISTS (SELECT 1 FROM background_jobs j WHERE j.schedule_id = s.id AND j.status = 'running') AS running
			  FROM task_schedules s
			  JOIN unnest($3::text[], $4::float8[]) AS d(task_key, min_s) ON d.task_key = s.task_key
			 WHERE s.id = ANY($1::uuid[])
		)
		UPDATE task_schedules s
		   SET pending_event = `+eventMergeSQL("s.pending_event", "t.v")+`,
		       next_run_at = CASE WHEN s.next_run_at IS NULL AND NOT t.running
		                          THEN greatest(now() + interval '10 minutes', s.last_run_at + make_interval(secs => t.min_s))
		                          ELSE s.next_run_at END,
		       next_trigger = CASE WHEN s.next_run_at IS NULL AND NOT t.running THEN 'event' ELSE s.next_trigger END,
		       updated_at = now()
		  FROM t
		 WHERE s.id = t.id AND s.kind = 'event' AND s.event_key = $5 AND s.enabled AND NOT s.retired`,
		ids, p, keys, minSecs, key)
	if err != nil {
		return 0, fmt.Errorf("emit event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// EmitEvent records an event through the default engine (Engine.EmitEvent).
func EmitEvent(ctx context.Context, key string, payload json.RawMessage) (int64, error) {
	e := defaultEngine.Load()
	if e == nil {
		return 0, ErrNoEngine
	}
	return e.EmitEvent(ctx, key, payload)
}
