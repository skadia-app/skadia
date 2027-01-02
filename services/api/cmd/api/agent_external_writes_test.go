package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// agentChange is what a program learns about a change.
type agentChange struct {
	Status       string         `json:"status"`
	RequestID    string         `json:"request_id"`
	Tool         string         `json:"tool"`
	Message      string         `json:"message"`
	ApprovalPage string         `json:"approval_page"`
	Result       map[string]any `json:"result"`
	raw          string
	refused      bool
}

// accountChange is the same change as the account sees it.
type accountChange struct {
	ID     int64 `json:"id"`
	Access struct {
		ID, Name string
		Ended    bool
	} `json:"access"`
	Tool          string         `json:"tool"`
	State         string         `json:"state"`
	NeedsApproval bool           `json:"needs_approval"`
	CompletedAt   *string        `json:"completed_at"`
	Preview       map[string]any `json:"preview"`
	PreviewHash   *string        `json:"preview_hash"`
}

type decidedChange struct {
	Operation accountChange `json:"operation"`
	Changed   bool          `json:"changed"`
}

// permit sets what an access may read and change, as the settings do.
func (s *agentServer) permit(user accessUser, access string, read, write []string) externalAccess {
	s.t.Helper()
	for _, known := range s.list(user) {
		if known.ID == access {
			body, _ := json.Marshal(map[string]any{"name": known.Name, "read_scopes": read, "write_scopes": write, "version": known.Version})
			var out externalAccess
			if err := json.Unmarshal(s.want(http.StatusOK, "", user.token, http.MethodPut, "/agent/accesses/"+access, string(body)), &out); err != nil {
				s.t.Fatal(err)
			}
			return out
		}
	}
	s.t.Fatalf("no access %s", access)
	return externalAccess{}
}

// writer is an access that may read and change areas.
func (s *agentServer) writer(user accessUser, read, write []string) issuedAccess {
	s.t.Helper()
	access := s.access(user, read...)
	s.permit(user, access.Access.ID, read, write)
	return access
}

func (s *agentServer) change(key, tool, id, args string) (got agentChange) {
	s.t.Helper()
	if id != "" {
		args = strings.Replace(args, "{", `{"request_id":"`+id+`",`, 1)
		args = strings.Replace(args, `,}`, `}`, 1)
	}
	return readChange(s.use(key, tool, args))
}

func readChange(reply agentReply) (got agentChange) {
	_ = json.Unmarshal([]byte(reply.text()), &got)
	got.raw, got.refused = reply.text(), reply.Result.IsError
	return got
}

func (s *agentServer) made(key, tool, id, args string) map[string]any {
	s.t.Helper()
	got := s.change(key, tool, id, args)
	if got.Status != "executed" || got.Result == nil {
		s.t.Fatalf("%s: %s", tool, got.raw)
	}
	return got.Result
}

func (s *agentServer) waits(key, tool, id, args string) {
	s.t.Helper()
	if got := s.change(key, tool, id, args); got.Status != "pending" || got.Result != nil || got.ApprovalPage != "https://skadia.test/settings?tab=ai#agent-changes" {
		s.t.Errorf("%s does not wait: %s", tool, got.raw)
	}
}

func (s *agentServer) refused(key, tool, id, args string, parts ...string) {
	s.t.Helper()
	got := s.change(key, tool, id, args)
	for _, part := range parts {
		if !got.refused || !strings.Contains(got.raw, part) {
			s.t.Errorf("%s: the refusal lacks %q: %s", tool, part, got.raw)
		}
	}
}

func (s *agentServer) status(key, id string) agentChange {
	s.t.Helper()
	got := s.use(key, "get_change_status", `{"request_id":"`+id+`"}`)
	var out struct {
		Found   bool
		Changes []agentChange
	}
	if err := json.Unmarshal([]byte(got.text()), &out); err != nil || !out.Found || len(out.Changes) != 1 {
		s.t.Fatalf("status of %s: %s", id, got.raw)
	}
	return out.Changes[0]
}

func (s *agentServer) waiting(user accessUser) []accountChange {
	s.t.Helper()
	var out struct {
		Operations []accountChange
	}
	if err := json.Unmarshal(s.want(http.StatusOK, "", user.token, http.MethodGet, "/agent/operations?status=pending", ""), &out); err != nil {
		s.t.Fatal(err)
	}
	return out.Operations
}

func (s *agentServer) decide(user accessUser, change accountChange, decision string) (out decidedChange) {
	s.t.Helper()
	body := ""
	if decision == "approve" {
		body = `{"preview_hash":"` + *change.PreviewHash + `"}`
	}
	if err := json.Unmarshal(s.want(http.StatusOK, "", user.token, http.MethodPost, fmt.Sprintf("/agent/operations/%d/%s", change.ID, decision), body), &out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *agentServer) activity(user accessUser, sport, title string) string {
	s.t.Helper()
	id := uuid.NewString()
	s.exec(`INSERT INTO activities (id, user_id, sport_type, title, started_at, distance_m, moving_time_s) VALUES ($1, $2, $3, $4, now() - interval '3 days', 12000, 3600)`, id, user.id, sport, title)
	s.t.Cleanup(func() {
		if _, err := s.fixture.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, id); err != nil {
			s.t.Error(err)
		}
	})
	return id
}

