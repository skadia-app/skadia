// Package tasks is the task engine of the API process: a catalogue of task
// definitions, schedules stored in task_schedules, runs recorded as
// background_jobs rows, and the loops that claim, supervise, complete and reap
// them across several API instances.
//
// Two rules that are easy to miss:
//
//   - A run an admin cancelled (error "cancelled") is never retried, even
//     when its task has a Retry list, and notifies nobody: the cancellation
//     must not come back by itself. The schedule continues with its regular
//     next time.
//   - Running rows without a worker id (written by command-line subcommands,
//     a server of an earlier version or other processes that run without a
//     worker identity) hold their resource class and their per-user unique
//     index while they run. The stamp trigger records the writing session's
//     login role and client address on them. When that role is the
//     engine's own, the reaper fails such a row as interrupted once no
//     unstamped session of that role from that address is connected
//     (unstampedWriterGoneSQL); rows of other roles are never reaped. Behind a shared address
//     (Unix socket, NAT, connection pooler) another connected unstamped
//     session keeps the row running, even when its own writer crashed; the
//     admin cancel (CancelRun) is the way out: it ends such a row at once as
//     cancelled, without stopping a process that may still run the job. The
//     owner's cancel leaves such rows alone. Lease jobs (run_params set) and
//     the ML service's rows are neither reaped nor ended this way.
//
// A known limit of self-fencing: a worker without a heartbeat for longer
// than FenceAfter stops only its local job set (engine runs and jobs started
// through GoJob). Other jobs that handlers start through the shutdown
// manager, and the import rows, keep running on it, while peers end their
// rows as interrupted once the lease has passed; restarting such a job then
// runs it twice. They are not stopped because they are not registered by
// row, some ignore their context, and their handlers would report the stop
// as an admin cancellation. The heartbeat falls back to the worker pool when
// its own connection fails, so the limit applies only to a worker that
// cannot reach the database at all while it keeps running.
//
// Transaction-mode connection pooling between the API and the database is
// not supported: the worker identity is a session setting (skadia.worker_id,
// set when a pool connection opens) and the reaper lock is a session
// advisory lock, and both need one server session per client connection.
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// Locality says where a task runs.
type Locality int

const (
	// Cluster tasks are claimed once per due time by one task worker.
	Cluster Locality = iota
	// Instance tasks run on every instance for itself, without a schedule row.
	Instance
)

// String returns the API name of the locality.
func (l Locality) String() string {
	if l == Instance {
		return "instance"
	}
	return "cluster"
}

// Scope values of a task and its schedules.
const (
	ScopeSystem = "system"
	ScopeUser   = "user"
)

// SystemUserID is the background_jobs.user_id of system-scope runs.
const SystemUserID = database.SystemJobUserID

// Resource classes (§4.6).
const (
	ResourceNone     = ""
	ResourceGeodata  = "geodata"
	ResourceUserBulk = "user_bulk"
	// ResourceUserFetch holds the fetches from a service, two at once like
	// user_bulk, so that neither class holds up the other.
	ResourceUserFetch = "user_fetch"
	// ResourceOfflineMap holds one run cluster-wide. It neither waits for
	// nor blocks the class geodata: building the offline map and importing
	// map data proceed side by side.
	ResourceOfflineMap = "offline_map"
)

// windowApplies reports whether the maintenance window holds back runs of
// the resource class that no admin requested.
func windowApplies(class string) bool {
	return class == ResourceGeodata || class == ResourceOfflineMap
}

// Volume names a worker may declare in SKADIA_TASK_VOLUMES.
const (
	VolumeOSM      = "osm"
	VolumeDEM      = "dem"
	VolumeRouting  = "routing"
	VolumeBRouter  = "brouter"
	VolumeCoverage = "coverage"
	VolumeLibrary  = "library"
	// VolumeOfflineMap is the offline map directory (its scratch space and,
	// for the local store, the published archives). A worker lists it only
	// while its write probe succeeds (Config.VolumeProbes).
	VolumeOfflineMap = "offline_map"
)

// AllVolumes lists every known volume name in canonical order.
var AllVolumes = []string{VolumeOSM, VolumeDEM, VolumeRouting, VolumeBRouter, VolumeCoverage, VolumeLibrary, VolumeOfflineMap}

