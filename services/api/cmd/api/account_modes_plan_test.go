package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// The files of the comparison of the account modes. Its steps are in the
// plan, one per line:
//
//	<kind> <who> <METHOD> <path> <status> [<option>=<value> ...] [-- <body>]
//	job <who> <kind> [changes=<table>]    a job of this kind has completed
//	task <who> <key> [changes=<table>]    a run of this task has completed
//
// who is admin, a or b (the accounts of the plan, each with its id captured
// under this name), guest (no credentials), link (no credentials, the link
// token named "link") or, for a job or task of the installation, system.
// $name$ in a path or body stands for a value that an earlier step captured.
//
//	write  counts when the rows of its account change in the off mode
//	read   counts when the answer contains has=<text>; with another method
//	       than GET the comment above the step says why it changes nothing
//	send   is sent and compared, and counts for nothing; with owner=<who> it
//	       must leave the rows of that account alone
//	job    counts when it changed rows of the table, seen from before the
//	task   write step ahead of it; without changes= the comment above says
//	       why there is nothing to see. A task of system is started by hand
//	       through its built-in schedule, and only that run counts
//
// Options: <name>=<path> captures a value from the JSON answer, has=<text>
// is a captured value or another value, not the name of a field,
// owner=<who> names another account than the sender, and
// foreign=<status>: a step that names an object is sent before as another
// account, which gets this status and leaves the rows of the owner alone. If
// it succeeds, its answer must not contain has=<text>.
const (
	modePlanPath  = "testdata/account_modes.plan"
	modeOpenPath  = "testdata/account_modes_open.txt"
	modeMaskPath  = "testdata/account_modes_masks.txt"
	modeFastCheck = "go test ./cmd/api -run TestAccountModesPlan"
	// modeOpenLimit is the number of routes, job kinds and tasks that have
	// neither a step nor an exception yet.
	modeOpenLimit = 751
)

type modeStep struct {
	line                   int
	kind, who              string
	method, path, body     string
	status, foreign        int
	has, owner, reason     string
	capture                [][2]string // name and JSON path
	key                    string      // what the step covers, "" for nothing
	table                  string      // what a job or task changes
	names                  bool        // the request names a captured value
	counts, print, changes bool
}

// byHand reports whether the step starts a task of the installation itself.
func (s modeStep) byHand() bool { return s.who == "system" && strings.HasPrefix(s.key, "task ") }

var (
	modeReference = regexp.MustCompile(`\$[a-z_]+\$`)
	modeFieldName = regexp.MustCompile(`^"?[A-Za-z_]+"?:?$`)
	modeAccounts  = []string{"admin", "a", "b"}
)