// A program creates a rule, tests and corrects it, and asks for its use on the
// older activities. Only the person releases that.
func TestExternalAgentsBuildARule(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		var activities []string
		for i, sport := range []string{"running", "running", "cycling"} {
			activities = append(activities, s.activity(user, sport, fmt.Sprintf("Synthetic outing %d", i+1)))
		}
		key := s.writer(user, []string{"activities", "tags"}, []string{"tags"}).Key
		tag := s.made(key, "create_tag", "synthetic:tag", `{"name":"Synthetic label"}`)["tag_id"]
		draft := fmt.Sprintf(`{"name":"Synthetic rule","trigger_event":"on_import","conditions":[{"field":"sport_type","op":"eq","value":"swimming"}],"actions":[{"action":"add_tag","params":{"tag_id":%q}}]}`, tag)
		rule := s.made(key, "create_automation_rule", "synthetic:rule", draft)["rule_id"]

		matches := func() float64 {
			t.Helper()
			got := s.use(key, "dry_run_rule", fmt.Sprintf(`{"rule_id":%q}`, rule))
			var out struct {
				Total float64 `json:"total_matched"`
			}
			if err := json.Unmarshal([]byte(got.text()), &out); err != nil || got.Result.IsError {
				t.Fatalf("dry run: %s", got.raw)
			}
			return out.Total
		}
		if n := matches(); n != 0 {
			t.Errorf("the draft matches %v activities", n)
		}
		s.made(key, "update_automation_rule", "synthetic:better", fmt.Sprintf(`{"rule_id":%q,"fields":{"conditions":[{"field":"sport_type","op":"eq","value":"running"}]}}`, rule))
		if n := matches(); n != 2 {
			t.Errorf("the corrected rule matches %v activities, want 2", n)
		}

		s.waits(key, "apply_automation_rule_retroactively", "synthetic:apply", fmt.Sprintf(`{"rule_id":%q}`, rule))
		jobs := func() int {
			return s.count(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = 'rule_apply'`, user.id)
		}
		if got := s.status(key, "synthetic:apply"); got.Status != "pending" || got.Result != nil || jobs() != 0 {
			t.Errorf("before the release: %+v, %d jobs", got, jobs())
		}
		changes := s.waiting(user)
		if len(changes) != 1 || changes[0].Tool != "apply_automation_rule_retroactively" || changes[0].Preview == nil {
			t.Fatalf("waiting: %+v", changes)
		}
		if got := s.decide(user, changes[0], "approve"); got.Changed || got.Operation.State != "executed" || got.Operation.Preview != nil {
			t.Fatalf("released: %+v", got)
		}
		got := s.status(key, "synthetic:apply")
		if got.Status != "executed" || got.Result["status"] != "accepted" || got.Result["job_id"] == nil || got.Result["activity_count"] != nil || jobs() != 1 {
			t.Fatalf("after the release: %+v, %d jobs", got, jobs())
		}
		var progress agentReply
		var job struct{ Job map[string]any }
		for deadline := time.Now().Add(30 * time.Second); job.Job["status"] != "completed" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			progress = s.use(key, "get_background_job_status", fmt.Sprintf(`{"job_id":%q}`, got.Result["job_id"]))
			if err := json.Unmarshal([]byte(progress.text()), &job); err != nil || progress.Result.IsError || strings.Contains(progress.raw, "Synthetic rule") {
				t.Fatalf("progress: %s", progress.raw)
			}
			for field := range job.Job {
				if !slices.Contains([]string{"id", "status", "progress_current", "progress_total", "started_at", "finished_at"}, field) {
					t.Errorf("progress names %s", field)
				}
			}
		}
		if job.Job["status"] != "completed" {
			t.Fatalf("the work does not end: %s", progress.raw)
		}
		for i, want := range []int{1, 1, 0} {
			if n := s.count(`SELECT count(*) FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`, activities[i], tag); n != want {
				t.Errorf("activity %d has the tag %d times, want %d", i+1, n, want)
			}
		}
		if n := s.count(`SELECT count(*) FROM notifications WHERE user_id = $1 AND category = 'agent'`, user.id); n != 1 {
			t.Errorf("%d notices", n)
		}
	})
}

// What an access may change follows its areas from the next call on, and no
// outdated writer brings a right back.
func TestExternalAgentsChangeOnlyTheirAreas(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		activity := s.activity(user, "running", "Synthetic outing")
		all := []string{"activities", "gear", "tags"}
		access := s.writer(user, all, []string{"tags"})
		key, path := access.Key, "/agent/accesses/"+access.Access.ID
		offered := func(tool string, want bool) {
			t.Helper()
			if tools := s.offer(key).tools(); slices.Contains(tools, tool) != want {
				t.Errorf("%s offered = %v: %v", tool, !want, tools)
			}
		}
		stored := func() []string {
			t.Helper()
			return s.list(user)[0].WriteScopes
		}
		rename := `{"activity_id":"` + activity + `","title":"Synthetic new title"}`
		offered("create_tag", true)
		offered("get_change_status", true)
		offered("rename_activity", false)
		offered("create_gear", false)
		s.refused(key, "rename_activity", "synthetic:name", rename, "activities")
		s.refused(key, "create_gear", "synthetic:gear", `{"name":"Synthetic bike","gear_type":"bike"}`, "may not change this area: gear")
		if n := s.count(`SELECT count(*) FROM activities WHERE id = $1 AND title = 'Synthetic outing'`, activity); n != 1 {
			t.Error("the activity has changed")
		}
		s.made(key, "create_tag", "synthetic:one", `{"name":"Synthetic one"}`)
		s.permit(user, access.Access.ID, all, []string{"tags", "gear"})
		offered("create_gear", true)

		// An area a program can change nothing in, and one it may not read.
		version := s.list(user)[0].Version
		put := func(read, write, version string) string {
			return `{"name":"Synthetic agent","read_scopes":` + read + `,"write_scopes":` + write + `,"version":"` + version + `"}`
		}
		s.want(http.StatusBadRequest, "invalid_write_scopes", user.token, http.MethodPut, path, put(`["tags"]`, `["activities"]`, version))
		s.want(http.StatusBadRequest, "invalid_write_scopes", user.token, http.MethodPut, path, put(`["photos"]`, `["photos"]`, version))
		s.want(http.StatusBadRequest, "invalid_version", user.token, http.MethodPut, path, `{"name":"Synthetic agent","read_scopes":["tags"],"write_scopes":["tags"]}`)

		// Another window takes the right away. The older one cannot restore it.
		s.permit(user, access.Access.ID, all, []string{})
		s.want(http.StatusConflict, "access_changed", user.token, http.MethodPut, path, put(`["tags"]`, `["tags"]`, version))
		offered("create_tag", false)
		offered("create_gear", false)
		s.refused(key, "create_tag", "synthetic:two", `{"name":"Synthetic two"}`, "tags")
		if got := stored(); len(got) != 0 {
			t.Errorf("changeable = %v", got)
		}

		// A process of an earlier version stores the readable areas alone.
		s.permit(user, access.Access.ID, all, []string{"activities", "tags"})
		s.exec(`UPDATE agent_accesses SET read_scopes = '["activities"]' WHERE id = $1`, access.Access.ID)
		s.exec(`UPDATE agent_accesses SET read_scopes = '["activities","tags"]' WHERE id = $1`, access.Access.ID)
		if got := stored(); !slices.Equal(got, []string{"activities"}) {
			t.Errorf("after an older process: changeable = %v", got)
		}
		s.refused(key, "create_tag", "synthetic:three", `{"name":"Synthetic three"}`, "tags")
		s.made(key, "rename_activity", "synthetic:name", rename)
		if n := s.count(`SELECT count(*) FROM tags WHERE user_id = $1`, user.id); n != 1 {
			t.Errorf("%d tags", n)
		}
		// Without the write areas a request leaves them alone.
		s.want(http.StatusOK, "", user.token, http.MethodPut, path, `{"name":"Synthetic agent","read_scopes":["activities","gear"]}`)
		if got := stored(); !slices.Equal(got, []string{"activities"}) {
			t.Errorf("after a request without write areas: changeable = %v", got)
		}
	})
}

// The same ID makes a change once, in every process and also at the same
// moment. Without an ID nothing happens.
func TestExternalAgentsRepeatAChange(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		key := s.writer(user, []string{"tags"}, []string{"tags"}).Key
		rule := `{"name":"Synthetic rule","trigger_event":"on_import","conditions":[{"field":"sport_type","op":"eq","value":"running"}],"actions":[{"action":"set_name","params":{"template":"Synthetic"}}]}`
		second := s.instance(true)
		answers := make([]agentChange, 6)
		var wg sync.WaitGroup
		for i := range answers {
			router := []http.Handler{s.router, second}[i%2]
			wg.Go(func() {
				args := strings.Replace(rule, "{", `{"request_id":"synthetic:rule",`, 1)
				answers[i] = readChange(s.send(t.Context(), router, key, olderProtocol, "tools/call", "create_automation_rule", callMessage("create_automation_rule", args)))
			})
		}
		wg.Wait()
		for _, got := range answers {
			if got.Status != "executed" || got.raw != answers[0].raw {
				t.Errorf("answers differ: %s and %s", got.raw, answers[0].raw)
			}
		}
		rules := func() int { return s.count(`SELECT count(*) FROM automation_rules WHERE user_id = $1`, user.id) }
		if n := rules(); n != 1 {
			t.Errorf("%d rules", n)
		}

		// A program that hangs up while its change is being made asks again and
		// learns what became of it.
		blocker, err := s.fixture.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback(context.WithoutCancel(t.Context()))
		if err := database.LockUserTagAutomationLifecycleTx(t.Context(), blocker, user.id); err != nil {
			t.Fatal(err)
		}
		hung, cut := context.WithCancel(t.Context())
		ended := make(chan struct{})
		named := strings.Replace(rule, "Synthetic rule", "Synthetic interrupted rule", 1)
		go func() {
			defer close(ended)
			args := strings.Replace(named, "{", `{"request_id":"synthetic:cut",`, 1)
			s.send(hung, s.router, key, olderProtocol, "tools/call", "create_automation_rule", callMessage("create_automation_rule", args))
		}()
		held := func() int {
			return s.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
				AND classid::bigint = hashtext('skadia_tag_automation_lifecycle')::bigint & 4294967295 AND objid::bigint = hashtext($1)::bigint & 4294967295`, user.id)
		}
		for deadline := time.Now().Add(20 * time.Second); held() == 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the change never reached the lock")
			}
		}
		cut()
		<-ended
		if err := blocker.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		first := s.made(key, "create_automation_rule", "synthetic:cut", named)["rule_id"]
		if again := s.made(key, "create_automation_rule", "synthetic:cut", named)["rule_id"]; again != first || rules() != 2 {
			t.Errorf("after the interruption: %v and %v, %d rules", first, again, rules())
		}
		gone, hangUp := context.WithCancel(t.Context())
		hangUp()
		s.send(gone, s.router, key, olderProtocol, "tools/call", "create_tag", callMessage("create_tag", `{"request_id":"synthetic:gone","name":"Synthetic label"}`))
		s.made(key, "create_tag", "synthetic:gone", `{"name":"Synthetic label"}`)
		s.made(key, "create_tag", "synthetic:gone", `{"name":"Synthetic label"}`)
		if n := s.count(`SELECT count(*) FROM tags WHERE user_id = $1`, user.id); n != 1 {
			t.Errorf("%d tags", n)
		}

		s.refused(key, "create_tag", "synthetic:gone", `{"name":"Synthetic other"}`, "nothing was changed", "new request_id")
		s.refused(key, "create_tag", "synthetic:same", `{"name":"Synthetic label"}`, "nothing was changed", "already exists")
		s.refused(key, "create_tag", "", `{"name":"Synthetic other"}`, "changed nothing", "request_id")
		s.refused(key, "create_tag", "short", `{"name":"Synthetic other"}`, "changed nothing", "request_id")
		// What only the server sets is no argument.
		activity := s.activity(user, "running", "Synthetic outing")
		writer := s.writer(user, []string{"activities", "tags", "health"}, []string{"activities", "health"}).Key
		s.refused(writer, "tag_activity", "synthetic:field", `{"activity_id":"`+activity+`","tag_name":"Synthetic label","mode":"add","prepared_unchanged":1}`, "changed nothing", "unknown field")
		s.refused(writer, "record_health_metric", "synthetic:force", `{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":70,"override":true}`, "changed nothing", "unknown field")
		if n := s.count(`SELECT (SELECT count(*) FROM tags WHERE user_id = $1) + (SELECT count(*) FROM health_weight_entries WHERE user_id = $1)`, user.id); n != 1 || rules() != 2 {
			t.Errorf("%d rows after refusals", n)
		}
	})
}

