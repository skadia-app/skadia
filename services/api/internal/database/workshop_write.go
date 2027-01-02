package database

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var (
	ErrWorkshopStale   = errors.New("workshop data changed")
	ErrWorkshopTarget  = errors.New("workshop target not found")
	ErrWorkshopInvalid = errors.New("invalid workshop change")
	// ErrWorkshopBusy: another transaction holds the account's workshop
	// lock and the caller asked not to wait for it.
	ErrWorkshopBusy = errors.New("workshop is being changed")
	// ErrWorkshopServerOnly: a client request contains an operation kind
	// only the server creates. It is also an ErrWorkshopInvalid.
	ErrWorkshopServerOnly = fmt.Errorf("%w: operation kind is created by the server only", ErrWorkshopInvalid)
)

// workshopServerOnlyKinds are operation kinds no client request may
// contain. A takeover switches the account to the workshop journal; only
// RunWorkshopTakeover plans and commits it, after its blocker checks, and
// records the outcome in workshop_takeover_checks. An archive restore
// replays the user's own journal without a request.
var workshopServerOnlyKinds = map[string]bool{"takeover": true}

// ValidateClient rejects a request from a client (the workshop preview and
// commit endpoints) that contains an operation kind only the server
// creates. Server code builds its requests itself and does not call it.
func (r WorkshopRequest) ValidateClient() error {
	for _, change := range r.Changes {
		if workshopServerOnlyKinds[change.Kind] {
			return ErrWorkshopServerOnly
		}
	}
	return nil
}

type WorkshopRequest struct {
	RequestID string            `json:"requestId"`
	Revision  string            `json:"revision"`
	Changes   []WorkshopChange  `json:"changes"`
	Decisions map[string]string `json:"decisions,omitempty"`
	Digest    string            `json:"digest,omitempty"`
	// source is set only by the server for changes it derives itself.
	source string
	now    time.Time
	// asked names the parts whose mountings the findings of planned changes
	// ask about.
	asked     map[string]bool
	mountings []workshop.Mounting
}

type WorkshopRef struct {
	Kind     string `json:"kind"`
	ID       string `json:"id,omitempty"`
	LocalRef string `json:"localRef,omitempty"`
	// createID is the ID the server chose for a created item.
	createID string
}

type WorkshopChange struct {
	Ref        string          `json:"ref,omitempty"`
	Kind       string          `json:"kind"`
	At         time.Time       `json:"at"`
	Order      int64           `json:"order"`
	Target     WorkshopRef     `json:"target"`
	Data       json.RawMessage `json:"data"`
	Supersedes string          `json:"supersedes,omitempty"`
	BeforeID   string          `json:"beforeId,omitempty"`
	// planned marks what the server worked out for a stated mounting. The
	// findings of that plan ask about the mountings it meets.
	planned         bool
	crankCorrection bool
}

type WorkshopImpact struct {
	Target     workshop.Target                      `json:"target"`
	Activities []string                             `json:"activities"`
	Before     map[workshop.Metric]workshop.Counter `json:"before"`
	After      map[workshop.Metric]workshop.Counter `json:"after"`
}

// WorkshopName is what the preview calls equipment, a part, a maintenance
// task or a measurement series.
type WorkshopName = workshop.RecordName

type WorkshopIssue struct {
	Key      string          `json:"key"`
	Code     string          `json:"code"`
	Target   workshop.Target `json:"target"`
	Severity string          `json:"severity"`
	// Scope is WorkshopIssueChange for an issue the previewed changes
	// raise, also at a later change they affect, and WorkshopIssueExisting
	// for one the account had before. Those belong to the review; a
	// blocking one still prevents the commit.
	Scope      string         `json:"scope,omitempty"`
	Parameters map[string]any `json:"parameters,omitempty"`
	Choices    []string       `json:"choices,omitempty"`
}

// Severity of a WorkshopIssue. A blocking one prevents the commit.
const (
	WorkshopBlocking = "blocking"
	WorkshopWarning  = "warning"
)

const (
	WorkshopIssueChange   = "change"
	WorkshopIssueExisting = "existing"
)

type WorkshopMountImpact struct {
	Before WorkshopMountChanges `json:"before"`
	After  WorkshopMountChanges `json:"after"`
}

// WorkshopMountChanges lists physical attachments and the mountings at
// gear that one side of a preview has and the other has not.
type WorkshopMountChanges struct {
	Direct    []workshop.DirectSpan `json:"direct"`
	Effective []WorkshopMountUse    `json:"effective"`
}

// WorkshopMountUse is one mounting with what the activities prove for it.
type WorkshopMountUse struct {
	WorkshopMount
	Activities  float64 `json:"activities"`
	DistanceM   float64 `json:"distanceM"`
	MovingTimeS float64 `json:"movingTimeS"`
	// Totals holds the same readings with what is known about them.
	Totals WorkshopTotals `json:"totals"`
}

type WorkshopPreview struct {
	CostImpact    []workshop.CostImpact      `json:"costImpact,omitempty"`
	MountImpact   WorkshopMountImpact        `json:"mountImpact"`
	ServiceImpact []workshop.ServiceImpact   `json:"serviceImpact,omitempty"`
	References    map[string]workshop.Target `json:"references,omitempty"`
	Revision      string                     `json:"revision"`
	Digest        string                     `json:"digest"`
	Operations    []workshop.Operation       `json:"operations"`
	Legacy        *workshop.LegacyReport     `json:"legacy,omitempty"`
	Impact        []WorkshopImpact           `json:"impact"`
	Issues        []WorkshopIssue            `json:"issues"`
	// Merge describes a merge side by side; other changes have none.
	Merge *MergeSummary `json:"merge,omitempty"`
	// ReceiptTitles names the receipts the operations and cost impact refer
	// to, by ID; receipts without a name or file are left out.
	ReceiptTitles map[string]string `json:"receiptTitles,omitempty"`
	// Names names everything the preview mentions by ID, whatever part of
	// the account the page shows: equipment and parts, including those the
	// request creates, and recorded tasks and measurement series.
	Names map[string]WorkshopName `json:"names,omitempty"`
	// ActivityTitles names the activities the preview mentions, by ID;
	// untitled activities are left out.
	ActivityTitles map[string]string `json:"activityTitles,omitempty"`
	// Superseded holds the recorded operations that Operations correct or
	// cancel, by ID.
	Superseded map[string]workshop.Operation `json:"superseded,omitempty"`
}