// parseModePlan reads the plan. routes resolves a method and path to the
// route of the router.
func parseModePlan(text string, routes modeRoutes) ([]modeStep, []string) {
	var steps []modeStep
	var problems []string
	reason, last := "", modeStep{} // the last step that is a request
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			reason = strings.TrimSpace(strings.TrimPrefix(line, "#"))
			continue
		}
		bad := func(format string, a ...any) {
			problems = append(problems, fmt.Sprintf("%s:%d: %s", modePlanPath, n+1, fmt.Sprintf(format, a...)))
		}
		head, body, _ := strings.Cut(line, " -- ")
		f := strings.Fields(head)
		s := modeStep{line: n + 1, kind: f[0], body: body, reason: reason}
		reason = ""
		switch {
		case (s.kind == "job" || s.kind == "task") && (len(f) == 3 || len(f) == 4 && strings.HasPrefix(f[3], "changes=")):
			s.who, s.key, s.counts, s.owner = f[1], s.kind+" "+f[2], true, last.owner
			if s.byHand() {
				s.owner = "admin"
			}
			if len(f) == 4 {
				s.table = strings.TrimPrefix(f[3], "changes=")
			}
			switch {
			case s.who != "system" && !slices.Contains(modeAccounts, s.who):
				bad("%s has no jobs", s.who)
			case s.table == "" && len(s.reason) < 20:
				bad("a %s names the table it changes, changes=<table>, or says in the comment above why there is nothing to see", s.kind)
			case s.table != "" && !s.byHand() && (!last.print || s.who != "system" && s.who != last.owner):
				bad("changes=<table> needs the write step of the same account right ahead of it")
			}
		case slices.Contains([]string{"write", "read", "send"}, s.kind) && len(f) >= 5:
			s.who, s.method, s.path = f[1], f[2], f[3]
			s.status, _ = strconv.Atoi(f[4])
			for _, option := range f[5:] {
				name, value, _ := strings.Cut(option, "=")
				switch name {
				case "has":
					s.has = value
				case "owner":
					s.owner = value
				case "foreign":
					s.foreign, _ = strconv.Atoi(value)
				default:
					s.capture = append(s.capture, [2]string{name, value})
				}
			}
			route, ok := routes.find(s.method, s.path)
			s.names = s.who != "guest" && modeReference.MatchString(s.path+s.body)
			s.changes = s.kind == "write"
			s.print = s.changes || s.kind == "read" && s.method != "GET" || s.kind == "send" && s.owner != ""
			s.counts = s.kind != "send" && s.status/100 == 2
			if s.owner == "" {
				s.owner = s.who
			}
			switch {
			case !ok:
				bad("%s %s is no route of testdata/routes.txt", s.method, s.path)
			case s.status == 0:
				bad("no expected status")
			case s.kind != "send" && !s.counts:
				bad("a %s step succeeds, status %d does not", s.kind, s.status)
			case s.kind == "read" && s.has == "":
				bad("a read step names what the answer contains: has=<text>")
			case modeFieldName.MatchString(s.has):
				bad("has=%s fits the name of a field: name a captured or another value", s.has)
			case s.kind == "read" && s.print && len(s.reason) < 20:
				bad("a read step with %s says in the comment above why it changes nothing", s.method)
			case s.names != (s.foreign != 0):
				bad("foreign=<status> belongs to exactly the steps that name an object")
			case (s.print || s.names) && !slices.Contains(modeAccounts, s.owner):
				bad("%s has no rows to compare; name the account with owner=", s.owner)
			}
			if s.counts {
				s.key = "route " + route
			}
			last = s
		default:
			bad("unknown step %q", head)
			continue
		}
		steps = append(steps, s)
	}
	return steps, problems
}

// modeRoutes maps "METHOD /path/{param}" to the access the route demands.
type modeRoutes map[string]string

func readModeRoutes(t *testing.T) modeRoutes {
	t.Helper()
	routes := modeRoutes{}
	for line := range strings.SplitSeq(strings.TrimSpace(readModeFile(t, routeListPath)), "\n") {
		if f := strings.Fields(line); len(f) == 3 {
			routes[f[1]+" "+f[2]] = f[0]
		}
	}
	return routes
}

func readModeFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// find returns the route that serves the request: the one with the most
// fixed segments among those whose pattern fits the path.
func (r modeRoutes) find(method, path string) (string, bool) {
	path, _, _ = strings.Cut(path, "?")
	want := strings.Split(path, "/")
	best, fixed := "", -1
	for route := range r {
		m, pattern, _ := strings.Cut(route, " ")
		have := strings.Split(pattern, "/")
		if m != method || len(have) != len(want) {
			continue
		}
		n := 0
		for i, segment := range have {
			switch {
			case strings.HasPrefix(segment, "{") && want[i] != "":
			case segment == want[i]:
				n++
			default:
				n = -len(have)
			}
		}
		if n > fixed {
			best, fixed = route, n
		}
	}
	return best, fixed >= 0
}

// modeRest is what the plan does not cover: the keys that are still open and
// the exceptions, each with its reason, its limit and what proves it instead.
type modeRest struct {
	open, except []string
}

func parseModeRest(text string) (modeRest, []string) {
	var rest modeRest
	var problems []string
	seen := map[string]bool{}
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, " | ")
		list, key, _ := strings.Cut(parts[0], " ")
		key = strings.Join(strings.Fields(key), " ")
		switch {
		case list == "open" && len(parts) == 1:
			rest.open = append(rest.open, key)
		case list == "except" && len(parts) == 4 && !slices.ContainsFunc(parts[1:], func(p string) bool { return len(strings.TrimSpace(p)) < 20 }):
			rest.except = append(rest.except, key)
		default:
			problems = append(problems, fmt.Sprintf("%s:%d: want \"open <key>\" or \"except <key> | <reason> | <limit> | <proof instead>\"", modeOpenPath, n+1))
		}
		if seen[key] {
			problems = append(problems, fmt.Sprintf("%s:%d: %q is listed twice", modeOpenPath, n+1, key))
		}
		seen[key] = true
	}
	return rest, problems
}