// A rule with a sensitive action, or one that reaches older activities, always
// waits. Switching a rule off never does.
func TestExternalAgentsWaitWithSensitiveRules(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		key := s.writer(user, []string{"activities", "tags"}, []string{"tags"}).Key
		const when = `"conditions":[{"field":"sport_type","op":"eq","value":"running"}]`
		const calm = `"actions":[{"action":"set_name","params":{"template":"Synthetic"}}]`
		const hook = `"actions":[{"action":"webhook","params":{"url":"https://hooks.example.com/synthetic"}}]`
		id := 0
		next := func() string { id++; return fmt.Sprintf("synthetic:%03d", id) }
		insert := func(more, actions string) (rule string) {
			t.Helper()
			if err := s.fixture.QueryRow(t.Context(), `INSERT INTO automation_rules (user_id, name, trigger_event, conditions, actions, is_active, apply_retroactively, is_system)
				VALUES ($1, 'Synthetic stored rule', 'on_import', '[{"field":"sport_type","op":"eq","value":"running"}]', $2, false, $3, $4) RETURNING id::text`,
				user.id, strings.TrimPrefix(actions, `"actions":`), more == "older", more == "system").Scan(&rule); err != nil {
				t.Fatal(err)
			}
			return rule
		}
		s.waits(key, "create_automation_rule", next(), `{"name":"Synthetic hook",`+when+`,`+hook+`}`)
		s.waits(key, "create_automation_rule", next(), `{"name":"Synthetic older",`+when+`,`+calm+`,"apply_retroactively":true}`)
		if n := s.count(`SELECT count(*) FROM automation_rules WHERE user_id = $1`, user.id); n != 0 {
			t.Errorf("%d rules before the release", n)
		}
		plain := insert("", calm)
		for _, fields := range []string{`{"apply_retroactively":true}`, `{` + hook + `}`} {
			s.waits(key, "update_automation_rule", next(), `{"rule_id":"`+plain+`","fields":`+fields+`}`)
		}
		for name, rule := range map[string]string{"webhook": insert("", hook), "older": insert("older", calm), "system": insert("system", calm)} {
			s.waits(key, "enable_automation_rule", next(), `{"rule_id":"`+rule+`"}`)
			s.waits(key, "update_automation_rule", next(), `{"rule_id":"`+rule+`","fields":{"is_active":true}}`)
			s.waits(key, "update_automation_rule", next(), `{"rule_id":"`+rule+`","fields":{"name":"Synthetic new name"}}`)
			if n := s.count(`SELECT count(*) FROM automation_rules WHERE id = $1 AND NOT is_active AND name = 'Synthetic stored rule'`, rule); n != 1 {
				t.Errorf("%s: the rule has changed", name)
			}
			s.exec(`UPDATE automation_rules SET is_active = true WHERE id = $1`, rule)
			s.made(key, "disable_automation_rule", next(), `{"rule_id":"`+rule+`"}`)
			if n := s.count(`SELECT count(*) FROM automation_rules WHERE id = $1 AND NOT is_active`, rule); n != 1 {
				t.Errorf("%s: the rule is still on", name)
			}
		}
		// The person sees that a system rule reaches older activities, although
		// its setting says otherwise.
		previews := 0
		for _, change := range s.waiting(user) {
			if change.Tool == "enable_automation_rule" {
				previews++
				plain := strings.Contains(fmt.Sprint(change.Preview["rule"]), "webhook")
				if older := change.Preview["reaches_older_activities"] == true; older == plain {
					t.Errorf("reaches older activities = %v: %v", older, change.Preview["rule"])
				}
			}
		}
		if previews != 3 {
			t.Errorf("%d previews", previews)
		}
		// Nobody is asked about a change that is impossible.
		system := insert("system", calm)
		s.refused(key, "delete_automation_rule", next(), `{"rule_id":"`+system+`"}`, "changed nothing", "cannot be deleted")
		s.refused(key, "update_automation_rule", next(), `{"rule_id":"`+system+`","fields":{`+strings.Replace(calm, `"Synthetic"`, `"Synthetic other"`, 1)+`}}`, "nothing was changed", "keeps its actions")
		s.exec(`UPDATE automation_rules SET system_type = 'indoor_sync' WHERE id = $1`, system)
		s.refused(key, "update_automation_rule", next(), `{"rule_id":"`+system+`","fields":{"name":"Synthetic new name"}}`, "nothing was changed", "cannot be changed")
		// A rule that is not valid comes back with the place of the mistake.
		s.refused(key, "create_automation_rule", next(), `{"name":"Synthetic empty","conditions":[],`+calm+`}`, "nothing was changed", "missing_conditions at conditions")
		s.refused(key, "create_automation_rule", next(), `{"name":"Synthetic odd","conditions":[{"field":"synthetic_field","op":"eq","value":"synthetic value"}],`+calm+`}`, "changed nothing", "conditions.field must be a listed value")
		s.refused(key, "create_automation_rule", next(), `{"name":"Synthetic odd","conditions":[{"field":"distance_m","op":"contains","value":"synthetic value"}],`+calm+`}`, "nothing was changed", "invalid_operator at conditions[0].op")
		s.refused(key, "create_automation_rule", next(), `{"name":"Synthetic odd","branches":[{"type":"if","condition_groups":[{"conditions":[{"field":"synthetic_field","op":"eq","value":1}]}],`+calm+`}]}`, "changed nothing", "field must be a listed value")
		for _, sport := range []string{"create_automation_rule|{", `update_automation_rule|{"rule_id":"` + plain + `","fields":{`} {
			tool, start, _ := strings.Cut(sport, "|")
			end := strings.Repeat("}", strings.Count(start, "{"))
			if tool == "create_automation_rule" {
				start += `"name":"Synthetic odd",` + calm + `,`
			}
			s.refused(key, tool, next(), start+`"conditions":[{"field":"sport_type","op":"eq","value":"synthetic secret"}]`+end, "nothing was changed", "a sport in the rule")
			s.refused(key, tool, next(), start+`"priority":9223372036854775808`+end, "changed nothing", "number in the arguments is too large")
		}
		if got := s.change(key, "create_automation_rule", next(), `{"name":"Synthetic odd","conditions":[{"field":"sport_type","op":"eq","value":"synthetic secret"}],`+calm+`}`); strings.Contains(got.raw, "secret") {
			t.Errorf("the refusal repeats the value: %s", got.raw)
		}
		// Negative control: an ordinary rule changes at once.
		s.made(key, "enable_automation_rule", next(), `{"rule_id":"`+plain+`"}`)
		s.waits(key, "delete_automation_rule", next(), `{"rule_id":"`+plain+`"}`)

		// One notice for all of them, and another once it has been read.
		notices := func(want int) {
			t.Helper()
			if n := s.count(`SELECT count(*) FROM notifications WHERE user_id = $1 AND category = 'agent'`, user.id); n != want {
				t.Errorf("%d notices, want %d", n, want)
			}
		}
		notices(1)
		s.exec(`UPDATE notifications SET read = true WHERE user_id = $1`, user.id)
		s.change(key, "delete_automation_rule", fmt.Sprintf("synthetic:%03d", id), `{"rule_id":"`+plain+`"}`)
		notices(1)
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				got := s.change(key, "delete_automation_rule", fmt.Sprintf("synthetic:notice%d", i), `{"rule_id":"`+plain+`"}`)
				if got.Status != "pending" {
					t.Errorf("at the same moment: %s", got.raw)
				}
			})
		}
		wg.Wait()
		notices(2)
	})
}

