package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// The files of the comparison of the account modes are in modeDir. Each
// <area>.plan runs against servers of its own, after the steps of
// accounts.plan. A plan has one step per line:
//
//	<kind> <who> <METHOD> <path> <status> [<option>=<value> ...] [-- <body>]
//	job <who> <kind> [changes=<table>]    a job of this kind has completed
//	task <who> <key> [changes=<table>]    a run of this task has completed
//	rows <who> <file>                     the SQL of the file has run
//	mail <address> <name>                 captures the token of the last mail
//
// who is admin, a or b (the accounts of the plan, each with its id captured
// under this name), guest (no credentials), visitor (a guest with another
// address, because the sign-in is limited by address), link (no credentials,
// the link token named "link"), key (the limited API key of a, named "key"),
// service (the token that the services of the installation share) or, for a
// job or task of the installation, system. $name$ in a path, body or SQL stands for
// a value that an earlier step captured, $day$ for the day of the run and
// $from$ for a day two weeks before it.
//
//	write  counts when the rows of its account change in the off mode
//	read   counts when the answer contains has=<text>; with another method
//	       than GET the comment above the step says why it changes nothing.
//	       A GET that changes rows shows at the next step of another kind,
//	       and is a write step
//	send   is sent and compared, and counts for nothing; with owner=<who> it
//	       must leave the rows of that account alone
//	job    counts when it changed rows of the table, seen from before the
//	task   write step ahead of it; without changes= the comment above says
//	       why there is nothing to see. A task of system is started by hand
//	       through its built-in schedule, and only that run counts
//	rows   stands for what the plan cannot send, such as the data of a
//	       device or of another service. The last SELECT of the file returns
//	       the names and values to capture
//
// Options: <name>=<path> captures a value from the JSON answer, and
// <name>=<path>?<parameter> that parameter of an address in it; the target of
// a redirect counts as its field "location". <name>=* keeps the whole answer
// for the body of a later step. has=<text> is a captured value or another
// value, not the name of a field, and lacks=<text> must not be in the answer.
// An answer without JSON is searched with its content type and, for a
// redirect, its target ahead of it. Of a stream of events that a GET opens
// the first one counts as the answer. changes= may name several tables,
// separated by commas, and each of them has to change.
//
// owner=<who> names another account than the sender. The rows of admin include
// those of the installation: its settings, its map data and its jobs.
// owner=each stands for the rows of each account of modePeople, a table with
// its account as in a:activities; the tasks of system are seen that way.
// owner=everyone stands for the rows of all tables, whoever they belong to.
//
// foreign=<status>: a step that names an object is sent before as another
// account, which gets this status and leaves the rows of the owner alone. If
// it succeeds, its answer must not contain has=<text>. foreign=<status>/404
// stands for the one difference between the modes that is meant: the strict
// mode does not find the object of another account where the off mode refuses
// it or answers without it. The status of a send step, such as one that puts
// the object of another account into an own one, may have the same form.
// foreign=same stands for an object that everyone may see: the answer
// contains has=<text>.
//
// Every read step is repeated in the roles that its route distinguishes, see
// modeRoles. Where a role gets something else than stated there, guest= or
// admin= names its status, or "same" for the answer of the sender. A write
// step is sent before as a guest and with the limited API key; both are
// refused and leave the rows of the owner alone.
const (
	modeDir       = "testdata/account_modes"
	modeAccounts  = "accounts"
	modeOpenPath  = "testdata/account_modes_open.txt"
	modeMaskPath  = "testdata/account_modes_masks.txt"
	modeFastCheck = "go test ./cmd/api -run TestAccountModesPlan"
	// modeOpenLimit is the number of routes, job kinds and tasks that have
	// neither a step nor an exception yet.
	modeOpenLimit = 0
)

type modeStep struct {
	at                     string // file and line
	kind, who              string
	method, path, body     string
	status, strict         int // expected in the off and in the strict mode
	foreign                modeStatus
	has, lacks             string
	owner, reason          string
	file                   string      // the SQL of a rows step
	roles                  []modeRole  // who repeats the step
	capture                [][2]string // name and JSON path
	key                    string      // what the step covers, "" for nothing
	route                  string      // the path of the route with its parameters
	table                  string      // what a job or task changes
	names                  bool        // the request names a captured value
	shared                 bool        // the other account gets the object
	counts, print, changes bool
}

// byHand reports whether the step starts a task of the installation itself.
func (s modeStep) byHand() bool { return s.who == "system" && strings.HasPrefix(s.key, "task ") }