// modeCoverage demands a counting step, an open entry or an exception for
// every key of known, and no entry that names nothing or something covered.
// known maps a key to a note for the message.
func modeCoverage(steps []modeStep, rest modeRest, known map[string]string) []string {
	covered, listed := map[string]bool{}, map[string]bool{}
	for _, s := range steps {
		if s.key != "" {
			covered[s.key] = true
		}
	}
	var problems []string
	for _, key := range slices.Sorted(maps.Keys(covered)) {
		if _, ok := known[key]; !ok {
			problems = append(problems, fmt.Sprintf("%s: the server knows no %q", modePlanPath, key))
		}
	}
	for _, key := range slices.Concat(rest.open, rest.except) {
		listed[key] = true
		if _, ok := known[key]; !ok {
			problems = append(problems, fmt.Sprintf("%s: %q no longer exists, remove the entry", modeOpenPath, key))
		} else if covered[key] {
			problems = append(problems, fmt.Sprintf("%s: %q has a step in %s, remove the entry", modeOpenPath, key, modePlanPath))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(known)) {
		if covered[key] || listed[key] {
			continue
		}
		kind, name, _ := strings.Cut(key, " ")
		example := fmt.Sprintf("%s a %s", kind, name)
		if kind == "route" {
			method, path, _ := strings.Cut(name, " ")
			example = fmt.Sprintf("read a %s %s 200 has=<text of the created object>", method, path)
		}
		problems = append(problems, fmt.Sprintf("%q (%s) has no step that succeeds in both account modes. Add a line to %s, for example %q, and check with: %s",
			key, known[key], modePlanPath, example, modeFastCheck))
	}
	return problems
}

// modeKnownKeys returns what the plan has to cover: every route, every job
// kind and every task that the program registers in any configuration.
func modeKnownKeys(routes modeRoutes) map[string]string {
	known := map[string]string{}
	for route, access := range routes {
		known["route "+route] = "access " + access
	}
	for _, kind := range database.JobKinds() {
		known["job "+kind] = "job kind"
	}
	task := func(def tasks.Definition) { known["task "+def.Key] = "scheduled task" }
	registerMaintenanceTasks(task, fullMaintenanceDeps())
	registerGeodataTasks(task, new(geodata.Reconciler), new(geodata.Refresher), new(geodata.DerivedRebuilder),
		new(geodata.SegmentFormatter), new(geodata.AreaChanger), new(geodata.OfflineBuilder), new(geodata.AdoptionGate))
	task(tasks.Definition{Key: handler.RecomputeTaskKey})
	return known
}

// modeMasks names the fields whose values differ between two runs of the
// same program: "<table>.<field> <kind>", with "answer" for the answers of
// the server and "*" for every table.
type modeMasks map[string]modeMask

type modeMask struct {
	kind  string
	after time.Duration // how far ahead a "later" lies
}

func parseModeMasks(text string) (modeMasks, []string) {
	masks := modeMasks{}
	var problems []string
	for n, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		var mask modeMask
		switch {
		case len(f) == 2 && slices.Contains([]string{"time", "secret", "number"}, f[1]):
			mask.kind = f[1]
		case len(f) == 3 && f[1] == "later":
			if after, err := time.ParseDuration(f[2]); err == nil && after > 0 {
				mask = modeMask{f[1], after}
			}
		}
		if mask.kind == "" || !strings.Contains(f[0], ".") || masks[f[0]].kind != "" {
			problems = append(problems, fmt.Sprintf("%s:%d: want one \"<table>.<field> time|secret|number|later <duration>\" per field", modeMaskPath, n+1))
			continue
		}
		masks[f[0]] = mask
	}
	return masks, problems
}

// modeForm turns answers and rows of one server into texts that a second
// server has to produce as well. A masked field keeps only that it holds a
// value of its kind; a time has to lie within the run. A captured value
// becomes its name, and every other id gets a number in the order in which
// the ids appear, so that two rows that name the same object still do.
type modeForm struct {
	masks  modeMasks
	begun  time.Time
	values map[string]string // captured name -> value
	names  map[string]string // id -> name
}