// NoLimit passed to Reporter.BeginUnit switches the runtime limit off for that unit.
const NoLimit time.Duration = -1

// Trigger values (background_jobs.triggered_by, task_schedules.next_trigger).
const (
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"
	TriggerRetry    = "retry"
	TriggerEvent    = "event"
	TriggerStart    = "start"
	TriggerTask     = "task"
)

// Causes carried by a cancelled run context (context.Cause). A task that keeps
// state per subject inspects them with errors.Is.
var (
	ErrCauseCancelled     = errors.New("cancelled")
	ErrCauseTimeout       = errors.New("timeout")
	ErrCauseDiskLow       = errors.New("disk_low")
	ErrCauseOwnershipLost = errors.New("ownership_lost")
	ErrCauseShutdown      = errors.New("shutdown")
)

// ErrNotThisWorker, wrapped by an error of Definition.VolumesFn, says that
// this worker must not run the task now although it may have every volume,
// for example because it would compute another result than the other
// workers. The schedule stays due for another worker, as for a missing
// volume.
var ErrNotThisWorker = errors.New("task cannot run on this worker")

// Error codes stored in background_jobs.error by the engine.
const (
	CodeCancelled     = "cancelled"
	CodeTimeout       = "timeout"
	CodeDiskLow       = "disk_low"
	CodeInterrupted   = "interrupted"
	CodeShutdown      = "shutdown"
	CodePanic         = "panic"
	CodeOwnerNotAllow = "owner_not_permitted"
)

// ParamField describes one run parameter an admin may edit in the schedule
// editor.
type ParamField struct {
	Key     string   `json:"key"`
	Kind    string   `json:"kind"` // "enum" | "bool"
	Options []string `json:"options,omitempty"`
	Default any      `json:"default"`
}

// Param field kinds.
const (
	ParamKindEnum = "enum"
	ParamKindBool = "bool"
)

// Definition is one task of the catalogue (§4.2).
type Definition struct {
	// Work applies only to system schedules. User schedules take their owner from the locked row.
	Work              dbaccount.WorkOrigin                            `json:"-"`
	Key               string                                          // unique, dotted
	JobType           string                                          // background_jobs.job_type; defaults to Key
	Scope             string                                          // "system" | "user"
	Locality          Locality                                        // Cluster or Instance
	Resource          string                                          // "" | "geodata" | "user_bulk" | "user_fetch" | "offline_map"
	NeedsVolumes      []string                                        // subset of AllVolumes
	VolumesFn         func(context.Context, pgx.Tx) ([]string, error) // replaces NeedsVolumes, tx is nil outside a bound claim. Errors leave the schedule due (ErrNotThisWorker without a warning)
	BuildCapabilities []string                                        // capability keys that must be configured on the worker
	MaxRuntime        time.Duration                                   // required for Cluster tasks; default limit of a unit of work
	Retry             []time.Duration                                 // backoff after a failed attempt; nil = none
	RetryInterrupted  bool                                            // may an attempt killed with its worker be retried
	TimeoutFinal      bool                                            // a run stopped at its time limit fails for good: it would take as long again
	UserSchedulable   bool
	MinInterval       time.Duration // lower bound for user schedules and user run-now
	Hidden            bool          // grouped under "System maintenance"
	OwnNotices        bool          // the task itself tells its owner what matters; the engine never does
	Enabled           func() (ok bool, reason string)
	DisabledCode      string // stable code reported while Enabled() is false; "" = DisabledByServerConfig
	ValidateParams    func(raw json.RawMessage) error
	ParamFields       []ParamField
	// ScheduleKinds are the timing kinds admins (system tasks) or users
	// (user-schedulable tasks) may give schedules of the task, out of
	// OfferableScheduleKinds; nil offers AdminScheduleKinds. A task whose
	// run must happen once, such as a planned change, offers only KindOnce;
	// KindManual is offered only by a task that lists it. Built-in schedules
	// are not affected.
	ScheduleKinds []string
	DiskGuard     bool     // cancel the run when free space on its volumes falls below half the reserve
	Requests      []string // task keys whose run this task requests
	RunNow        func(ctx context.Context) error
	// Ended runs inside the completion transaction of every run of the task,
	// after the run row was ended — also when the reaper ends a run whose
	// worker died —, so that state a run could not clean up itself is
	// released together with the run's end. Best effort: it runs in a
	// savepoint, and a failure is logged without rolling the completion back.
	Ended            func(ctx context.Context, tx pgx.Tx) error
	EventMinInterval time.Duration
	// EventKeys are the events (e.g. "geodata.changed") its owners may let a
	// user-scope task follow with an event schedule; one such schedule per
	// user and key. Empty: no event schedules can be created.
	EventKeys     []string
	Run           func(ctx context.Context, rc RunContext) error
	Builtin       *BuiltinSchedule
	InstanceEvery time.Duration // Locality Instance only
}