var (
	modeReference = regexp.MustCompile(`\$[a-z_]+\$`)
	modeFieldName = regexp.MustCompile(`^"?[A-Za-z_]+"?:?$`)
	modePeople    = []string{"admin", "a", "b"}
	modeGuests    = []string{"guest", "visitor"}
	// The owners whose rows a step can compare: c and d sign up themselves.
	modeOwners = slices.Concat(modePeople, []string{"c", "d", modeEach, modeEveryone})
)

// modeEach as the owner of a step stands for modePeople one by one, and
// modeEveryone for the rows of every table.
const (
	modeEach     = "each"
	modeEveryone = "everyone"
)

// modeStatus is what a sender has to get in the off and in the strict mode.
type modeStatus struct{ off, strict int }

func (s modeStatus) in(off bool) int {
	if off {
		return s.off
	}
	return s.strict
}

// parseModeStatus reads "<status>" or "<status>/404".
func parseModeStatus(text string) (modeStatus, bool) {
	off, strict, apart := strings.Cut(text, "/")
	status, err := strconv.Atoi(off)
	if apart {
		return modeStatus{status, http.StatusNotFound}, err == nil && strict == "404" && status != http.StatusNotFound
	}
	return modeStatus{status, status}, err == nil
}

// modeRole is one more sender of a step. shown says whether it gets the
// object, that is has=<text>, as well.
type modeRole struct {
	who    string
	status modeStatus
	shown  bool
}

// modeKeyScopes are the scopes of the API keys of the plan: one that reads
// some areas of its account and one for a part of the administration.
var modeKeyScopes = map[string][]string{
	"key":      {middleware.ScopeActivitiesRead, middleware.ScopeGearRead, middleware.ScopeRoutesRead},
	"adminkey": {middleware.ScopeAdminOps},
}

// modeRoles returns who else sends a step, and what each has to get. A
// guest gets in only where the route lets everyone in, and there no private
// object. A revoked link opens nothing. An API key gets what its scopes
// cover. An administrator is another account for the objects of a user, and
// a user gets no administration. A write step has only the roles that are
// refused, so that it is left to its sender. special holds guest= and admin=
// of the step.
func modeRoles(s modeStep, route, access string, special map[string]string) ([]modeRole, error) {
	same := func(status int) modeStatus { return modeStatus{status, status} }
	refused, open := s.foreign, access == "none" || access == "optional"
	if refused.off == 0 {
		refused = same(s.status)
	}
	var roles []modeRole
	var wrong error
	add := func(who string, status modeStatus, shown bool) {
		if text, ok := special[who]; ok {
			delete(special, who)
			if shown = text == "same"; shown {
				status = same(s.status)
			} else if status, ok = parseModeStatus(text); !ok {
				wrong = fmt.Errorf("%s=%s: want a status or \"same\"", who, text)
			}
		}
		roles = append(roles, modeRole{who, status, shown})
	}
	switch {
	case slices.Contains(modeGuests, s.who), open && s.changes:
	case open:
		add("guest", refused, access == "none" || s.shared)
	default:
		add("guest", same(http.StatusUnauthorized), false)
	}
	if s.who == "link" {
		add("revoked", refused, false)
	}
	method, pattern, _ := strings.Cut(route, " ")
	rule, ruled := middleware.DefaultAPIScopePolicy()[middleware.RouteKey{Method: method, Pattern: middleware.NormalizeChiPattern(pattern)}]
	for _, key := range [][2]string{{"key", "a"}, {"adminkey", "admin"}} {
		if s.who == key[1] && access != "none" {
			if ruled && rule.SatisfiedBy(modeKeyScopes[key[0]]) {
				if !s.changes {
					add(key[0], same(s.status), true)
				}
			} else {
				add(key[0], same(http.StatusForbidden), false)
			}
		}
	}
	switch {
	case s.who == "admin" && strings.HasPrefix(access, "admin"):
		add("a", same(http.StatusForbidden), false)
	case s.who == "a" && s.names && !s.changes:
		add("admin", refused, s.shared)
	}
	for who := range special {
		wrong = fmt.Errorf("%s= says nothing here", who)
	}
	return roles, wrong
}

// modePart is one area of the plan: its steps, those of accounts.plan first.
type modePart struct {
	area  string
	steps []modeStep
}