var modeID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func (f *modeForm) mask(scope string, v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = f.mask(scope, v[i])
		}
	case map[string]any:
		for key, value := range v {
			mask := f.masks[scope+"."+key]
			if mask.kind == "" && scope != "answer" {
				mask = f.masks["*."+key]
			}
			text, _ := value.(string)
			switch kind := mask.kind; {
			case (kind == "time" || kind == "later") && f.duringRun(text, mask.after):
				v[key] = "<" + kind + ">"
			case kind == "secret" && text != "":
				v[key] = "<secret>"
			case kind == "number":
				if n, ok := value.(float64); ok && n >= 0 {
					v[key] = "<number>"
				}
			default:
				v[key] = f.mask(scope, value)
			}
		}
	}
	return v
}

// duringRun reports whether text is a time that lies after a moment between
// the start of the run and now, give or take a minute.
func (f *modeForm) duringRun(text string, after time.Duration) bool {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if at, err := time.Parse(layout, text); err == nil {
			at = at.Add(-after)
			return at.After(f.begun.Add(-time.Minute)) && at.Before(time.Now().Add(time.Minute))
		}
	}
	return false
}

// text masks one JSON document and names the captured values in it.
func (f *modeForm) text(scope, raw string) string {
	var doc any
	if json.Unmarshal([]byte(raw), &doc) == nil {
		masked, _ := json.Marshal(f.mask(scope, doc))
		raw = string(masked)
	}
	for _, name := range slices.Sorted(maps.Keys(f.values)) {
		if value := f.values[name]; len(value) >= 8 {
			raw = strings.ReplaceAll(raw, value, "$"+name)
		}
	}
	return raw
}

func (f *modeForm) named(text string, missing func(id string) string) string {
	return modeID.ReplaceAllStringFunc(text, func(id string) string {
		if name, ok := f.names[id]; ok {
			return name
		}
		return missing(id)
	})
}

func (f *modeForm) name(id string) string {
	f.names[id] = fmt.Sprintf("<id %d>", len(f.names)+1)
	return f.names[id]
}

// answer is the form of an answer of the server.
func (f *modeForm) answer(raw string) string { return f.named(f.text("answer", raw), f.name) }

// rows is the form of rows by table. Ids get their numbers row by row in
// the order of the texts without the unnamed ids. Rows that are equal up to
// such ids wait until the rows that name them have given them a number.
func (f *modeForm) rows(tables map[string][]string) map[string][]string {
	type row struct{ table, text, shape string }
	var waiting []row
	out := map[string][]string{}
	for table, list := range tables {
		out[table] = nil
		for _, raw := range list {
			waiting = append(waiting, row{table: table, text: f.text(table, raw)})
		}
	}
	for len(waiting) > 0 {
		for i := range waiting {
			waiting[i].shape = f.named(waiting[i].text, func(string) string { return "<id>" })
		}
		slices.SortFunc(waiting, func(a, b row) int {
			return strings.Compare(a.table+"\x00"+a.shape+"\x00"+a.text, b.table+"\x00"+b.shape+"\x00"+b.text)
		})
		alike := func(i, j int) bool {
			return j >= 0 && j < len(waiting) && waiting[j].table == waiting[i].table && waiting[j].shape == waiting[i].shape
		}
		var later []row
		for i, r := range waiting {
			if strings.Contains(r.shape, "<id>") && (alike(i, i-1) || alike(i, i+1)) {
				later = append(later, r)
				continue
			}
			out[r.table] = append(out[r.table], f.named(r.text, f.name))
		}
		if len(later) == len(waiting) {
			// Nothing tells these rows apart: the first is numbered as it comes.
			out[later[0].table] = append(out[later[0].table], f.named(later[0].text, f.name))
			later = later[1:]
		}
		waiting = later
	}
	for _, list := range out {
		slices.Sort(list)
	}
	return out
}