// Rules that touch the gear stay closed while the gear is, however they touch it.
func TestExternalAgentsKeepGearRulesClosed(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		var gear string
		if err := s.fixture.QueryRow(t.Context(), `INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic Bike', 'bike', 'bike') RETURNING id::text`, user.id).Scan(&gear); err != nil {
			t.Fatal(err)
		}
		access := s.writer(user, []string{"activities", "tags"}, []string{"tags"})
		id := 0
		next := func() string { id++; return fmt.Sprintf("synthetic:%03d", id) }
		const when = `[{"field":"sport_type","op":"eq","value":"cycling"}]`
		const calm = `[{"action":"set_name","params":{"template":"Synthetic"}}]`
		for name, parts := range map[string][2]string{
			"action":    {when, `[{"action":"set_gear","params":{"gear_id":"` + gear + `"}}]`},
			"title":     {when, `[{"action":"set_name","params":{"template":"With {gear_name}"}}]`},
			"condition": {`[{"field":"gear_id","op":"eq","value":"` + gear + `"}]`, calm},
		} {
			draft := `{"name":"Synthetic gear rule","conditions":` + parts[0] + `,"actions":` + parts[1] + `}`
			s.permit(user, access.Access.ID, []string{"activities", "gear", "tags"}, []string{"tags"})
			rule, _ := s.made(access.Key, "create_automation_rule", next(), draft)["rule_id"].(string)
			s.permit(user, access.Access.ID, []string{"activities", "tags"}, []string{"tags"})
			before := s.count(`SELECT version FROM automation_rules WHERE id = $1`, rule)
			s.refused(access.Key, "create_automation_rule", next(), draft, "gear")
			s.refused(access.Key, "update_automation_rule", next(), `{"rule_id":"`+rule+`","fields":{"name":"Synthetic new name"}}`, "gear")
			s.refused(access.Key, "update_automation_rule", next(), `{"rule_id":"`+rule+`","fields":{"conditions":`+when+`,"actions":`+calm+`}}`, "gear")
			s.refused(access.Key, "enable_automation_rule", next(), `{"rule_id":"`+rule+`"}`, "gear")
			s.refused(access.Key, "apply_automation_rule_retroactively", next(), `{"rule_id":"`+rule+`"}`, "gear")
			if after := s.count(`SELECT version FROM automation_rules WHERE id = $1`, rule); after != before {
				t.Errorf("%s: the rule has changed", name)
			}
			s.made(access.Key, "disable_automation_rule", next(), `{"rule_id":"`+rule+`"}`)
		}
		if changes := s.waiting(user); len(changes) != 0 {
			t.Errorf("waiting: %+v", changes)
		}
		// The area closed after the program asked: the person learns which one.
		s.permit(user, access.Access.ID, []string{"activities", "gear", "tags"}, []string{"tags"})
		s.waits(access.Key, "create_automation_rule", next(), `{"name":"Synthetic gear rule","conditions":`+when+`,"actions":[{"action":"set_gear","params":{"gear_id":"`+gear+`"}}],"apply_retroactively":true}`)
		s.permit(user, access.Access.ID, []string{"activities", "tags"}, []string{"tags"})
		change := s.waiting(user)[0]
		raw := s.want(http.StatusConflict, "operation_area_closed", user.token, http.MethodPost, fmt.Sprintf("/agent/operations/%d/approve", change.ID), `{"preview_hash":"`+*change.PreviewHash+`"}`)
		if !strings.Contains(string(raw), `"areas":["gear"]`) {
			t.Errorf("refusal: %s", raw)
		}
		s.decide(user, change, "decline")
	})
}