// blocking returns the issues that prevent a commit of the preview.
func (preview WorkshopPreview) blocking() []WorkshopIssue {
	var issues []WorkshopIssue
	for _, issue := range preview.Issues {
		if issue.Severity == WorkshopBlocking {
			issues = append(issues, issue)
		}
	}
	return issues
}

type WorkshopResult struct {
	References   map[string]workshop.Target `json:"references,omitempty"`
	RequestID    string                     `json:"requestId"`
	Revision     string                     `json:"revision"`
	OperationIDs []string                   `json:"operationIds"`
}

func workshopDigest(parts ...any) (string, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, p := range parts {
		if err := enc.Encode(p); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// digest confirms the preview together with the data it was planned on.
func (s *workshopSnapshot) digest(hash string, preview WorkshopPreview) (string, error) {
	return workshopDigest(hash, s.items, s.assignments, preview)
}

// MaxWorkshopChanges bounds one request. Every preview and commit replays
// the account history with all its changes; a few hundred covers the largest
// edits the workshop builds (a template applied to a bike) many times over.
const MaxWorkshopChanges = 500

func (r WorkshopRequest) hash(userID string) (string, error) {
	if len(r.Changes) > MaxWorkshopChanges {
		return "", invalidWorkshop(WorkshopInvalidTooMany, nil)
	}
	if id, err := uuid.Parse(r.RequestID); err != nil || id.String() != r.RequestID || id == uuid.Nil || len(r.Changes) == 0 || r.Revision == "" {
		return "", invalidWorkshop(WorkshopInvalidRequest, nil)
	}
	r.Digest = ""
	return workshopDigest(userID, r)
}

func (db *DB) PreviewWorkshop(ctx context.Context, userID string, r WorkshopRequest) (WorkshopPreview, error) {
	hash, err := r.hash(userID)
	if err != nil {
		return WorkshopPreview{}, err
	}
	var preview WorkshopPreview
	err = db.withWorkshopPreview(ctx, userID, func(tx pgx.Tx, s *workshopSnapshot) (err error) {
		if preview, _, err = s.planRequest(ctx, tx, r, hash); err != nil {
			return err
		}
		return preview.addTitles(ctx, tx, s, userID)
	})
	if err != nil {
		return WorkshopPreview{}, err
	}
	return preview, nil
}

var workshopIDPattern = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func (preview *WorkshopPreview) addSuperseded(s *workshopSnapshot) error {
	ids := map[string]bool{}
	for _, op := range preview.Operations {
		if op.Supersedes != "" {
			ids[op.Supersedes] = true
		}
	}
	if len(ids) == 0 {
		return nil
	}
	edits := s.projection.Corrections()
	preview.Superseded = map[string]workshop.Operation{}
	for _, op := range s.history {
		if !ids[op.ID] {
			continue
		}
		view, err := edits.History(op)
		if err != nil {
			return err
		}
		preview.Superseded[op.ID] = s.withOrigin(view)
	}
	return nil
}

// addTitles names what the preview mentions and adds the recorded operations
// it replaces. It runs after the digest, so renaming never makes a preview
// stale. The IDs are read from the encoded preview: every kind of operation,
// issue and effect refers to equipment and activities in its own way, and one
// that is left out here would show without a name.
func (preview *WorkshopPreview) addTitles(ctx context.Context, tx pgx.Tx, s *workshopSnapshot, userID string) error {
	if err := preview.addSuperseded(s); err != nil {
		return err
	}
	encoded, err := json.Marshal(preview)
	if err != nil {
		return err
	}
	ids := workshopIDPattern.FindAllString(string(encoded), -1)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	names := map[string]WorkshopName{}
	for _, item := range s.items {
		names[item.Target.ID] = WorkshopName{Name: item.Name, Number: item.Number}
	}
	for _, task := range s.projection.Services.Tasks {
		names[task.ID] = WorkshopName{Name: task.Name}
	}
	for _, series := range s.projection.Services.Series {
		names[series.ID] = WorkshopName{Name: series.Name}
	}
	for _, id := range ids {
		if name := names[id]; name.Name != "" {
			if preview.Names == nil {
				preview.Names = map[string]WorkshopName{}
			}
			preview.Names[id] = name
		}
	}
	if preview.ActivityTitles, err = loadWorkshopActivityTitles(ctx, tx, userID, ids); err != nil {
		return err
	}
	preview.ReceiptTitles, err = previewReceiptTitles(ctx, tx, userID, *preview)
	return err
}

func (db *DB) workshopTx(ctx context.Context, userID string, opts pgx.TxOptions) (pgx.Tx, error) {
	if _, err := uuid.Parse(userID); err != nil {
		return nil, ErrWorkshopTarget
	}
	return beginUserTx(ctx, db.Pool, userID, opts)
}

// workshopCommit adjusts a commit for callers other than the API request.
type workshopCommit struct {
	// tryLock returns ErrWorkshopBusy instead of waiting for the lock.
	tryLock bool
	// prepare runs under the lock before the plan; an error aborts.
	prepare func(ctx context.Context, tx pgx.Tx) error
	// derive builds the changes of a derived request from the locked state
	// they are planned on. It may write what needs no journal entry itself;
	// without a change that is all the commit does.
	derive func(ctx context.Context, tx pgx.Tx, s *workshopSnapshot) ([]WorkshopChange, error)
	// record runs after the journal was appended, in the same transaction.
	record func(ctx context.Context, tx pgx.Tx, preview WorkshopPreview, revision string) error
	// source marks a change the server derived from an older endpoint,
	// import or assistant. It is planned against the current revision and
	// committed only when the plan raises no blocking issue.
	source string
	// holdRevision makes other writers of the source data wait for this
	// commit instead of making it stale. The commit then reads after it has
	// its locks: a snapshot taken before them fails again with every write
	// that finished while it waited.
	holdRevision bool
	// borrowed means the caller already holds the workshop lock and
	// continues after the journal write with the original projection rights.
	borrowed bool
	review   *WorkshopReview
}

const WorkshopAttempts = 10

// Every retry reads the receipt and recomputes the original preview. A
// serialization retry must never silently approve a new set of effects.
func (db *DB) CommitWorkshop(ctx context.Context, userID string, r WorkshopRequest) (WorkshopResult, error) {
	return db.commitWorkshop(ctx, userID, r, workshopCommit{})
}

func (db *DB) commitWorkshop(ctx context.Context, userID string, r WorkshopRequest, c workshopCommit) (WorkshopResult, error) {
	var hash string
	if c.source == "" {
		var err error
		hash, err = r.hash(userID)
		if err != nil {
			return WorkshopResult{}, err
		}
		if r.Digest == "" {
			return WorkshopResult{}, invalidWorkshop(WorkshopInvalidRequest, nil)
		}
	}
	attempts := WorkshopAttempts
	if c.tryLock {
		attempts = 3
	}
	for i := range attempts {
		// Activity processing raises the revision with every write. An
		// account it keeps changing would never see a commit succeed, so
		// later attempts hold the revision from the start.
		c.holdRevision = i >= 2 && !c.tryLock
		result, err := db.commitWorkshopOnce(ctx, userID, r, hash, c)
		if !isTransientPgError(err) {
			return result, err
		}
	}
	return WorkshopResult{}, ErrWorkshopBusy
}

func (db *DB) commitWorkshopOnce(ctx context.Context, userID string, r WorkshopRequest, hash string, c workshopCommit) (WorkshopResult, error) {
	var empty WorkshopResult
	opts := pgx.TxOptions{IsoLevel: pgx.Serializable}
	if c.holdRevision {
		// The first query of a serializable transaction fixes its snapshot,
		// before any lock can be taken. With the revision held no source
		// data can change, so every statement reads the same state.
		opts.IsoLevel = pgx.ReadCommitted
	}
	tx, err := db.workshopTx(ctx, userID, opts)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	result, err := writeWorkshopTx(ctx, tx, userID, r, hash, c)
	if err != nil {
		return empty, err
	}
	if err = tx.Commit(ctx); err != nil {
		return empty, err
	}
	return result, nil
}

// writeWorkshopTx never ends its caller's transaction. In particular,
// deriving no changes can still leave prepared records to commit.
func writeWorkshopTx(ctx context.Context, tx pgx.Tx, userID string, r WorkshopRequest, hash string, c workshopCommit) (WorkshopResult, error) {
	var empty WorkshopResult
	if c.tryLock {
		// Legacy writers only try the shared side of this lock. Waiting here
		// would make all of them fail until the current holder finishes.
		if locked, err := tryLockWorkshop(ctx, tx, userID); err != nil {
			return empty, err
		} else if !locked {
			return empty, ErrWorkshopBusy
		}
	} else if !c.borrowed {
		if err := lockWorkshop(ctx, tx, userID); err != nil {
			return empty, err
		}
	}
	var old WorkshopResult
	var matches bool
	err := tx.QueryRow(ctx, `SELECT COALESCE(body_hash=$3 AND digest=$4,false),COALESCE(result,'{}')
 FROM workshop_requests WHERE user_id=$1 AND id=$2`, userID, r.RequestID, hash, r.Digest).Scan(&matches, &old)
	if err == nil {
		// The server names a derived request after its cause, see
		// WithWorkshopRequest: the same name is the same change.
		if !matches && c.source == "" {
			return empty, ErrWorkshopStale
		}
		return old, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return empty, err
	}
	if err := c.prepareWorkshop(ctx, tx, userID); err != nil {
		return empty, err
	}
	return applyWorkshopTx(ctx, tx, userID, r, hash, c)
}

func (c workshopCommit) prepareWorkshop(ctx context.Context, tx pgx.Tx, userID string) error {
	if c.prepare != nil || c.holdRevision {
		// Other writers of equipment lock the account row last, when their
		// transaction raises the revision. Lock in the same order; prepare
		// may take a part number from the account row.
		if err := lockWorkshopInventory(ctx, tx, userID); err != nil {
			return err
		}
	}
	if c.holdRevision && !c.borrowed {
		if err := ensureWorkshopAccount(ctx, tx, userID); err != nil {
			return err
		}
	}
	if c.holdRevision {
		if err := holdWorkshopRevision(ctx, tx, userID, c.borrowed); err != nil {
			return err
		}
	}
	if c.prepare != nil {
		if err := c.prepare(ctx, tx); err != nil {
			return err
		}
	}
	if !c.borrowed {
		return ensureWorkshopAccount(ctx, tx, userID)
	}
	active, err := workshopActive(ctx, tx, userID)
	if err == nil && !active {
		return ErrGearWritePathChanged
	}
	return err
}

// The first pass of an external operation enters here without acquiring
// inventory locks. The review always stops that pass before any writes.
func applyWorkshopTx(ctx context.Context, tx pgx.Tx, userID string, r WorkshopRequest, hash string, c workshopCommit) (WorkshopResult, error) {
	var empty WorkshopResult
	s, err := loadWorkshopSnapshot(ctx, tx, userID)
	if err != nil {
		return empty, err
	}
	if c.source != "" {
		if c.derive != nil {
			if r.Changes, err = c.derive(ctx, tx, s); err != nil {
				return empty, err
			}
			if len(r.Changes) == 0 {
				return empty, c.review.check(s, WorkshopPreview{}, s.projection)
			}
		}
		// A derived change has no client preview to compare against.
		r.Revision, r.source = s.revision, c.source
		if hash, err = r.hash(userID); err != nil {
			return empty, err
		}
	}
	if c.review != nil {
		r.now = c.review.now
	}
	preview, p, err := s.planRequest(ctx, tx, r, hash)
	if err != nil {
		return empty, err
	}
	if c.source != "" {
		if conflict := workshopCompatConflict(preview); conflict != nil {
			return empty, conflict
		}
		r.Digest = preview.Digest
	}
	if preview.Digest != r.Digest {
		return empty, ErrWorkshopStale
	}
	if len(preview.blocking()) > 0 {
		return empty, &WorkshopInvalidError{Condition: WorkshopInvalidUnsettled, Issues: preview.blocking()}
	}
	if err = c.review.check(s, preview, p); err != nil {
		return empty, err
	}
	return c.storeWorkshop(ctx, tx, s, r, hash, preview, p)
}

func (s *workshopSnapshot) lockWorkshopEffects(ctx context.Context, tx pgx.Tx) error {
	userID := s.owner
	var err error
	if s.merge != nil {
		// Beyond the approved evidence, the user may have taken the merged
		// gear off activities, which now applies to the primary.
		var affected []string
		if affected, err = queryGearMergeActivities(ctx, tx, gearMergeActivitiesSQL, userID, s.mergeSource.ID); err != nil {
			return err
		}
		if err = lockWorkshopActivities(ctx, tx, userID, append(affected, s.merge.ActivityIDs...)); err != nil {
			return err
		}
	}
	if err = lockWorkshopConversionActivities(ctx, tx, userID, s.conversions); err != nil {
		return err
	}
	if err = s.applyAssignmentDecisions(ctx, tx); err != nil {
		return err
	}
	if err = lockWorkshopInventory(ctx, tx, userID); err != nil {
		return err
	}
	return nil
}

func (s *workshopSnapshot) writeWorkshopProjection(ctx context.Context, tx pgx.Tx, p workshop.Projection) error {
	userID := s.owner
	var err error
	if err = ownWorkshopProjection(ctx, tx, userID); err != nil {
		return err
	}
	if err = insertWorkshopIdentities(ctx, tx, userID, s.registrations); err != nil {
		return err
	}
	if err = applyWorkshopConversions(ctx, tx, userID, s.conversions); err != nil {
		return err
	}
	if s.merge != nil {
		if err = s.applyMerge(ctx, tx); err != nil {
			return err
		}
	}
	if err = s.projectEdits(ctx, tx, p); err != nil {
		return err
	}
	for i, item := range s.items {
		if item.Target.Kind == workshop.GearTarget && p.Redirects[item.Target.ID] != "" || p.Merges[item.Target] != (workshop.Target{}) {
			s.items[i].Review = workshop.ReviewConverted
		}
	}
	return nil
}

func (c workshopCommit) storeWorkshop(ctx context.Context, tx pgx.Tx, s *workshopSnapshot, r WorkshopRequest, hash string, preview WorkshopPreview, p workshop.Projection) (WorkshopResult, error) {
	var empty WorkshopResult
	if err := s.lockWorkshopEffects(ctx, tx); err != nil {
		return empty, err
	}
	var err error
	var previous string
	if c.borrowed {
		if err = tx.QueryRow(ctx, "SELECT COALESCE(current_setting('skadia.workshop_projection_owner',true),'')").Scan(&previous); err != nil {
			return empty, err
		}
	}
	if err = s.writeWorkshopProjection(ctx, tx, p); err != nil {
		return empty, err
	}
	out, err := s.publishWorkshopRequest(ctx, tx, r, hash, preview, p)
	if err != nil {
		return empty, err
	}
	if c.borrowed {
		if err = ownWorkshopProjection(ctx, tx, previous); err != nil {
			return empty, err
		}
		if _, err = tx.Exec(ctx, "SET CONSTRAINTS workshop_flush_revisions DEFERRED"); err != nil {
			return empty, err
		}
	}
	if c.record != nil {
		if err := c.record(ctx, tx, preview, out.Revision); err != nil {
			return empty, err
		}
	}
	return out, nil
}

func (s *workshopSnapshot) publishWorkshopRequest(ctx context.Context, tx pgx.Tx, r WorkshopRequest, hash string, preview WorkshopPreview, p workshop.Projection) (WorkshopResult, error) {
	var empty WorkshopResult
	var err error
	userID := s.owner
	out := WorkshopResult{RequestID: r.RequestID, References: preview.References}
	for _, op := range preview.Operations {
		out.OperationIDs = append(out.OperationIDs, op.ID)
	}
	if out.Revision, err = s.publish(ctx, tx, p); err != nil {
		return empty, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO workshop_requests(user_id,id,operation_count,body_hash,digest,result)
 VALUES($1,$2,$3,$4,$5,$6)`, userID, r.RequestID, len(out.OperationIDs), hash, r.Digest, out)
	if err != nil {
		return empty, err
	}
	if err := appendWorkshopOperations(ctx, tx, userID, preview.Operations); err != nil {
		return empty, err
	}
	return out, nil
}

// dependentPreview reports a change that leaves a recorded operation without
// its basis, such as a confirmed share whose opening moved or a rotation
// transfer whose approval no longer matches. The history cannot be
// replayed, so the preview lists the proposed operations and a blocking
// issue naming the dependent operation by ID, kind and effective time: the
// user corrects or cancels it together with the change.
func (s *workshopSnapshot) dependentPreview(preview WorkshopPreview, history []workshop.Operation, refs workshopReferences, dep *workshop.DependentOperationError, hash string, usage *workshop.UsageIndex) (WorkshopPreview, workshop.Projection, error) {
	parameters := map[string]any{"operationId": dep.OperationID}
	var target workshop.Target
	var shareAt time.Time
	for _, op := range history {
		if op.ID == dep.OperationID {
			target = op.Target
			parameters = operationParameters(op)
			if op.Kind == "share" {
				shareAt = op.At
				target = cmp.Or(s.projection.Merges[target], target)
			}
			break
		}
	}
	if err := s.explainOpeningConflict(preview, usage, target, shareAt, parameters); err != nil {
		return preview, workshop.Projection{}, err
	}
	parameters["reason"] = dep.Reason
	preview.Issues = append(preview.Issues, WorkshopIssue{Key: "dependent:" + dep.OperationID, Code: "dependentOperation", Target: target,
		Severity: WorkshopBlocking, Scope: WorkshopIssueChange, Parameters: parameters})
	if len(refs) > 0 {
		preview.References = refs
	}
	var err error
	preview.Digest, err = s.digest(hash, preview)
	return preview, workshop.Projection{}, err
}

// operationParameters names a recorded operation in an issue: the preview
// shows its kind and time.
func operationParameters(op workshop.Operation) map[string]any {
	return map[string]any{"operationId": op.ID, "kind": op.Kind, "at": op.At.UTC().Format(time.RFC3339Nano)}
}

// WorkshopIssueNotMounted names a part that a previewed change takes off
// although it is not attached at that time, e.g. a swap dated before the
// part's mounting began. Replay would ignore the removal and keep the
// part's own mounting, so the change does not mean what it says.
const WorkshopIssueNotMounted = "notMounted"

// unmountedRemovals checks the removals of the previewed changes against the
// replayed timeline. Recorded history is not checked: its removals were
// accepted before and must not block unrelated changes.
func unmountedRemovals(p workshop.Projection, ops []workshop.Operation) ([]WorkshopIssue, error) {
	var issues []WorkshopIssue
	for _, op := range ops {
		if op.Kind != "move" {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return nil, invalidWorkshop(WorkshopInvalidData, err)
		}
		for _, m := range e.Moves {
			if m.GearID != "" || m.ParentID != "" {
				continue
			}
			id := m.PartID
			if merged := p.Merges[workshopPart(id)]; merged.ID != "" {
				id = merged.ID
			}
			if p.Timeline.AttachedBefore(id, op.At, op.Order) {
				continue
			}
			issues = append(issues, WorkshopIssue{Key: "notMounted:" + op.ID + ":" + m.PartID, Code: WorkshopIssueNotMounted,
				Target: workshopPart(m.PartID), Severity: WorkshopBlocking, Scope: WorkshopIssueChange,
				Parameters: map[string]any{"changeId": op.ID, "at": op.At.UTC().Format(time.RFC3339Nano)}})
		}
	}
	return issues, nil
}

// catalogIssues checks the mounts of the previewed changes against the live
// catalog, which replay cannot do.
func (s *workshopSnapshot) catalogIssues(p workshop.Projection, ops []workshop.Operation) []WorkshopIssue {
	var issues []WorkshopIssue
	for _, issue := range workshop.CatalogMountIssues(s.catalog.WorkshopCatalog(), s.projection, p, ops) {
		key := "layout:" + issue.ChangeID + ":" + issue.PartID
		if !slices.ContainsFunc(issues, func(i WorkshopIssue) bool { return i.Key == key }) {
			issues = append(issues, assemblyIssue(key, issue, WorkshopIssueChange))
		}
	}
	return issues
}

func assemblyIssue(key string, issue workshop.AssemblyIssue, scope string) WorkshopIssue {
	severity := WorkshopWarning
	if issue.Blocking {
		severity = WorkshopBlocking
	}
	return WorkshopIssue{Key: key, Code: issue.Code, Target: workshopPart(issue.PartID), Severity: severity, Scope: scope,
		Parameters: map[string]any{"parent": issue.Parent, "slot": issue.Slot, "changeId": issue.ChangeID}}
}

// settledLegacySlot reports whether a position the older records left open
// no longer is: the part left the attachment the takeover found it on
// without a position, as when the takeover documents it inside an
// assembly from then on, or a later change moved it. The earlier position
// stays unknown and nothing could settle it; an attachment still open is
// listed for review with its gear (workshop.LegacyPositionsUnresolved).
func settledLegacySlot(p workshop.Projection, issue workshop.AssemblyIssue) bool {
	open := issue.Code == "chooseSlot" || issue.Code == "excludedSlot" && issue.Slot == ""
	if !open || issue.Blocking || p.Legacy == nil {
		return false
	}
	i := slices.IndexFunc(p.Legacy.Baseline, func(c workshop.Change) bool { return c.ID == issue.ChangeID })
	if i < 0 {
		return false
	}
	at := p.Legacy.Baseline[i].At
	for _, d := range p.Timeline.Direct {
		if d.PartID == issue.PartID && directParent(d) == issue.Parent && d.Window().Contains(at) {
			return !d.End.IsZero()
		}
	}
	return false
}

// applyEffectiveOrder gives the planned operations their place among the
// changes of the same instant.
func applyEffectiveOrder(ops []workshop.Operation, p workshop.Projection) {
	index := make(map[string]int, len(ops))
	for i, op := range ops {
		index[op.ID] = i
	}
	for _, effective := range p.Operations {
		if i, ok := index[effective.ID]; ok {
			ops[i].Order = effective.Order
		}
	}
}

// planTakeover fills op, the first of an account, with the older records as
// the start of the workshop history and reports them in preview.
func (s *workshopSnapshot) planTakeover(ctx context.Context, tx pgx.Tx, preview *WorkshopPreview, op *workshop.Operation) error {
	var err error
	if op.Target.ID, err = s.resolve(op.Target.Kind, op.Target.ID); err != nil {
		return err
	}
	if op.Sequence != 1 || op.Target.Kind != "account" || op.Supersedes != "" || op.BeforeID != "" {
		return invalidWorkshop(WorkshopInvalidData, nil)
	}
	var input struct {
		Zone string `json:"zone"`
	}
	if err := workshop.DecodeStrict(op.Data, &input); err != nil {
		return invalidWorkshop(WorkshopInvalidData, err)
	}
	if err := CheckTimeZone(ctx, tx, input.Zone); errors.Is(err, ErrUnknownTimeZone) {
		return invalidWorkshop(WorkshopInvalidData, err)
	} else if err != nil {
		return err
	}
	var fills []string
	registry := s.catalog.WorkshopCatalog()
	for _, item := range s.items {
		if part, ok := registry.Part(item.TypeKey); ok && item.Target.Kind == workshop.PartTarget && part.Behavior == catalog.BehaviorFill {
			fills = append(fills, item.Target.ID)
		}
	}
	report, err := loadWorkshopLegacy(ctx, tx, s.owner, input.Zone, op.At, s.assignments, fills)
	if err != nil {
		return err
	}
	preview.Legacy = &report
	op.Source = "legacy"
	defs := map[workshop.Target]workshop.AssemblyDefinition{}
	var taken []WorkshopItem
	for _, item := range s.items {
		if !workshop.Confirmed(item.Review) {
			continue
		}
		d := workshop.LegacyDefinition(s.catalog, item.Target, item.TypeKey, item.Scope, item.Attributes)
		d.PresetGearTypeKey = item.PresetGearTypeKey
		defs[item.Target] = d
		taken = append(taken, item)
	}
	if err := report.Assemble(registry, defs); err != nil {
		return err
	}
	inventory := make([]workshop.Identity, 0, len(taken))
	for _, item := range taken {
		input := item.metadata
		input.TypeKey, input.Condition = item.TypeKey, "used"
		// Two different serial numbers both stay as recorded.
		_ = input.NormalizeSerial()
		inventory = append(inventory, workshop.Identity{IdentityInput: input, Definition: defs[item.Target]})
	}
	baseline := report.Takeover
	baseline.Inventory = inventory
	op.Data, err = json.Marshal(workshop.Effects{Legacy: &baseline, Zone: input.Zone})
	if err != nil {
		return err
	}
	if _, err := workshop.DecodeEffects(*op); err != nil {
		return invalidWorkshop(WorkshopInvalidData, err)
	}
	return nil
}

// addAssemblyIssues lists the open points of the planned assemblies.
//
// Replay reports each issue at the change that raises it. One the
// account already had keeps its change; the previewed changes, and
// later changes they affect, raise the others.
func (s *workshopSnapshot) addAssemblyIssues(preview *WorkshopPreview, p workshop.Projection) {
	existing := map[workshop.AssemblyIssue]bool{}
	for _, issue := range s.projection.Assembly.Issues {
		existing[issue] = true
	}
	listed := map[workshop.AssemblyIssue]int{}
	for i, issue := range p.Assembly.Issues {
		// An optional position takes whatever is placed there by hand; the
		// note only keeps automatic suggestions away from it.
		if issue.Code == "optionalSlot" || settledLegacySlot(p, issue) || p.RotationSettlesSpeed(issue) {
			continue
		}
		scope := WorkshopIssueChange
		if existing[issue] {
			scope = WorkshopIssueExisting
		}
		key := issue
		key.ChangeID = ""
		// Replay reports an issue again wherever it reappears; list it once.
		if j, ok := listed[key]; ok {
			if scope == WorkshopIssueChange {
				preview.Issues[j].Scope = scope
			}
			continue
		}
		listed[key] = len(preview.Issues)
		preview.Issues = append(preview.Issues, assemblyIssue(fmt.Sprintf("assembly:%s:%d", issue.ChangeID, i), issue, scope))
	}
}

// A conversion is planned separately against the replayed edits. Only the
// server can record a selection or mark a correction as a joint edit.
func (s *workshopSnapshot) prepareHistory(ctx context.Context, tx pgx.Tx, preview *WorkshopPreview, r *WorkshopRequest) ([]workshop.Operation, error) {
	if err := validateWorkshopCostDocuments(ctx, tx, s.owner, s.history, preview.Operations); err != nil {
		return nil, err
	}
	if err := s.prepareCorrections(preview.Operations); err != nil {
		return nil, err
	}
	remaining, err := s.planOpenings(preview, r.Decisions)
	if err != nil {
		return nil, err
	}
	r.Decisions = remaining
	return s.inventoryHistory(preview.Operations), nil
}

func (s *workshopSnapshot) inventoryHistory(ops []workshop.Operation) []workshop.Operation {
	history := make([]workshop.Operation, 0, len(s.history)+len(ops))
	history = append(history, s.history...)
	for _, op := range ops {
		if op.Kind != "conversion" {
			history = append(history, op)
		}
	}
	return history
}

func (preview WorkshopPreview) bikeBlocked() bool {
	return slices.ContainsFunc(preview.Issues, func(i WorkshopIssue) bool { return i.Severity == WorkshopBlocking && strings.HasPrefix(i.Key, "bike:") })
}

func (s *workshopSnapshot) prepareBikeHistory(r *WorkshopRequest, preview *WorkshopPreview, history []workshop.Operation) ([]workshop.Operation, error) {
	if err := s.prepareBikeMoves(r, preview, history); err != nil || preview.bikeBlocked() {
		return history, err
	}
	return s.prepareCrankGroups(r, preview, history)
}

func (s *workshopSnapshot) checkMountingHistory(preview *WorkshopPreview, r WorkshopRequest, p, unconverted workshop.Projection) ([]workshop.Operation, error) {
	preview.Issues = append(preview.Issues, s.bikeHistoryIssues(p, preview.Operations)...)
	if dependent, id := p.CrankDependent(s.projection, preview.Operations); id != "" {
		issue := crankBlocked(dependent, time.Time{})
		issue.Target = workshopPart(id)
		issue.Parameters["operationId"] = dependent.ID
		preview.Issues = append(preview.Issues, issue)
	}
	var entered []workshop.Operation // what the request states itself
	planned := workshop.PlannedEntries{IDs: map[string]bool{}, Asked: r.asked, Recorded: s.projection.Timeline}
	for i, op := range preview.Operations {
		if r.Changes[i].planned {
			planned.IDs[op.ID] = true
		} else {
			entered = append(entered, op)
		}
	}
	if err := p.CheckPlaces(unconverted, preview.Operations, planned); err != nil {
		return nil, s.contradictsHistory(err)
	}
	if err := p.CheckCompletions(s.projection); err != nil {
		return nil, s.contradictsHistory(err)
	}
	if err := p.CheckSplits(s.projection, preview.Operations); err != nil {
		return nil, s.contradictsHistory(err)
	}
	return entered, nil
}

func (s *workshopSnapshot) planRequest(ctx context.Context, tx pgx.Tx, r WorkshopRequest, hash string) (WorkshopPreview, workshop.Projection, error) {
	var p workshop.Projection
	preview := WorkshopPreview{Revision: s.revision, Issues: []WorkshopIssue{}, Impact: []WorkshopImpact{}}
	if r.Revision != s.revision {
		return preview, p, ErrWorkshopStale
	}
	r, corrections, blocked, err := s.planCorrections(r)
	if err != nil {
		return preview, p, err
	}
	preview.Issues = append(preview.Issues, corrections...)
	if blocked {
		preview.Operations = []workshop.Operation{}
		preview.Digest, err = s.digest(hash, preview)
		return preview, p, err
	}

	recorded := s.catalog
	refs := workshopReferences{}
	inputs := map[string]workshop.ConversionInput{}
	bindings := operationBindings{}
	history := s.history
	var sequence int64
	if len(history) > 0 {
		sequence = history[len(history)-1].Sequence
	}
	for i, change := range r.Changes {
		if change.Target.LocalRef != "" && change.Target.ID != "" {
			return preview, p, invalidWorkshop(WorkshopInvalidRequest, nil)
		}
		if change.At.IsZero() || change.At.After(cmp.Or(r.now, time.Now())) || (i > 0 && change.Order <= r.Changes[i-1].Order) {
			return preview, p, invalidWorkshop(WorkshopInvalidTime, nil)
		}
		sequence++
		target := cmp.Or(change.Target.ID, change.Target.LocalRef)
		if change.Kind != "create" && change.Target.LocalRef != "" && refs[target].Kind != change.Target.Kind {
			return preview, p, ErrWorkshopTarget
		}
		var err error
		op := workshop.Operation{ID: uuid.NewSHA1(uuid.MustParse(r.RequestID), []byte(s.owner+":"+strconv.Itoa(i))).String(),
			RequestID: r.RequestID, Sequence: sequence, At: change.At.UTC(), Target: workshop.Target{Kind: change.Target.Kind, ID: target},
			Kind: change.Kind, Version: 1, Data: change.Data, Source: cmp.Or(r.source, "manual"), Supersedes: change.Supersedes, BeforeID: change.BeforeID}
		if change.Ref != "" && (op.Kind != "service" && op.Kind != "cost" || op.Supersedes != "" || !localWorkshopName.MatchString(change.Ref) || bindings[change.Ref] != "") {
			return preview, p, invalidWorkshop(WorkshopInvalidRequest, nil)
		}
		if op.Kind == "takeover" {
			if err := s.planTakeover(ctx, tx, &preview, &op); err != nil {
				return preview, p, err
			}
		} else {
			if s.takeover == nil && preview.Legacy == nil {
				return preview, p, invalidWorkshop(WorkshopInvalidInactive, nil)
			}
			if op.Kind == "merge" {
				if len(r.Changes) != 1 || change.Target.LocalRef != "" || change.Ref != "" {
					return preview, p, invalidWorkshop(WorkshopInvalidData, nil)
				}
				return s.planMerge(ctx, tx, preview, op, hash, r.Decisions)
			}
			if op.Kind == "conversion" {
				input, err := s.conversionInput(op, refs)
				if err != nil {
					return preview, p, err
				}
				inputs[op.ID] = input
				preview.Operations = append(preview.Operations, op)
				continue
			}
			if op.Kind == "create" || op.Kind == "approve" || op.Kind == "edit" {
				if err := s.register(ctx, tx, refs, change.Target, &op); err != nil {
					return preview, p, err
				}
			}
			if op.Target.Kind == "account" && op.Target.ID == "" {
				op.Target.ID = s.owner
			}
			if len(bindings) > 0 {
				if err = bindings.bind(&op); err != nil {
					return preview, p, invalidWorkshop(WorkshopInvalidData, err)
				}
			}
			if change.Ref != "" {
				bindings[change.Ref] = op.ID
			}
			op, err = workshop.RemapOperation(workshop.LeadPart(op), s.changeMapper(refs))
			if err != nil {
				if errors.Is(err, ErrWorkshopTarget) {
					return preview, p, err
				}
				return preview, p, invalidWorkshop(WorkshopInvalidData, err)
			}
		}
		if err := s.checkRequestEffects(op, change.crankCorrection); err != nil {
			return preview, p, err
		}
		preview.Operations = append(preview.Operations, op)
	}
	history, err = s.prepareHistory(ctx, tx, &preview, &r)
	if err != nil {
		return preview, p, err
	}
	history, err = s.prepareBikeHistory(&r, &preview, history)
	if dep, ok := errors.AsType[*workshop.DependentOperationError](err); ok {
		return s.dependentPreview(preview, history, refs, dep, hash, nil)
	}
	if err != nil {
		return preview, p, err
	}
	if preview.bikeBlocked() {
		// Opening totals depend on usage with the proposed mounts. Ask
		// for a balance only after the mounting decisions are resolved.
		preview.Issues = slices.DeleteFunc(preview.Issues, func(i WorkshopIssue) bool { return i.Code == openingReplacement })
		preview.Digest, err = s.digest(hash, preview)
		return preview, p, err
	}
	p, err = s.previewRotations(history, &preview, r.Decisions)
	if dep, ok := errors.AsType[*workshop.DependentOperationError](err); ok {
		return s.dependentPreview(preview, history, refs, dep, hash, nil)
	}
	if err != nil {
		return preview, p, s.contradictsHistory(err)
	}
	old, err := s.usage(s.projection)
	if err != nil {
		return preview, p, err
	}
	unconverted := p
	if len(inputs) > 0 || len(s.seeds) > 0 {
		p, err = s.planConversions(ctx, tx, &preview, inputs, p, old)
		if dep, ok := errors.AsType[*workshop.DependentOperationError](err); ok {
			return s.dependentPreview(preview, slices.Concat(s.history, preview.Operations), refs, dep, hash, nil)
		}
		if err != nil {
			return preview, p, err
		}
	}
	entered, err := s.checkMountingHistory(&preview, r, p, unconverted)
	if err != nil {
		return preview, p, err
	}
	// A dependent entry gets a focused preview, without the impacts and
	// incidental warnings of a change that cannot be applied.
	entries := preview
	s.addAssemblyIssues(&preview, p)
	applyEffectiveOrder(preview.Operations, p)
	preview.Issues = append(preview.Issues, s.catalogIssues(p, preview.Operations)...)
	next, err := resolveGearCatalog(s.base, p.Catalog)
	if err != nil {
		return preview, p, invalidWorkshop(WorkshopInvalidData, err)
	}
	for _, use := range p.FieldsInUse(recorded, next) {
		preview.Issues = append(preview.Issues, WorkshopIssue{Key: workshop.CodeFieldInUse + ":" + use.Field, Code: workshop.CodeFieldInUse,
			Target: use.Target, Severity: WorkshopBlocking, Scope: WorkshopIssueChange, Parameters: map[string]any{"field": use.Field}})
	}
	notMounted, err := unmountedRemovals(p, preview.Operations)
	if err != nil {
		return preview, p, err
	}
	preview.Issues = append(preview.Issues, notMounted...)
	met, err := workshop.MountingEffects(s.projection, p, entered)
	if err != nil {
		return preview, p, invalidWorkshop(WorkshopInvalidData, err)
	}
	changed, err := workshop.ChangedMountings(s.projection, unconverted, preview.Operations)
	if err != nil {
		return preview, p, invalidWorkshop(WorkshopInvalidData, err)
	}
	met = append(met, slices.DeleteFunc(changed, func(m workshop.MountingEffect) bool { return r.asked[m.PartID] })...)
	for _, m := range met {
		preview.Issues = append(preview.Issues, mountingEffectIssue(m))
	}
	issues, err := s.checkAnchors(ctx, tx, p, preview.Operations)
	if err != nil {
		return preview, p, err
	}
	preview.Issues = append(preview.Issues, issues...)
	if err := s.planAssignmentDecisions(&preview, p); err != nil {
		return preview, p, err
	}
	current, err := s.evaluateImpact(&preview, p, old)
	if err != nil {
		return preview, p, err
	}
	if err := preview.openingTotals(current.index); err != nil {
		return preview, p, err
	}
	preview.checkOpeningCoverage(s.projection, p, current.index)
	if err := p.CheckShares(s.projection, preview.Operations, current.index); err != nil {
		if dep, ok := errors.AsType[*workshop.DependentOperationError](err); ok {
			return s.dependentPreview(entries, history, refs, dep, hash, &current.index)
		}
		return preview, p, s.contradictsHistory(err)
	}
	if len(refs) > 0 {
		preview.References = refs
	}
	for i := range preview.Issues {
		if preview.Issues[i].Scope == "" {
			preview.Issues[i].Scope = WorkshopIssueChange
		}
	}
	preview.Digest, err = s.digest(hash, preview)
	return preview, p, err
}

func (s *workshopSnapshot) checkRequestEffects(op workshop.Operation, crankCorrection bool) error {
	switch op.Kind {
	case "move", "status", "catalog", "service", "rotation":
		e, err := workshop.DecodeEffects(op)
		if err != nil || e.LimitsElapsedTime() || !crankCorrection && e.CrankExchange != "" {
			return invalidWorkshop(WorkshopInvalidData, err)
		}
		for _, m := range e.Moves {
			if len(m.Positions) > 0 || !crankCorrection && m.CrankExchange != "" {
				return invalidWorkshop(WorkshopInvalidData, nil)
			}
		}
		if op.Kind == "catalog" {
			s.catalog, err = resolveGearCatalog(s.base, e.Catalog)
			if err != nil {
				return invalidWorkshop(WorkshopInvalidData, err)
			}
		}
	}
	return nil
}