// TestAccountModesPlan checks the files of the comparison without a server
// or a database: the plan and the lists parse, every route, job kind and
// scheduled task has a step, an open entry or an exception, and no entry is
// left over.
func TestAccountModesPlan(t *testing.T) {
	routes := readModeRoutes(t)
	plan, problems := parseModePlan(readModeFile(t, modePlanPath), routes)
	rest, more := parseModeRest(readModeFile(t, modeOpenPath))
	_, last := parseModeMasks(readModeFile(t, modeMaskPath))
	known := modeKnownKeys(routes)
	problems = slices.Concat(problems, more, last, modeCoverage(plan, rest, known))
	switch open := len(rest.open); {
	case open > modeOpenLimit:
		problems = append(problems, fmt.Sprintf("%s has %d open entries, modeOpenLimit is %d: the list must not grow, a new route, job kind or task gets a step in %s",
			modeOpenPath, open, modeOpenLimit, modePlanPath))
	case open < modeOpenLimit:
		problems = append(problems, fmt.Sprintf("%s has %d open entries: lower modeOpenLimit to that", modeOpenPath, open))
	}
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}

	// The check itself: each fault is named in a way that says what to do.
	named := func(what string, problems []string, parts ...string) {
		t.Helper()
		for _, problem := range problems {
			if !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(problem, part) }) {
				return
			}
		}
		t.Errorf("%s: no problem names %q in %q", what, parts, problems)
	}
	step := slices.IndexFunc(plan, func(s modeStep) bool { return s.kind == "read" && s.method == "GET" })
	method, path, _ := strings.Cut(strings.TrimPrefix(plan[step].key, "route "), " ")
	named("a route without a step", modeCoverage(slices.Delete(slices.Clone(plan), step, step+1), rest, known),
		plan[step].key, known[plan[step].key], modePlanPath, "read a "+method+" "+path+" 200 has=", modeFastCheck)
	named("a job kind without a step", modeCoverage(plan, modeRest{}, map[string]string{"job synthetic": "job kind"}), "job a synthetic")
	named("a task that only another configuration registers", modeCoverage(plan, modeRest{}, known), taskReadinessReconcile, "scheduled task")
	with := func(key string) modeRest {
		return modeRest{open: append(slices.Clone(rest.open), key), except: rest.except}
	}
	named("an entry for what is gone", modeCoverage(plan, with("route GET /api/v1/gone"), known), "/api/v1/gone", "no longer exists")
	named("an entry for what has a step", modeCoverage(plan, with(plan[step].key), known), plan[step].key, "remove the entry")
	named("a step for a task the server lacks", modeCoverage(append(slices.Clone(plan), modeStep{key: "task synthetic"}), rest, known), "knows no", "task synthetic")
	_, twice := parseModeRest("open job one\nopen  job   one\n")
	named("an entry that is there twice", twice, "listed twice")
	_, short := parseModeRest("except job one | too short | limit | proof\n")
	named("an exception without reason, limit and proof", short, "<reason> | <limit> | <proof instead>")
	if exception, problems := parseModeRest("except job one | this kind has no account at all | it stays one kind, not a group | the source check lists its statements\n"); len(problems) > 0 || !slices.Equal(exception.except, []string{"job one"}) {
		t.Errorf("a complete exception is refused: %q", problems)
	}
	for line, part := range map[string]string{
		"look a GET /api/v1/tags 200":                                             "unknown step",
		"read a GET /api/v1/synthetic 200 has=$x$":                                "no route",
		"write a POST /api/v1/tags 404":                                           "succeeds",
		"read a GET /api/v1/tags 200":                                             "has=<text>",
		"read a GET /api/v1/tags 200 has=\"name\"":                                "name of a field",
		"read a POST /api/v1/tags 201 has=$x$":                                    "why it changes nothing",
		"write a PATCH /api/v1/tags/$tag$ 200":                                    "foreign=<status>",
		"write a POST /api/v1/tags 201 foreign=404":                               "foreign=<status>",
		"write link POST /api/v1/tags 201":                                        "owner=",
		"read link GET /api/v1/target-places/$place$ 200 has=$place$ foreign=404": "owner=",
		"job a":                                         "unknown step",
		"job guest counting_refresh":                    "no jobs",
		"job a counting_refresh":                        "changes=<table>",
		"job a counting_refresh changes=gear":           "right ahead",
		"# short\nread a POST /api/v1/tags 201 has=$x$": "why it changes nothing",
	} {
		_, problems := parseModePlan(line, routes)
		named("the plan line "+line, problems, modePlanPath, part)
	}
	for _, text := range []string{"tags.name", "tags.name text", "name time", "tags.name later", "tags.name later soon", "tags.name time\ntags.name secret"} {
		if _, problems := parseModeMasks(text); len(problems) != 1 {
			t.Errorf("the mask %q gives %d problems", text, len(problems))
		}
	}
}