// BuiltinSchedule is the schedule the engine seeds for a task.
type BuiltinSchedule struct {
	Key              string
	Timing           Timing
	RunAtStart       bool
	Required         bool // cannot be disabled; enabled again at every engine start
	TimingFromConfig bool // timing rewritten from Timing at every engine start, read-only in the API
}

// RunContext is what a run receives besides its context.
type RunContext struct {
	JobID, UserID  string // UserID = "system" for system scope
	Params         json.RawMessage
	Event          json.RawMessage
	Reporter       Reporter
	TriggeredBy    string
	Period         time.Duration // nominal period of the run's schedule; 0 for once and event schedules
	ContinuesSince time.Time     // start of the first run of a chain stopped by orderly shutdowns; zero otherwise
}

// AdminRequested reports whether an admin asked for this run, so that the
// maintenance window and freshness rules do not apply.
func (rc RunContext) AdminRequested() bool { return rc.TriggeredBy == TriggerManual }

// Reporter records progress of a run. There is no Complete or Fail: only the
// engine ends a run.
type Reporter interface {
	SetPhase(phase string)
	SetTotal(total int64)
	SetProgress(current int64)
	SetMessage(code string, params map[string]any)
	// BeginUnit starts the next subject of a run over several and restarts
	// the runtime clock with limit (0 = MaxRuntime, NoLimit = none).
	BeginUnit(label string, limit time.Duration)
	// PauseDiskGuard pauses the disk guard around a step that only removes data.
	PauseDiskGuard(paused bool)
}

// SkippedError returned by Run is not a failure: the run ends completed with
// metadata skipped=true and the schedule is due again after RetryAfter (at
// least a minute).
//
// A Final skip says that trying again soon cannot help, for example because
// the subject of the run no longer exists. RetryAfter is then ignored: the
// schedule continues with its regular next run as after a success — a once
// schedule is disabled, interval and calendar schedules wait for their next
// regular time. A skip never starts a retry of the task's Retry policy.
type SkippedError struct {
	RetryAfter time.Duration
	Reason     string
	Final      bool
	// PreserveFailures defers the same attempt during a service hold-off.
	// Only meaningful for a non-final skip.
	PreserveFailures bool
}

func (e *SkippedError) Error() string {
	if e.Final {
		return fmt.Sprintf("skipped: %s (final)", e.Reason)
	}
	return fmt.Sprintf("skipped: %s (retry after %s)", e.Reason, e.RetryAfter)
}

// ErrNothingToDo returned by Run ends the run like a success, but without a
// trace: its row is deleted and nobody is notified. A SkippedError in contrast
// makes the schedule due again.
var ErrNothingToDo = errors.New("nothing to do")