// A program sees what a rule does as soon as it may read every area the rule
// uses, the same ones it needs to change it, and never the address of a webhook.
func TestExternalAgentsReadRuleDefinitions(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		var gear string
		if err := s.fixture.QueryRow(t.Context(), `INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic Bike', 'bike', 'bike') RETURNING id::text`, user.id).Scan(&gear); err != nil {
			t.Fatal(err)
		}
		access := s.writer(user, []string{"activities", "gear", "tags"}, []string{"tags"})
		const when = `[{"field":"sport_type","op":"eq","value":"cycling"}]`
		add := func(name, conditions, actions, branches string) (id string) {
			t.Helper()
			if err := s.fixture.QueryRow(t.Context(), `INSERT INTO automation_rules (user_id, name, priority, trigger_event, conditions, actions, branches) VALUES ($1, $2, 1, 'on_import', $3, $4, $5) RETURNING id::text`,
				user.id, name, conditions, actions, branches).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		const hook = `{"action":"webhook","params":{"url":"https://receiver.example/synthetic-path?key=synthetic-key"}}`
		rename := add("Rename", when, `[{"action":"set_name","params":{"template":"Synthetic title"}}]`, `[]`)
		geared := add("Gear", when, `[{"action":"set_gear","params":{"gear_id":"`+gear+`"}}]`, `[]`)
		flat := add("Hook", when, `[`+hook+`]`, `[]`)
		branched := add("Hook in a branch", `[]`, `[]`, `[{"type":"if","condition_groups":[{"logic":"and","conditions":`+when+`}],"actions":[{"action":"set_indoor","params":{"indoor":true}}]},{"type":"else","actions":[`+hook+`]}]`)
		unknown := add("Unknown action", when, `[{"action":"synthetic_future_action","params":{"target":"https://receiver.example/synthetic-path"}}]`, `[]`)
		future := add("Unknown condition", `[{"field":"synthetic_future_field","op":"eq","value":"synthetic-key"}]`, `[{"action":"set_indoor","params":{"indoor":true}}]`, `[]`)
		type listed struct {
			ID               string
			Check            string
			Definition       map[string]any
			DefinitionReason string   `json:"definition_reason"`
			DefinitionNeeds  []string `json:"definition_needs"`
			CheckNeeds       []string `json:"check_needs"`
		}
		read := func() map[string]listed {
			t.Helper()
			text := s.use(access.Key, "list_automation_rules", `{"limit":20}`).text()
			for _, secret := range []string{"receiver.example", "synthetic-path", "synthetic-key"} {
				if strings.Contains(text, secret) {
					t.Errorf("the list shows %q: %s", secret, text)
				}
			}
			var page struct{ Entries []listed }
			if err := json.Unmarshal([]byte(text), &page); err != nil {
				t.Fatalf("%v: %s", err, text)
			}
			rows := map[string]listed{}
			for _, row := range page.Entries {
				rows[row.ID] = row
			}
			return rows
		}
		shows := func(row listed, parts ...string) {
			t.Helper()
			raw, _ := json.Marshal(row.Definition)
			for _, part := range parts {
				if !strings.Contains(string(raw), part) || row.DefinitionReason != "" || row.DefinitionNeeds != nil {
					t.Errorf("the definition lacks %s: %+v", part, row)
				}
			}
		}
		rows := read()
		shows(rows[rename], `"field":"sport_type"`, `"conditions_logic":"and"`, `"template":"Synthetic title"`)
		shows(rows[geared], `"gear_id":"`+gear+`"`)
		shows(rows[flat], `"action":"webhook"`, `"url":"[hidden]"`)
		shows(rows[branched], `"indoor":true`, `"type":"else"`, `"url":"[hidden]"`)
		for _, id := range []string{unknown, future} {
			if row := rows[id]; row.Definition != nil || row.DefinitionReason != "invalid_definition" {
				t.Errorf("unknown content: %+v", row)
			}
		}
		if row := rows[rename]; row.Check != "checked" || row.CheckNeeds != nil {
			t.Errorf("check: %+v", row)
		}
		// What the list shows can be sent back, but never a hidden address.
		s.refused(access.Key, "update_automation_rule", "synthetic:hidden", `{"rule_id":"`+flat+`","fields":{"actions":[{"action":"webhook","params":{"url":"[hidden]"}}]}}`, "invalid_params at actions[0].params")
		if kept := s.count(`SELECT count(*) FROM automation_rules WHERE id = $1 AND actions::text LIKE '%synthetic-key%'`, flat); kept != 1 {
			t.Error("the address of the webhook is gone")
		}

		s.permit(user, access.Access.ID, []string{"tags"}, []string{"tags"})
		rows = read()
		shows(rows[rename], `"template":"Synthetic title"`)
		if row := rows[rename]; row.Check != "not_checked" || !slices.Equal(row.CheckNeeds, []string{"activities", "gear"}) {
			t.Errorf("check without its areas: %+v", row)
		}
		for _, id := range []string{geared, unknown, future} {
			if row := rows[id]; row.Definition != nil || row.DefinitionReason != "access_required" || !slices.Equal(row.DefinitionNeeds, []string{"gear"}) {
				t.Errorf("rule with gear: %+v", row)
			}
		}
		s.refused(access.Key, "update_automation_rule", "synthetic:gear", `{"rule_id":"`+geared+`","fields":{"name":"Synthetic"}}`, "gear")
	})
}