// TestAccountModeForm checks the form on rows of two tables: what differs
// between two runs of the same program disappears, everything else shows.
func TestAccountModeForm(t *testing.T) {
	masks, problems := parseModeMasks("*.created_at time\nthings.token secret\nthings.took number\nthings.until later 24h\n")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	id := func(n int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", n, n) }
	type run struct {
		first        int // the ids of this run start here
		at, token    string
		took, linked int
		lasts        time.Duration
		same         bool // both things have the same name
		reversed     bool
	}
	now := time.Now().UTC()
	form := func(r run) map[string][]string {
		f := &modeForm{masks: masks, begun: now.Add(-time.Second), values: map[string]string{"act": id(r.first)}, names: map[string]string{}}
		names := []string{"one", "two"}
		if r.same {
			names[1] = "one"
		}
		var things []string
		for i, name := range names {
			things = append(things, fmt.Sprintf(`{"id":%q,"name":%q,"created_at":%q,"token":%q,"took":%d,"until":%q,"of":%q}`,
				id(r.first+1+i), name, r.at, r.token, r.took, now.Add(24*time.Hour+r.lasts).Format(time.RFC3339Nano), id(r.first)))
		}
		if r.reversed {
			slices.Reverse(things)
		}
		return f.rows(map[string][]string{"things": things,
			"links": {fmt.Sprintf(`{"thing_id":%q,"meta":{"created_at":%q}}`, id(r.first+1+r.linked), r.at)}})
	}
	base := run{first: 1, at: now.Format(time.RFC3339Nano), token: "one secret", took: 5, linked: 1}
	want := form(base)
	if text := strings.Join(want["things"], "\n"); strings.Contains(text, base.at) || strings.Contains(text, base.token) ||
		!strings.Contains(text, `"of":"$act"`) || !strings.Contains(text, `"name":"two"`) {
		t.Fatalf("the form keeps what differs or loses what counts:\n%s", text)
	}
	again := run{first: 700, at: now.Add(time.Millisecond).Format("2006-01-02T15:04:05.999999999"), token: "another", took: 9, linked: 1, reversed: true}
	if got := form(again); !reflect.DeepEqual(got, want) {
		t.Errorf("other ids, order, time, secret and duration change the form:\n%q\n%q", got, want)
	}
	for what, change := range map[string]func(r *run){
		"a link to the other thing":   func(r *run) { r.linked = 0 },
		"a time before the run":       func(r *run) { r.at = "2001-02-03T04:05:06Z" },
		"an empty secret":             func(r *run) { r.token = "" },
		"a negative duration":         func(r *run) { r.took = -1 },
		"a deadline an hour later":    func(r *run) { r.lasts = time.Hour },
		"a deadline an hour earlier":  func(r *run) { r.lasts = -time.Hour },
		"two things of the same name": func(r *run) { r.same = true },
	} {
		r := base
		change(&r)
		if reflect.DeepEqual(form(r), want) {
			t.Errorf("%s does not show in the form", what)
		}
	}
	// Two rows that differ only in their ids are told apart by the row that
	// names one of them, whatever the order and the ids are.
	tied := run{first: 1, at: base.at, token: "t", took: 1, linked: 1, same: true}
	other := run{first: 900, at: base.at, token: "t", took: 1, linked: 0, same: true, reversed: true}
	if a, b := form(tied), form(other); !reflect.DeepEqual(a, b) {
		t.Errorf("rows that differ only in their ids get another form:\n%q\n%q", a, b)
	}
}

// TestAccountModeOwnRuns checks that only completed runs that the scheduler
// started for the installation are left out of the comparison.
func TestAccountModeOwnRuns(t *testing.T) {
	row := func(account, trigger, status string) string {
		return fmt.Sprintf(`{"error":null,"status":%q,"triggered_by":%q,"user_id":%q}`, status, trigger, account)
	}
	shown := []string{row("a", "schedule", "completed"), row("system", "manual", "completed"), row("system", "start", "failed")}
	got := modeWithoutOwnRuns(t, map[string][]string{"background_jobs": append([]string{
		row("system", "start", "completed"), row("system", "schedule", "completed")}, shown...)})
	if !slices.Equal(got["background_jobs"], shown) {
		t.Errorf("the comparison keeps %q, want %q", got["background_jobs"], shown)
	}
}