// PermanentError marks err as a failure that trying again cannot cure, for
// example a change the rules refuse. The run skips the task's Retry policy
// (also when it is itself a retry) and ends exactly like a final failure
// after the last retry: the run row is failed with err's text as its error,
// the schedule gets last_status failed, last_error and consecutive_failures
// + 1, retry_attempt 0 and its regular next run (a once schedule is
// disabled), and admins are notified of a system run as for any final
// failure. A request made during the run still wins as after any failure.
// A cancellation or another cause the engine set on the run's context wins
// over the mark. Nil stays nil.
func PermanentError(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// IsPermanent recognizes permanent task failures and database identity refusals.
func IsPermanent(err error) bool {
	_, ok := errors.AsType[*permanentError](err)
	return ok || dbaccount.Refused(err)
}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// NotifiedError marks err as a failure the task has already told the
// admins about with a notification of its own (one that names the cause in
// terms the admins understand). When the run ends as a final failure the
// engine then sends no generic failure notification for it; everything else
// (retry, status, error text) is as for err. It combines with
// PermanentError in either order. A cancellation or another cause the engine
// set on the run's context wins over the mark, as does a failure the reaper
// records for a run whose worker died. Nil stays nil.
func NotifiedError(err error) error {
	if err == nil {
		return nil
	}
	return &notifiedError{err: err}
}

// IsNotified reports whether err carries the mark of NotifiedError.
func IsNotified(err error) bool {
	_, ok := errors.AsType[*notifiedError](err)
	return ok
}

type notifiedError struct{ err error }

func (e *notifiedError) Error() string { return e.err.Error() }
func (e *notifiedError) Unwrap() error { return e.err }

// AdminScheduleKinds are the timing kinds of schedules admins create, in
// API order; event schedules are built in only. A definition without
// ScheduleKinds offers these.
var AdminScheduleKinds = []string{KindOnce, KindInterval, KindCalendar}

// OfferableScheduleKinds are the timing kinds a definition may list in
// ScheduleKinds: AdminScheduleKinds plus KindManual, which only a task that
// lists it offers.
var OfferableScheduleKinds = []string{KindOnce, KindInterval, KindCalendar, KindManual}

// OffersKind reports whether admins may give schedules of the task timing
// kind kind (ScheduleKinds).
func (d *Definition) OffersKind(kind string) bool {
	if len(d.ScheduleKinds) == 0 {
		return slices.Contains(AdminScheduleKinds, kind)
	}
	return slices.Contains(d.ScheduleKinds, kind)
}

// offeredKinds returns the timing kinds admins may give schedules of the
// task (TaskInfo.ScheduleKinds).
func (d *Definition) offeredKinds() []string {
	if len(d.ScheduleKinds) == 0 {
		return slices.Clone(AdminScheduleKinds)
	}
	return slices.Clone(d.ScheduleKinds)
}

// Catalog holds task definitions. The package-level Register uses the
// default catalogue; tests build their own.
type Catalog struct {
	mu   sync.RWMutex
	defs map[string]*Definition
}

// NewCatalog returns an empty catalogue.
func NewCatalog() *Catalog { return &Catalog{defs: map[string]*Definition{}} }

var defaultCatalog = NewCatalog()

// DefaultCatalog returns the catalogue used by Register.
func DefaultCatalog() *Catalog { return defaultCatalog }

// Register adds def to the default catalogue. It panics on an invalid or
// duplicate definition (wiring error).
func Register(def Definition) { defaultCatalog.Register(def) }

// Register adds def to c. It panics on an invalid or duplicate definition.
func (c *Catalog) Register(def Definition) {
	if err := normalizeDefinition(&def); err != nil {
		panic(fmt.Sprintf("tasks: invalid definition %q: %v", def.Key, err))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, dup := c.defs[def.Key]; dup {
		panic(fmt.Sprintf("tasks: duplicate task key %q", def.Key))
	}
	if def.Builtin != nil {
		for _, other := range c.defs {
			if other.Builtin != nil && other.Builtin.Key == def.Builtin.Key {
				panic(fmt.Sprintf("tasks: duplicate builtin key %q", def.Builtin.Key))
			}
		}
	}
	d := def
	c.defs[def.Key] = &d
}

// Lookup returns the definition for key.
func (c *Catalog) Lookup(key string) (*Definition, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	d, ok := c.defs[key]
	return d, ok
}

// All returns every definition sorted by key.
func (c *Catalog) All() []*Definition {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]*Definition, 0, len(c.defs))
	for _, d := range c.defs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Origin returns the source of the callback identity, independent of who requested the run.
func (d *Definition) Origin() dbaccount.WorkOrigin {
	if d.Scope == ScopeUser {
		return dbaccount.WorkOrigin{Source: dbaccount.JobRow}
	}
	return d.Work
}

// Check the adoption gate before opening the claim transaction when the
// map reader has its own pool. Adoption only moves from pending to ready.
func (c *Catalog) clusterKeys(checkEnabled bool) []string {
	var keys []string
	for _, d := range c.All() {
		if d.Locality == Cluster {
			if checkEnabled && d.Enabled != nil {
				if ok, _ := d.Enabled(); !ok {
					continue
				}
			}
			keys = append(keys, d.Key)
		}
	}
	return keys
}

// hiddenKeys returns the keys of hidden tasks.
func (c *Catalog) hiddenKeys() []string {
	var keys []string
	for _, d := range c.All() {
		if d.Hidden {
			keys = append(keys, d.Key)
		}
	}
	return keys
}

func normalizeDefinition(def *Definition) error {
	if def.Key == "" {
		return errors.New("empty key")
	}
	if def.Run == nil {
		return errors.New("Run is nil")
	}
	if def.JobType == "" {
		def.JobType = def.Key
	}
	switch def.Scope {
	case ScopeSystem:
	case ScopeUser:
		if def.Work != (dbaccount.WorkOrigin{}) {
			return errors.New("user tasks always run as the schedule owner")
		}
	case "":
		def.Scope = ScopeSystem
	default:
		return fmt.Errorf("unknown scope %q", def.Scope)
	}
	switch def.Resource {
	case ResourceNone, ResourceGeodata, ResourceUserBulk, ResourceUserFetch, ResourceOfflineMap:
	default:
		return fmt.Errorf("unknown resource class %q", def.Resource)
	}
	for _, v := range def.NeedsVolumes {
		if !slices.Contains(AllVolumes, v) {
			return fmt.Errorf("unknown volume %q", v)
		}
	}
	for _, f := range def.ParamFields {
		if f.Key == "" {
			return errors.New("param field without key")
		}
		switch f.Kind {
		case ParamKindBool:
		case ParamKindEnum:
			if len(f.Options) == 0 {
				return fmt.Errorf("enum param field %q without options", f.Key)
			}
		default:
			return fmt.Errorf("param field %q: unknown kind %q", f.Key, f.Kind)
		}
	}
	if slices.Contains(def.EventKeys, "") {
		return errors.New("empty event key")
	}
	if len(def.EventKeys) > 0 && def.Scope != ScopeUser {
		return errors.New("event keys are for user-scope tasks")
	}
	for _, k := range def.ScheduleKinds {
		if !slices.Contains(OfferableScheduleKinds, k) {
			return fmt.Errorf("schedule kind %q cannot be offered", k)
		}
	}
	switch def.Locality {
	case Cluster:
		if def.MaxRuntime <= 0 {
			return errors.New("cluster task needs MaxRuntime")
		}
		if def.InstanceEvery != 0 {
			return errors.New("InstanceEvery is for instance tasks only")
		}
	case Instance:
		if def.InstanceEvery <= 0 {
			return errors.New("instance task needs InstanceEvery")
		}
		if def.Builtin != nil {
			return errors.New("instance task cannot have a builtin schedule")
		}
		if def.Resource != ResourceNone || len(def.NeedsVolumes) > 0 || def.VolumesFn != nil {
			return errors.New("instance task cannot use resources or volumes")
		}
	default:
		return fmt.Errorf("unknown locality %d", def.Locality)
	}
	if b := def.Builtin; b != nil {
		if b.Key == "" {
			return errors.New("builtin schedule without key")
		}
		if def.Scope != ScopeSystem {
			return errors.New("builtin schedules are system scope")
		}
		t := b.Timing
		// The timezone of a calendar builtin may be empty: the engine fills
		// in the tasks.timezone setting when it seeds the row.
		if t.Kind == KindCalendar && t.Timezone == "" {
			t.Timezone = "UTC"
		}
		if t.Kind == KindCalendar && t.Every > 1 && t.Anchor == "" {
			return errors.New("builtin calendar rhythm with every > 1 needs an anchor")
		}
		if err := t.Validate(); err != nil {
			return fmt.Errorf("builtin timing: %w", err)
		}
	}
	return nil
}

// Period returns the nominal period of the timing (RunContext.Period of its
// runs): the interval, or the calendar rhythm with a month counted as 30
// days; 0 for a timing without a rhythm.
func (t Timing) Period() time.Duration { return periodOf(t) }

// periodOf returns the nominal period of a timing (RunContext.Period).
func periodOf(t Timing) time.Duration {
	switch t.Kind {
	case KindInterval:
		return time.Duration(t.IntervalSeconds) * time.Second
	case KindCalendar:
		every := max(t.Every, 1)
		switch t.Frequency {
		case FreqDaily:
			return time.Duration(every) * 24 * time.Hour
		case FreqWeekly:
			return time.Duration(every) * 7 * 24 * time.Hour
		case FreqMonthly:
			return time.Duration(every) * 30 * 24 * time.Hour
		}
	}
	return 0
}