// readModePlan reads every area. all holds each step once.
func readModePlan(t *testing.T, routes modeRoutes) (parts []modePart, all []modeStep, problems []string) {
	t.Helper()
	files, err := filepath.Glob(modeDir + "/*.plan")
	if err != nil || len(files) < 2 {
		t.Fatalf("%d plans in %s: %v", len(files), modeDir, err)
	}
	read := func(file string) []modeStep {
		steps, more := parseModePlan(file, readModeFile(t, file), routes)
		all, problems = append(all, steps...), append(problems, more...)
		return steps
	}
	first := modeDir + "/" + modeAccounts + ".plan"
	accounts := read(first)
	for _, file := range files {
		if file != first {
			parts = append(parts, modePart{strings.TrimSuffix(filepath.Base(file), ".plan"), slices.Concat(accounts, read(file))})
		}
	}
	return parts, all, problems
}

// parseModePlan reads one file of the plan. routes resolves a method and
// path to the route of the router.
func parseModePlan(file, text string, routes modeRoutes) ([]modeStep, []string) {
	var steps []modeStep
	var problems []string
	reason, last := "", modeStep{} // the last step that is a request
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			reason = strings.TrimSpace(strings.TrimPrefix(line, "#"))
			continue
		}
		at := fmt.Sprintf("%s:%d", file, n+1)
		bad := func(format string, a ...any) {
			problems = append(problems, at+": "+fmt.Sprintf(format, a...))
		}
		head, body, _ := strings.Cut(line, " -- ")
		f := strings.Fields(head)
		s := modeStep{at: at, kind: f[0], body: body, reason: reason}
		reason = ""
		switch {
		case (s.kind == "job" || s.kind == "task") && (len(f) == 3 || len(f) == 4 && strings.HasPrefix(f[3], "changes=")):
			s.who, s.key, s.counts, s.owner = f[1], s.kind+" "+f[2], true, last.owner
			if s.byHand() {
				s.owner = modeEach
			}
			if len(f) == 4 {
				s.table = strings.TrimPrefix(f[3], "changes=")
			}
			switch {
			case s.who != "system" && !slices.Contains(modePeople, s.who):
				bad("%s has no jobs", s.who)
			case s.table == "" && len(s.reason) < 20:
				bad("a %s names the table it changes, changes=<table>, or says in the comment above why there is nothing to see", s.kind)
			case s.table != "" && !s.byHand() && (!last.print || s.who != "system" && last.owner != modeEach && s.who != last.owner):
				bad("changes=<table> needs the write step of the same account right ahead of it")
			}
		case s.kind == "mail" && len(f) == 3:
			s.who, s.capture = f[1], [][2]string{{f[2]}}
		case s.kind == "rows" && len(f) == 3:
			s.who, s.owner, s.file = f[1], f[1], modeDir+"/"+f[2]
		case slices.Contains([]string{"write", "read", "send"}, s.kind) && len(f) >= 5:
			special := map[string]string{}
			s.who, s.method, s.path = f[1], f[2], f[3]
			want, _ := parseModeStatus(f[4])
			s.status, s.strict = want.off, want.strict
			for _, option := range f[5:] {
				name, value, _ := strings.Cut(option, "=")
				switch {
				case name == "has":
					s.has = value
				case name == "lacks":
					s.lacks = value
				case s.kind == "read" && (name == "guest" || name == "admin"):
					special[name] = value
				case name == "owner":
					s.owner = value
				case name == "foreign":
					ok := value == "same"
					if s.shared = ok; ok {
						s.foreign = modeStatus{s.status, s.status}
					} else if s.foreign, ok = parseModeStatus(value); !ok {
						bad("foreign=%s: want a status, one other than 404 with \"/404\", or \"same\"", value)
					}
				default:
					s.capture = append(s.capture, [2]string{name, value})
				}
			}
			route, ok := routes.find(s.method, s.path)
			_, s.route, _ = strings.Cut(route, " ")
			s.names = !slices.Contains(modeGuests, s.who) && modeReference.MatchString(strings.NewReplacer("$day$", "", "$from$", "").Replace(s.path+s.body))
			s.changes = s.kind == "write"
			s.print = s.changes || s.kind == "read" && s.method != "GET" || s.kind == "send" && s.owner != ""
			s.counts = s.kind != "send" && (s.status/100 == 2 || s.kind == "read" && s.status/100 == 3)
			if s.owner == "" {
				s.owner = s.who
			}
			switch {
			case !ok:
				bad("%s %s is no route of testdata/routes.txt", s.method, s.path)
			case s.status == 0 || s.status != s.strict && s.kind != "send":
				bad("no expected status, or a second one for a step that succeeds")
			case s.kind != "send" && !s.counts:
				bad("a %s step succeeds, status %d does not", s.kind, s.status)
			case s.kind == "read" && s.has == "":
				bad("a read step names what the answer contains: has=<text>")
			case modeFieldName.MatchString(s.has):
				bad("has=%s fits the name of a field: name a captured or another value", s.has)
			case s.kind == "read" && s.print && len(s.reason) < 20:
				bad("a read step with %s says in the comment above why it changes nothing", s.method)
			case s.names != (s.foreign.off != 0):
				bad("foreign=<status> belongs to exactly the steps that name an object")
			case (s.print || s.names) && !slices.Contains(modeOwners, s.owner):
				bad("%s has no rows to compare; name the account with owner=", s.owner)
			}
			if s.counts {
				s.key = "route " + route
			}
			if s.kind != "send" && ok {
				var err error
				if s.roles, err = modeRoles(s, route, routes[route], special); err != nil {
					bad("%v", err)
				}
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
		rest := strings.HasSuffix(pattern, "/*") && len(want) >= len(have)
		if m != method || len(have) != len(want) && !rest {
			continue
		}
		n := 0
		for i, segment := range have {
			switch {
			case rest && i == len(have)-1 && want[i] != "":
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
			problems = append(problems, fmt.Sprintf("%s: the server knows no %q", modeDir, key))
		}
	}
	for _, key := range slices.Concat(rest.open, rest.except) {
		listed[key] = true
		if _, ok := known[key]; !ok {
			problems = append(problems, fmt.Sprintf("%s: %q no longer exists, remove the entry", modeOpenPath, key))
		} else if covered[key] {
			problems = append(problems, fmt.Sprintf("%s: %q has a step in %s, remove the entry", modeOpenPath, key, modeDir))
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
		problems = append(problems, fmt.Sprintf("%q (%s) has no step that succeeds in both account modes. Add a line to a plan in %s, for example %q, and check with: %s",
			key, known[key], modeDir, example, modeFastCheck))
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
	for _, def := range geoNoticeTasks(nil) {
		task(def)
	}
	registerGarminTasks(task, new(handler.Handler))
	registerAgentImportTasks(task, new(handler.Handler))
	task(tasks.Definition{Key: handler.RecomputeTaskKey})
	return known
}

// modeMasks names the fields whose values differ between two runs of the
// same program: "<table>.<field> <kind>", with "answer" for the answers of
// the server, the path of a route for its answers alone and "*" for every
// table. "<path>.* set" stands for every list in the answers of a route, and
// "<path>.* pair" for every object whose fields end in _a and _b: chance
// decides which of the two sides is which, for all these fields alike. Of an
// answer without JSON, "<path>.* secret" keeps the content type. The jobs of
// one kind have the table "background_jobs:<kind>".
type modeMasks map[string]modeMask

// find returns the name and the mask of a field, the narrowest first.
func (m modeMasks) find(scope, key string) (string, modeMask) {
	wide := "*."
	if scope == "answer" || strings.HasPrefix(scope, "/") {
		wide = "answer."
	}
	table, _, _ := strings.Cut(scope, ":")
	for _, name := range []string{scope + "." + key, table + "." + key, wide + key} {
		if mask, ok := m[name]; ok {
			return name, mask
		}
	}
	return "", modeMask{}
}

type modeMask struct {
	kind  string
	after []time.Duration // how far ahead a "later" lies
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
		case len(f) == 2 && slices.Contains([]string{"time", "secret", "number", "set", "pair", "id", "any"}, f[1]):
			mask.kind = f[1]
		case len(f) == 3 && f[1] == "later":
			mask.kind = f[1]
			for text := range strings.SplitSeq(f[2], ",") {
				after, err := time.ParseDuration(text)
				if err != nil || after <= 0 {
					mask.kind = ""
				}
				mask.after = append(mask.after, after)
			}
		}
		if mask.kind == "" || !strings.Contains(f[0], ".") || masks[f[0]].kind != "" {
			problems = append(problems, fmt.Sprintf("%s:%d: want one \"<table>.<field> time|secret|number|set|pair|id|any|later <duration>[,<duration>]\" per field", modeMaskPath, n+1))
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
	used   map[string]bool   // the masks that hid something
	// Most rows stay as they are from step to step, so their masked texts and
	// the replacement of the captured values are kept.
	masked   map[string]string
	replacer *strings.Replacer
}

func newModeForm(masks modeMasks, begun time.Time) *modeForm {
	return &modeForm{masks: masks, begun: begun, values: map[string]string{}, names: map[string]string{}, used: map[string]bool{}, masked: map[string]string{}}
}

func (f *modeForm) capture(name, value string) { f.values[name], f.replacer = value, nil }

var modeID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func (f *modeForm) mask(scope string, v any) any {
	switch v := v.(type) {
	case string:
		var doc map[string]any
		if strings.HasPrefix(v, "{") && json.Unmarshal([]byte(v), &doc) == nil {
			text, _ := json.Marshal(f.mask(scope, doc))
			return string(text)
		}
	case []any:
		for i := range v {
			v[i] = f.mask(scope, v[i])
		}
		if len(v) > 1 && f.whole(scope, "set") {
			slices.SortStableFunc(v, f.compare)
		}
	case map[string]any:
		if kind, _ := v["job_type"].(string); scope == "background_jobs" && kind != "" {
			scope += ":" + kind
		}
		var one, two []any
		keys := slices.Sorted(maps.Keys(v))
		for _, key := range keys {
			if name, ok := strings.CutSuffix(key, "_a"); ok {
				one, two = append(one, v[key]), append(two, v[name+"_b"])
			}
		}
		if len(one) > 0 && f.whole(scope, "pair") && f.compare(one, two) > 0 {
			for _, key := range keys {
				if name, ok := strings.CutSuffix(key, "_a"); ok {
					v[key], v[name+"_b"] = v[name+"_b"], v[key]
				}
			}
		}
		for key, value := range v {
			name, mask := f.masks.find(scope, key)
			text, _ := value.(string)
			list, _ := value.([]any)
			number, positive := value.(float64)
			positive = positive && number >= 0
			hid := true
			switch kind := mask.kind; {
			case kind == "time" && f.duringRun(text, 0),
				kind == "later" && slices.ContainsFunc(mask.after, func(after time.Duration) bool { return f.duringRun(text, after) }):
				v[key] = "<" + kind + ">"
			case kind == "secret" && text != "":
				v[key] = "<secret>"
			case kind == "number" && positive:
				v[key] = "<number>"
			case kind == "set" && len(list) > 1:
				slices.SortStableFunc(f.mask(scope, list).([]any), f.compare)
			case kind == "any":
				delete(v, key)
			case kind == "id" && modeID.MatchString(text):
				v[key] = "<id>"
			default:
				v[key], hid = f.mask(scope, value), false
			}
			if hid {
				f.used[name] = true
			}
		}
	}
	return v
}

// whole reports whether the mask "<scope>.*" is of this kind.
func (f *modeForm) whole(scope, kind string) bool {
	name := scope + ".*"
	if f.masks[name].kind != kind {
		return false
	}
	f.used[name] = true
	return true
}

// compare orders two values by their texts without the ids that the plan did
// not capture.
func (f *modeForm) compare(a, b any) int {
	texts := [2]string{}
	for i, v := range []any{a, b} {
		raw, _ := json.Marshal(v)
		texts[i] = f.named(f.captured(string(raw)), func(string) string { return "<id>" })
	}
	return strings.Compare(texts[0], texts[1])
}

// duringRun reports whether text is a time that lies after a moment between
// the start of the run and now, give or take a minute.
func (f *modeForm) duringRun(text string, after time.Duration) bool {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999-07"} {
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
		text, _ := json.Marshal(f.mask(scope, doc))
		raw = string(text)
	}
	return f.captured(raw)
}

// row is the text of a row. An order that depends on the captured values is
// not kept.
func (f *modeForm) row(table, raw string) string {
	if kind := f.masks[table+".*"].kind; kind != "" {
		return f.text(table, raw)
	}
	masked, ok := f.masked[table+raw]
	if !ok {
		captured := f.replacer
		f.replacer = strings.NewReplacer()
		masked = f.text(table, raw)
		f.masked[table+raw], f.replacer = masked, captured
	}
	return f.captured(masked)
}

func (f *modeForm) captured(text string) string {
	if f.replacer == nil {
		var pairs []string
		for _, name := range slices.Sorted(maps.Keys(f.values)) {
			if value := f.values[name]; len(value) >= 8 {
				pairs = append(pairs, value, "$"+name)
			}
		}
		f.replacer = strings.NewReplacer(pairs...)
	}
	return f.replacer.Replace(text)
}

// named replaces the ids in a text. It runs for every row after every step,
// so it only looks closer where the first dash of an id may be.
func (f *modeForm) named(text string, missing func(id string) string) string {
	var out strings.Builder
	done := 0
	for i := 8; i+28 <= len(text); i++ {
		if text[i] != '-' || text[i+5] != '-' || !modeID.MatchString(text[i-8:i+28]) {
			continue
		}
		id := text[i-8 : i+28]
		name, ok := f.names[id]
		if !ok {
			name = missing(id)
		}
		out.WriteString(text[done : i-8])
		out.WriteString(name)
		done = i + 28
		i = done + 7
	}
	if done == 0 {
		return text
	}
	return out.String() + text[done:]
}

func (f *modeForm) name(id string) string {
	f.names[id] = fmt.Sprintf("<id %d>", len(f.names)+1)
	return f.names[id]
}

// answer is the form of an answer of the route that serves path.
func (f *modeForm) answer(path, raw string) string {
	if !json.Valid([]byte(raw)) && f.whole(path, "secret") {
		kind, _, _ := strings.Cut(raw, " ")
		return kind + " <secret>"
	}
	if !utf8.ValidString(raw) {
		return fmt.Sprintf("%.60q and %d bytes with the hash %x", raw, len(raw), sha256.Sum256([]byte(raw)))
	}
	return f.named(f.text(path, raw), f.name)
}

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
			waiting = append(waiting, row{table: table, text: f.row(table, raw)})
		}
	}
	for len(waiting) > 0 {
		for i := range waiting {
			waiting[i].shape = f.named(waiting[i].text, func(string) string { return "<id>" })
		}
		slices.SortFunc(waiting, func(a, b row) int {
			return cmp.Or(strings.Compare(a.table, b.table), strings.Compare(a.shape, b.shape), strings.Compare(a.text, b.text))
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
	_, plan, problems := readModePlan(t, routes)
	rest, more := parseModeRest(readModeFile(t, modeOpenPath))
	masks, last := parseModeMasks(readModeFile(t, modeMaskPath))
	for name := range masks {
		path := name[:strings.LastIndex(name, ".")]
		if strings.HasPrefix(path, "/") && !slices.ContainsFunc(slices.Collect(maps.Keys(routes)), func(route string) bool { return strings.HasSuffix(route, " "+path) }) {
			last = append(last, fmt.Sprintf("%s: the mask %s names no route", modeMaskPath, name))
		}
	}
	known := modeKnownKeys(routes)
	problems = slices.Concat(problems, more, last, modeCoverage(plan, rest, known))
	if open := len(rest.open); open != modeOpenLimit {
		problems = append(problems, fmt.Sprintf("%s has %d open entries, want %d: a new route, job kind or task gets a step in %s", modeOpenPath, open, modeOpenLimit, modeDir))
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
	step := slices.IndexFunc(plan, func(s modeStep) bool {
		same := func(other modeStep) bool { return other.at != s.at && other.key == s.key }
		return s.kind == "read" && s.method == "GET" && !slices.ContainsFunc(plan, same)
	})
	method, path, _ := strings.Cut(strings.TrimPrefix(plan[step].key, "route "), " ")
	named("a route without a step", modeCoverage(slices.Delete(slices.Clone(plan), step, step+1), rest, known),
		plan[step].key, known[plan[step].key], modeDir, "read a "+method+" "+path+" 200 has=", modeFastCheck)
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
		"read a GET /api/v1/gear/$gear$ 200 has=$gear$ foreign=404/404":           "foreign=404/404",
		"write a PATCH /api/v1/tags/$tag$ 200/404 foreign=404":                    "a second one",
		"read a GET /api/v1/gear/$gear$ 200 has=$gear$ foreign=403/200":           "foreign=403/200",
		"read a GET /api/v1/gear/$gear$ 200 has=$gear$ foreign=404 guest=nobody":  "guest=nobody",
		"read a GET /api/v1/tags 200 has=$tag$ admin=404":                         "says nothing here",
		"read guest GET /api/v1/gear/$gear$ 200 has=$gear$ foreign=404 guest=200": "foreign=<status>",
	} {
		_, problems := parseModePlan("synthetic.plan", line, routes)
		named("the plan line "+line, problems, "synthetic.plan:", part)
	}
	// Who repeats a read step, with the statuses in the two modes and whether
	// the object is in the answer.
	synthetic := modeRoutes{"GET /none/{id}": "none", "GET /optional/{id}": "optional", "GET /user/{id}": "user", "GET /admin/list": "admin", "GET /files/*": "user"}
	for line, want := range map[string]string{
		"read a GET /user/$x$ 200 has=$x$ foreign=404":                "guest 401 401 false, key 403 403 false, admin 404 404 false",
		"read a GET /user/$x$ 200 has=$x$ foreign=403/404":            "guest 401 401 false, key 403 403 false, admin 403 404 false",
		"read a GET /user/$x$ 200 has=$x$ foreign=same":               "guest 401 401 false, key 403 403 false, admin 200 200 true",
		"read a GET /user/$x$ 200 has=$x$ foreign=404 admin=same":     "guest 401 401 false, key 403 403 false, admin 200 200 true",
		"read a GET /files/one/two 302 has=item-1":                    "guest 401 401 false, key 403 403 false",
		"read a GET /optional/$x$ 200 has=$x$ foreign=404":            "guest 404 404 false, key 403 403 false, admin 404 404 false",
		"read a GET /optional/$x$ 200 has=$x$ foreign=404 guest=401":  "guest 401 401 false, key 403 403 false, admin 404 404 false",
		"read link GET /optional/$x$ 200 has=$x$ owner=a foreign=404": "guest 404 404 false, revoked 404 404 false",
		"read guest GET /none/one 200 has=item-1":                     "",
		"read a GET /none/one 200 has=item-1":                         "guest 200 200 true",
		"read admin GET /admin/list 200 has=item-1":                   "guest 401 401 false, adminkey 403 403 false, a 403 403 false",
		"write a GET /user/$x$ 200 foreign=404":                       "guest 401 401 false, key 403 403 false",
		"write a GET /none/one 200":                                   "",
	} {
		steps, problems := parseModePlan("synthetic.plan", line, synthetic)
		if len(problems) > 0 || len(steps) != 1 {
			t.Errorf("the plan line %s is refused: %q", line, problems)
			continue
		}
		var roles []string
		for _, role := range steps[0].roles {
			roles = append(roles, fmt.Sprintf("%s %d %d %t", role.who, role.status.off, role.status.strict, role.shown))
		}
		if got := strings.Join(roles, ", "); got != want {
			t.Errorf("the plan line %s is repeated by %q, want %q", line, got, want)
		}
	}
	for _, text := range []string{"tags.name", "tags.name text", "name time", "tags.name later", "tags.name later soon", "tags.name later 1h,soon", "tags.name time\ntags.name secret"} {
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
		f := newModeForm(masks, now.Add(-time.Second))
		f.capture("act", id(r.first))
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

// TestAccountModeMasks checks each kind of mask that covers more than one
// value: what it hides gives one form, and what it must not hide shows.
func TestAccountModeMasks(t *testing.T) {
	now := time.Now().UTC()
	in := func(after time.Duration) string { return now.Add(after).Format(time.RFC3339Nano) }
	const one, two = "00000001-0000-4000-8000-000000000001", "00000002-0000-4000-8000-000000000002"
	for _, test := range []struct{ masks, base, alike, other string }{
		{"/x.list set", `{"list":["p","q"],"rest":[1,2]}`, `{"list":["q","p"],"rest":[1,2]}`, `{"list":["p","q"],"rest":[2,1]}`},
		{"/x.* set", `{"list":["p","q"]}`, `{"list":["q","p"]}`, `{"list":["p","p"]}`},
		{"/x.* pair", `{"n_a":1,"n_b":2,"m_a":3,"m_b":4}`, `{"n_a":2,"n_b":1,"m_a":4,"m_b":3}`, `{"n_a":2,"n_b":1,"m_a":3,"m_b":4}`},
		{"/x.list set\n/x.id number", `{"list":[{"id":5,"kind":"p"},{"id":6,"kind":"q"}]}`, `{"list":[{"id":5,"kind":"q"},{"id":6,"kind":"p"}]}`, `{"list":[{"id":5,"kind":"p"},{"id":6,"kind":"p"}]}`},
		{"/x.ref id", `{"ref":"` + one + `"}`, `{"ref":"` + two + `"}`, `{"ref":""}`},
		{"/x.state any", `{"state":"p","kept":1}`, `{"kept":1}`, `{"state":"p","kept":2}`},
		{"/x.due later 1h,2h", `{"due":"` + in(time.Hour) + `"}`, `{"due":"` + in(2*time.Hour) + `"}`, `{"due":"` + in(3*time.Hour) + `"}`},
		{"/x.* secret", "text/csv \nbody", "text/csv \nanother", "text/html \nbody"},
		{"answer.key secret", `{"key":"p"}`, `{"key":"q"}`, `{"key":""}`},
		{"/y.key secret", `{"key":"p"}`, `{"key":"p"}`, `{"key":"q"}`},
	} {
		masks, problems := parseModeMasks(test.masks)
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		form := func(raw string) string { return newModeForm(masks, now).answer("/x", raw) }
		if form(test.base) != form(test.alike) {
			t.Errorf("%s: %s and %s differ", test.masks, form(test.base), form(test.alike))
		}
		if form(test.base) == form(test.other) {
			t.Errorf("%s hides the difference between %s and %s", test.masks, test.base, test.other)
		}
	}
	// A mask that hides nothing is one to remove.
	for name, idle := range map[string]string{
		"/x.at time": `{"at":"2001-02-03T04:05:06Z"}`, "/x.key secret": `{"key":""}`, "/x.took number": `{"took":-1}`,
		"/x.list set": `{"list":["p"]}`, "/x.* pair": `{"n":1}`, "/x.ref id": `{"ref":null}`, "/x.state any": `{"kept":1}`,
	} {
		masks, _ := parseModeMasks(name)
		f := newModeForm(masks, now)
		if f.answer("/x", idle); len(f.used) > 0 {
			t.Errorf("%s counts as used by %s", name, idle)
		}
	}
}

// TestAccountModeOwnRuns checks that only runs that the scheduler started
// for the installation are left out of the comparison, and only those that
// completed or that the stop of the server cut off.
func TestAccountModeOwnRuns(t *testing.T) {
	row := func(account, trigger, status, error string) string {
		return fmt.Sprintf(`{"error":%q,"status":%q,"triggered_by":%q,"user_id":%q}`, error, status, trigger, account)
	}
	shown := []string{row("a", "schedule", "completed", ""), row("a", "schedule", "failed", "shutdown"), row("system", "manual", "completed", ""),
		row("system", "manual", "failed", "shutdown"), row("system", "start", "failed", "boom")}
	got := modeWithoutOwnRuns(t, map[string][]string{"background_jobs": append([]string{
		row("system", "start", "completed", ""), row("system", "schedule", "completed", ""), row("system", "start", "failed", "shutdown")}, shown...)})
	if !slices.Equal(got["background_jobs"], shown) {
		t.Errorf("the comparison keeps %q, want %q", got["background_jobs"], shown)
	}
}

// TestAccountModeQueueRuns checks that another run of a queue shows between
// two looks at one server, but moves no number of an id.
func TestAccountModeQueueRuns(t *testing.T) {
	const run, track = "00000001-0000-4000-8000-000000000001", "00000002-0000-4000-8000-000000000002"
	form := func(jobs ...string) map[string][]string {
		s := modeServer{t: t, run: &modeRun{form: newModeForm(modeMasks{}, time.Now())}}
		return s.form(map[string][]string{"background_jobs": jobs, "tracks": {`{"id":"` + track + `"}`}})
	}
	none, one := form(), form(fmt.Sprintf(`{"error":null,"id":%q,"job_type":%q,"status":"completed"}`, run, modeQueueKinds[0]))
	if reflect.DeepEqual(none, one) {
		t.Error("another run of a queue goes unnoticed")
	}
	if !slices.Equal(none["tracks"], one["tracks"]) {
		t.Errorf("another run of a queue turns %q into %q", none["tracks"], one["tracks"])
	}
}

// TestAccountModeCountedRequests checks that two requests look the same in
// one window and in two, and that a third one shows.
func TestAccountModeCountedRequests(t *testing.T) {
	rows := func(counts ...int) []string {
		var rows []string
		for minute, count := range counts {
			rows = append(rows, fmt.Sprintf(`{"count":%d,"window_start":"2026-01-02T03:%02d:00+00:00","expires_at":"2026-01-02T03:%02d:00+00:00"}`, count, minute, minute+1))
		}
		return modeCountedRequests(t, map[string][]string{"agent_rate_limits": rows})["agent_rate_limits"]
	}
	if one, two := rows(2), rows(1, 1); !slices.Equal(one, two) {
		t.Errorf("two requests are %q in one window and %q in two", one, two)
	}
	if slices.Equal(rows(2), rows(2, 1)) {
		t.Error("another request goes unnoticed")
	}
}