// Only the signed-in person decides, once, and about the content they saw.
func TestExternalAgentsCannotRelease(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user, stranger := s.user(false), s.user(true)
		access := s.writer(user, []string{"tags"}, []string{"tags"})
		tag, _ := s.made(access.Key, "create_tag", "synthetic:tag", `{"name":"Synthetic label"}`)["tag_id"].(string)
		remove := `{"tag_id":"` + tag + `"}`
		s.waits(access.Key, "delete_tag", "synthetic:first", remove)
		change := s.waiting(user)[0]
		path := fmt.Sprintf("/agent/operations/%d", change.ID)
		approval := `{"preview_hash":"` + *change.PreviewHash + `"}`

		secret, err := auth.NewAPIKeySecret()
		if err != nil {
			t.Fatal(err)
		}
		s.exec(`INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at) VALUES ($1, 'ordinary', $2, $3, '{activities:write,gear:write,health:write,routes:write,admin:full}', now() + interval '1 day')`, user.id, secret.Prefix, secret.Digest)
		for name, key := range map[string]string{"key of the access": access.Key, "ordinary key": secret.Text} {
			for _, request := range [][3]string{
				{http.MethodGet, "/agent/operations", ""}, {http.MethodPost, path + "/approve", approval}, {http.MethodPost, path + "/decline", ""},
				{http.MethodGet, "/agent/rights-catalog", ""}, {http.MethodGet, "/agent/accesses", ""},
				{http.MethodPut, "/agent/accesses/" + access.Access.ID, `{"name":"Synthetic agent","read_scopes":["health"]}`},
			} {
				if got := s.accessServer.send(key, request[0], request[1], request[2]).Code; got != http.StatusForbidden {
					t.Errorf("%s: %s %s gives %d", name, request[0], request[1], got)
				}
			}
		}
		// Another account gets the answer for a change that does not exist.
		for _, decision := range []string{"/approve", "/decline"} {
			s.want(http.StatusNotFound, "operation_not_found", stranger.token, http.MethodPost, path+decision, approval)
			s.want(http.StatusNotFound, "operation_not_found", user.token, http.MethodPost, "/agent/operations/999999999999"+decision, approval)
		}
		if got := s.waiting(stranger); len(got) != 0 {
			t.Errorf("another account sees %+v", got)
		}
		s.want(http.StatusBadRequest, "invalid_request", user.token, http.MethodPost, path+"/approve", `{}`)

		// The content is no longer the one that was shown.
		s.exec(`UPDATE tags SET name = 'Synthetic other name' WHERE id = $1`, tag)
		renewed := s.decide(user, change, "approve")
		if !renewed.Changed || renewed.Operation.State != "pending" || *renewed.Operation.PreviewHash == *change.PreviewHash {
			t.Fatalf("after a change of the tag: %+v", renewed)
		}
		// Two windows at the same moment: one outcome, and both show it.
		var wg sync.WaitGroup
		var answers [2]decidedChange
		for i, decision := range []string{"approve", "decline"} {
			wg.Go(func() { answers[i] = s.decide(user, renewed.Operation, decision) })
		}
		wg.Wait()
		left := s.count(`SELECT count(*) FROM tags WHERE id = $1`, tag)
		state := map[int]string{0: "executed", 1: "declined"}[left]
		if answers[0].Operation.State != state || answers[1].Operation.State != state || s.status(access.Key, "synthetic:first").Status != state {
			t.Errorf("outcomes %+v with %d tags", answers, left)
		}

		// What waits ends with its access, and the history names it still.
		other, _ := s.made(access.Key, "create_tag", "synthetic:other", `{"name":"Synthetic last"}`)["tag_id"].(string)
		s.waits(access.Key, "delete_tag", "synthetic:last", `{"tag_id":"`+other+`"}`)
		last := s.waiting(user)[0]
		s.want(http.StatusNoContent, "", user.token, http.MethodDelete, "/agent/accesses/"+access.Access.ID, "")
		if got := s.decide(user, last, "approve"); got.Operation.State != "ended" || !got.Operation.Access.Ended || got.Changed {
			t.Errorf("after the end of the access: %+v", got)
		}
		var history struct {
			Operations []accountChange
			NextBefore *int64 `json:"next_before"`
			Accesses   []struct {
				ID    string
				Ended bool
			}
		}
		if err := json.Unmarshal(s.want(http.StatusOK, "", user.token, http.MethodGet, "/agent/operations?limit=3&access_id="+access.Access.ID, ""), &history); err != nil {
			t.Fatal(err)
		}
		if len(history.Operations) != 3 || history.NextBefore == nil || len(history.Accesses) != 1 || !history.Accesses[0].Ended || history.Operations[0].State != "ended" || history.Operations[1].NeedsApproval {
			t.Errorf("history = %+v", history)
		}
		if err := json.Unmarshal(s.want(http.StatusOK, "", user.token, http.MethodGet, fmt.Sprintf("/agent/operations?limit=3&before=%d", *history.NextBefore), ""), &history); err != nil {
			t.Fatal(err)
		}
		if len(history.Operations) != 1 {
			t.Errorf("second page = %+v", history.Operations)
		}
		if n := s.count(`SELECT count(*) FROM tags WHERE id = $1`, other); n != 1 {
			t.Error("the tag is gone")
		}
	})
}
