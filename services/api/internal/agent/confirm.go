package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

const (
	confirmNotifyChannel = "skadia_agent_confirm"
	confirmDBTimeout     = 5 * time.Second
)

// ConfirmKind distinguishes write-tool confirmations from external-read confirmations.
type ConfirmKind string

const (
	ConfirmKindWriteTool    ConfirmKind = "write_tool"
	ConfirmKindExternalRead ConfirmKind = "external_read"
)

type PendingConfirm struct {
	UserID         string
	ActionID       string
	SessionID      string
	ToolCallID     string
	Kind           ConfirmKind
	Tool           string
	Args           json.RawMessage
	Summary        string
	ExpiresAt      time.Time
	Metadata       json.RawMessage
	respCh         chan ConfirmResponse
	ConfirmationID string
	interactive    bool
}

type ConfirmResponse struct {
	Confirmed     bool
	ArgsOverrides json.RawMessage
	Source        string
	Metadata      json.RawMessage
}

type ConfirmationManager struct {
	pool         *pgxpool.Pool
	mu           sync.Mutex
	pending      map[string]*PendingConfirm
	local        map[string]*confirmationRow
	ended        map[[2]string]bool
	ttl          time.Duration
	gcInterval   time.Duration
	pollInterval time.Duration
	started      bool
	closed       bool
	loopCancel   context.CancelFunc
	wg           sync.WaitGroup
	stopCh       chan struct{}
	closeOnce    sync.Once
}

func NewConfirmationManager(ttl time.Duration) *ConfirmationManager {
	return NewConfirmationManagerWithPool(nil, ttl)
}

// NewConfirmationManagerWithPool constructs a ConfirmationManager backed by
// PostgreSQL (agent_confirmations + LISTEN/NOTIFY + 2s poll fallback) when pool
// is non-nil, or an in-memory manager when pool is nil.
func NewConfirmationManagerWithPool(pool *pgxpool.Pool, ttl time.Duration) *ConfirmationManager {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	gcInterval := 30 * time.Second
	if ttl < gcInterval {
		gcInterval = ttl / 2
		if gcInterval <= 0 {
			gcInterval = ttl
		}
	}
	pollInterval := 2 * time.Second
	if ttl < pollInterval {
		pollInterval = max(ttl/2, 20*time.Millisecond)
	}
	return &ConfirmationManager{
		pool:         pool,
		pending:      make(map[string]*PendingConfirm),
		local:        make(map[string]*confirmationRow),
		ended:        make(map[[2]string]bool),
		ttl:          ttl,
		gcInterval:   gcInterval,
		pollInterval: pollInterval,
		stopCh:       make(chan struct{}),
	}
}

// RunGC runs the expiry sweep (and PG LISTEN/NOTIFY + poll fallback loops)
// until ctx is canceled or Close is called. Call this once from application
// lifecycle management (e.g. shutdown.Go) so background goroutines are never
// tied to an individual HTTP request context and always exit cleanly before
// db.Close().
func (m *ConfirmationManager) RunGC(ctx context.Context) {
	if m == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if m.startLoops(ctx) {
		m.wg.Wait()
		return
	}
	select {
	case <-ctx.Done():
		m.Close()
	case <-m.stopCh:
	}
	m.wg.Wait()
}

// Close stops all background loops and waits for them (including UNLISTEN and
// connection release) to finish.
func (m *ConfirmationManager) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		cancel := m.loopCancel
		m.mu.Unlock()
		if m.stopCh != nil {
			close(m.stopCh)
		}
		if cancel != nil {
			cancel()
		}
	})
	m.wg.Wait()
}

func (m *ConfirmationManager) startLoops(parent context.Context) bool {
	if parent == nil {
		parent = context.Background()
	}
	m.mu.Lock()
	if m.closed || m.started {
		m.mu.Unlock()
		return false
	}
	m.started = true
	// Only cancellation comes from the lifecycle owner. A request may
	// have started reconciliation before the service starts RunGC.
	loopCtx, loopCancel := context.WithCancel(dbaccount.System(context.Background(), dbaccount.Jobs))
	stopParent := context.AfterFunc(parent, loopCancel)
	m.loopCancel = loopCancel
	// Call wg.Add while holding m.mu before m.closed can become true so
	// wg.Add never races with Close()'s wg.Wait().
	m.wg.Add(1)
	startListen := m.pool != nil
	if startListen {
		m.wg.Add(1)
	}
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		defer stopParent()
		defer loopCancel()
		m.gcLoop(loopCtx)
	}()

	if startListen {
		go func() {
			defer m.wg.Done()
			m.listenLoop(loopCtx)
		}()
	}
	return true
}

var ErrConfirmationConflict = errors.New("confirmation already pending")

const ConfirmBodyLimit = 8192

type ChatAnswer struct {
	ToolCallID     string `json:"tool_call_id"`
	ConfirmationID string `json:"confirmation_id"`
	Confirmed      bool   `json:"confirmed"`
}

// ChatRegistration belongs exclusively to the registering runtime. An ID from
// the wire can answer a card but cannot recreate its execution handle.
type ChatRegistration struct {
	manager   *ConfirmationManager
	p         *PendingConfirm
	waitUntil time.Time
}

func (r *ChatRegistration) ID() string { return r.p.ConfirmationID }

func (r *ChatRegistration) ExpiresAt() time.Time { return r.p.ExpiresAt }

func (r *ChatRegistration) WaitUntil() time.Time { return r.waitUntil }

func (r *ChatRegistration) Response() <-chan ConfirmResponse { return r.p.respCh }

func CanonicalConfirmationID(id string) string { return database.CanonicalUUID(id) }

func (m *ConfirmationManager) RegisterChat(ctx context.Context, p PendingConfirm) (*ChatRegistration, error) {
	start := time.Now()
	p.interactive = true
	if p.UserID == "" || p.Tool == "" {
		return nil, errors.New("missing confirmation owner or tool")
	}
	if p.Kind == ConfirmKindExternalRead {
		p.Args = json.RawMessage("{}")
		p.ActionID = ""
	}
	if _, err := m.Register(ctx, &p); err != nil {
		return nil, err
	}
	return &ChatRegistration{m, &p, start.Add(min(m.ttl, 5*time.Minute))}, nil
}

func (m *ConfirmationManager) Register(ctx context.Context, p *PendingConfirm) (<-chan ConfirmResponse, error) {
	if p == nil || p.respCh != nil || p.SessionID == "" || strings.TrimSpace(p.ToolCallID) == "" || !utf8.ValidString(p.ToolCallID) || strings.ContainsRune(p.ToolCallID, 0) {
		return nil, errors.New("invalid confirmation")
	}
	p.UserID = CanonicalConfirmationID(p.UserID)
	p.SessionID = CanonicalConfirmationID(p.SessionID)
	if p.Kind == "" {
		p.Kind = ConfirmKindWriteTool
	}
	// A bound write chose its ID and deadline when it was reserved.
	if p.ConfirmationID == "" {
		p.ConfirmationID = uuid.NewString()
	}
	if p.interactive {
		// Use the longer answer and the browser's JSON escaping rules.
		var body bytes.Buffer
		enc := json.NewEncoder(&body)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(ChatAnswer{p.ToolCallID, p.ConfirmationID, false}); err != nil || body.Len()-1 > ConfirmBodyLimit {
			return nil, errors.New("confirmation request too large")
		}
	}
	meta := map[string]json.RawMessage{}
	if len(p.Metadata) > 0 && (json.Unmarshal(p.Metadata, &meta) != nil || meta == nil) {
		return nil, errors.New("invalid confirmation metadata")
	}
	meta["confirmation_id"], _ = json.Marshal(p.ConfirmationID)
	meta["interactive"], _ = json.Marshal(p.interactive)
	p.Metadata, _ = json.Marshal(meta)
	p.respCh = make(chan ConfirmResponse, 1)
	p.Args = bytes.Clone(normalizeConfirmArgsJSON(p.Args))
	ttl := m.ttl
	if p.interactive {
		ttl = min(ttl, 5*time.Minute)
	}
	if m.pool != nil {
		if err := m.insert(ctx, p, ttl); err != nil {
			return nil, err
		}
		// A notification before commit or attachment is harmless. Only committed
		// registrations participate in reconciliation. Re-read after attaching.
		m.mu.Lock()
		m.pending[p.ConfirmationID] = p
		m.mu.Unlock()
		m.syncBatchFromDB(ctx, []*PendingConfirm{p})
	} else {
		if err := m.insertLocal(ctx, p, ttl); err != nil {
			return nil, err
		}
	}
	m.startLoops(context.Background())
	return p.respCh, nil
}

func (m *ConfirmationManager) insertLocal(ctx context.Context, p *PendingConfirm, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	key := confirmKey(p.SessionID, p.ToolCallID)
	if _, ended := m.ended[[2]string{p.UserID, p.SessionID}]; ended && p.interactive {
		return errors.New("session ended")
	}
	if prev := m.local[key]; prev != nil {
		if prev.UserID != p.UserID || (prev.status == "pending" || prev.status == "confirmed" && !prev.consumed) && prev.ExpiresAt.After(now) {
			return ErrConfirmationConflict
		}
		m.deliverLocked(prev.ConfirmationID, ConfirmResponse{Source: "unknown"})
	}
	if p.ExpiresAt.IsZero() || p.ExpiresAt.After(now.Add(ttl)) {
		p.ExpiresAt = now.Add(ttl)
	}
	if !p.ExpiresAt.After(now) {
		return errors.New("confirmation expired")
	}
	m.local[key] = &confirmationRow{PendingConfirm: *p, status: "pending"}
	m.pending[p.ConfirmationID] = p
	return nil
}

func (m *ConfirmationManager) insert(ctx context.Context, p *PendingConfirm, ttl time.Duration) error {
	ctx, cancel := confirmDBContext(ctx)
	defer cancel()
	return pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		if p.interactive {
			if err := database.LockChatSession(ctx, tx, p.SessionID, p.UserID); err != nil {
				return err
			}
		}
		var open bool
		var limit any
		if !p.ExpiresAt.IsZero() {
			limit = p.ExpiresAt
		}
		err := tx.QueryRow(ctx, `
 INSERT INTO agent_confirmations AS c
 (session_id,tool_call_id,user_id,action_id,kind,tool_name,args,summary,metadata,status,expires_at)
 VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,'pending',
 least(clock_timestamp()+$10::bigint*interval '1 microsecond',$11::timestamptz))
 ON CONFLICT(session_id,tool_call_id) DO UPDATE SET
 action_id=excluded.action_id,kind=excluded.kind,tool_name=excluded.tool_name,args=excluded.args,
 summary=excluded.summary,metadata=excluded.metadata,status='pending',source=NULL,
 created_at=clock_timestamp(),resolved_at=NULL,consumed_at=NULL,
 expires_at=least(clock_timestamp()+$10::bigint*interval '1 microsecond',$11::timestamptz)
 WHERE c.user_id=excluded.user_id AND
 ((c.status<>'pending' AND (c.status<>'confirmed' OR c.consumed_at IS NOT NULL)) OR c.expires_at<=clock_timestamp())
 RETURNING expires_at, expires_at>clock_timestamp()`, p.SessionID, p.ToolCallID, p.UserID, p.ActionID, string(p.Kind), p.Tool, p.Args, p.Summary, p.Metadata, ttl.Microseconds(), limit).Scan(&p.ExpiresAt, &open)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConfirmationConflict
		}
		if err == nil && !open {
			return errors.New("confirmation expired")
		}
		return err
	})
}

type confirmationRow struct {
	PendingConfirm
	status, source string
	consumed       bool
	resolvedAt     *time.Time
	expired        bool
	// checkedAt is when a transition compared the deadline, on the clock that
	// set it.
	checkedAt time.Time
}

func (c *confirmationRow) matches(p *PendingConfirm) bool {
	return c != nil && c.ConfirmationID != "" && c.ConfirmationID == p.ConfirmationID &&
		c.UserID == p.UserID && c.SessionID == p.SessionID && c.ToolCallID == p.ToolCallID && c.interactive == p.interactive &&
		c.Kind == p.Kind && c.Tool == p.Tool && c.ActionID == p.ActionID && c.ExpiresAt.Equal(p.ExpiresAt) &&
		(c.Kind != ConfirmKindExternalRead || c.Summary == p.Summary)
}

func (c *confirmationRow) response() ConfirmResponse {
	return ConfirmResponse{Confirmed: c.status == "confirmed", Source: c.source, Metadata: bytes.Clone(c.Metadata)}
}

const confirmationColumns = `user_id::text,session_id::text,tool_call_id,coalesce(action_id,''),kind,tool_name,
 args,summary,metadata,expires_at,status,coalesce(source,''),consumed_at IS NOT NULL,resolved_at,
 coalesce(metadata->>'confirmation_id',''),coalesce(metadata->>'interactive','')='true',expires_at<=clock_timestamp()`

func scanConfirmation(row pgx.Row) (*confirmationRow, error) {
	var c confirmationRow
	err := row.Scan(&c.UserID, &c.SessionID, &c.ToolCallID, &c.ActionID, &c.Kind, &c.Tool, &c.Args, &c.Summary, &c.Metadata, &c.ExpiresAt, &c.status, &c.source, &c.consumed, &c.resolvedAt, &c.ConfirmationID, &c.interactive, &c.expired)
	return &c, err
}

type transition string

const (
	decide             transition = "decide"
	consume            transition = "consume"
	cancelRegistration transition = "cancel"
	checkPending       transition = "pending"
	expireRegistration transition = "expire"
)

// apply runs under the row lock or the local manager mutex. now is sampled
// after lock acquisition, including after any wait for a session deletion.
func (c *confirmationRow) apply(op transition, resp ConfirmResponse, now time.Time) bool {
	if c.consumed {
		return false
	}
	switch op {
	case checkPending:
		return c.status == "pending" && c.ExpiresAt.After(now)
	case decide:
		if c.status != "pending" || !c.ExpiresAt.After(now) {
			return false
		}
		c.status = "declined"
		if resp.Confirmed {
			c.status = "confirmed"
		}
		c.source = resp.Source
		if c.source == "" {
			c.source = ConfirmSourceUser
		}
		c.resolvedAt = &now
	case consume:
		if c.status != "confirmed" || !c.ExpiresAt.After(now) {
			return false
		}
		c.consumed = true
	case cancelRegistration:
		if !c.cancel(now) {
			return false
		}
	case expireRegistration:
		if c.status != "pending" || c.ExpiresAt.After(now) {
			return false
		}
		c.status, c.source, c.resolvedAt = "timeout", ConfirmSourceTimeout, &now
	default:
		return false
	}
	if c.status != "confirmed" || c.consumed {
		c.Args = json.RawMessage("{}")
	}
	return true
}

func (c *confirmationRow) cancel(now time.Time) bool {
	switch c.status {
	case "confirmed":
		var meta map[string]json.RawMessage
		if json.Unmarshal(c.Metadata, &meta) != nil || meta == nil {
			return false
		}
		meta["confirmed"] = json.RawMessage("true")
		c.Metadata, _ = json.Marshal(meta)
	case "pending":
		c.source = ConfirmSourceCancelled
		c.resolvedAt = &now
	default:
		return false
	}
	c.status = "cancelled"
	return true
}

type target struct {
	user, session, call, id string
	interactive             bool
	owner                   *PendingConfirm
}

func targetFor(p *PendingConfirm) target {
	return target{p.UserID, p.SessionID, p.ToolCallID, p.ConfirmationID, p.interactive, p}
}

func (t target) matches(c *confirmationRow) bool {
	return c != nil && c.interactive == t.interactive && c.ConfirmationID != "" &&
		(t.id == c.ConfirmationID || !t.interactive && t.id == "") &&
		(t.user == c.UserID || !t.interactive && t.user == "") && (t.owner == nil || c.matches(t.owner))
}

func (m *ConfirmationManager) change(ctx context.Context, t target, op transition, resp ConfirmResponse) (*confirmationRow, bool) {
	if m == nil || ctx.Err() != nil {
		return nil, false
	}
	t.user = CanonicalConfirmationID(t.user)
	t.session = CanonicalConfirmationID(t.session)
	// Keep the matched state even if the transition loses. A terminal
	// decision may be replaced as soon as the lock is released.
	var before *confirmationRow
	apply := func(c *confirmationRow, now time.Time) bool {
		if !t.matches(c) || ctx.Err() != nil {
			return false
		}
		snapshot := *c
		snapshot.checkedAt = now
		before = &snapshot
		return c.apply(op, resp, now)
	}
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		// The owner can still revoke its own registration while deletion
		// is in flight. If deletion rolls back, the revocation must survive.
		if _, ended := m.ended[[2]string{t.user, t.session}]; ended && t.interactive && op != cancelRegistration {
			return nil, false
		}
		c := m.local[confirmKey(t.session, t.call)]
		if !apply(c, time.Now()) {
			return before, false
		}
		if op != consume && op != checkPending {
			m.deliverLocked(c.ConfirmationID, c.response())
		}
		return before, true
	}
	changed := m.changeDB(ctx, t, op, apply)
	return before, changed
}

func (m *ConfirmationManager) changeDB(ctx context.Context, t target, op transition, apply func(*confirmationRow, time.Time) bool) bool {
	ctx, stop := confirmDBContext(ctx)
	defer stop()
	var current *confirmationRow
	var expectedArgs json.RawMessage
	if op == consume && t.owner != nil {
		expectedArgs = t.owner.Args
	}
	err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		c, err := t.lock(ctx, tx, expectedArgs)
		if err != nil {
			return err
		}
		now, err := database.Clock(ctx, tx)
		if err != nil {
			return err
		}
		if !apply(c, now) {
			return pgx.ErrNoRows
		}
		if op == checkPending {
			return nil
		}
		current = c
		return t.save(ctx, tx, c, op, now)
	})
	if err != nil {
		return false
	}
	if op != consume && op != checkPending {
		m.deliver(current)
	}
	return true
}

// lock reads the row of the slot and keeps it, and the session of a chat card,
// until tx ends. The caller samples the time afterwards.
func (t target) lock(ctx context.Context, tx pgx.Tx, args json.RawMessage) (*confirmationRow, error) {
	if t.interactive {
		if err := database.LockChatSession(ctx, tx, t.session, t.user); err != nil {
			return nil, err
		}
	}
	return scanConfirmation(tx.QueryRow(ctx, "SELECT "+confirmationColumns+`
        FROM agent_confirmations
        WHERE session_id = $1 AND tool_call_id = $2 AND ($3::jsonb IS NULL OR args = $3)
        FOR UPDATE`, t.session, t.call, args))
}

func (t target) save(ctx context.Context, tx pgx.Tx, c *confirmationRow, op transition, now time.Time) error {
	tag, err := tx.Exec(ctx, `
        UPDATE agent_confirmations
        SET status = $3, source = $4, resolved_at = $5, args = $6, metadata = $7,
            consumed_at = CASE WHEN $8 THEN $9::timestamptz END
        WHERE session_id = $1 AND tool_call_id = $2 AND user_id = $10
          AND metadata->>'confirmation_id' = $11
          AND ($12 OR expires_at > clock_timestamp())`, t.session, t.call, c.status, c.source, c.resolvedAt, c.Args, c.Metadata, c.consumed, now, c.UserID, c.ConfirmationID, op == cancelRegistration || op == expireRegistration)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	if payload := t.session + "|" + t.call; op != consume && len(payload) <= 7000 {
		_, err = tx.Exec(ctx, "SELECT pg_notify('skadia_agent_confirm',$1)", payload)
	}
	return err
}

func (m *ConfirmationManager) ResolveChat(ctx context.Context, user, session string, a ChatAnswer) bool {
	_, ok := m.change(ctx, target{user, session, a.ToolCallID, a.ConfirmationID, true, nil}, decide, ConfirmResponse{Confirmed: a.Confirmed, Source: ConfirmSourceUser})
	return ok
}

func (r *ChatRegistration) AutoConfirm(ctx context.Context, source string) bool {
	if r.p.Kind != ConfirmKindWriteTool || !IsAutoConfirmSource(source) {
		return false
	}
	_, ok := r.manager.change(ctx, targetFor(r.p), decide, ConfirmResponse{Confirmed: true, Source: source})
	return ok
}

func (r *ChatRegistration) Pending(ctx context.Context) bool {
	_, ok := r.manager.change(ctx, targetFor(r.p), checkPending, ConfirmResponse{})
	return ok
}

// Cancel reports the decision before revocation. If revocation lost, only a
// proven decline or timeout can still be used to finish the write audit.
func (r *ChatRegistration) Cancel(ctx context.Context) (ConfirmResponse, bool) {
	defer r.Detach()
	c, ok := r.manager.change(ctx, targetFor(r.p), cancelRegistration, ConfirmResponse{})
	if ok {
		return c.response(), true
	}
	if r.p.Kind == ConfirmKindWriteTool {
		if c != nil && !c.consumed && (c.status == "declined" || c.status == "timeout") {
			return c.response(), false
		}
		// The waiter may already hold proof, for example after local expiry.
		answer := r.receivedResponse()
		if !answer.Confirmed && (answer.Source == ConfirmSourceUser || answer.Source == ConfirmSourceTimeout) {
			return answer, false
		}
	}
	return ConfirmResponse{}, false
}

func (r *ChatRegistration) Detach() {
	m := r.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.pending, r.ID())
}

func (r *ChatRegistration) Consume(ctx context.Context) (ConfirmResponse, json.RawMessage, bool) {
	c, ok := r.manager.change(ctx, targetFor(r.p), consume, ConfirmResponse{})
	if !ok {
		return ConfirmResponse{}, nil, false
	}
	return c.response(), bytes.Clone(c.Args), true
}

func (m *ConfirmationManager) deliverLocked(id string, resp ConfirmResponse) {
	if p := m.pending[id]; p != nil {
		delete(m.pending, id)
		p.respCh <- resp
	}
}

func (m *ConfirmationManager) deliver(c *confirmationRow) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.pending[c.ConfirmationID]; p != nil && c.matches(p) {
		m.deliverLocked(p.ConfirmationID, c.response())
	}
}

// DeleteSession serializes local transitions with the session's deletion.
func (m *ConfirmationManager) DeleteSession(user, session string, remove func() error) error {
	if m == nil || m.pool != nil {
		return remove()
	}
	user, session = CanonicalConfirmationID(user), CanonicalConfirmationID(session)
	key := [2]string{user, session}
	// With no session table, the manager must remember deleted IDs for its
	// lifetime. Reserve only this session while the deletion is in flight.
	m.mu.Lock()
	if done, exists := m.ended[key]; exists {
		m.mu.Unlock()
		if done {
			return nil
		}
		return errors.New("session deletion in progress")
	}
	m.ended[key] = false
	m.mu.Unlock()
	err := remove()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		delete(m.ended, key)
		return err
	}
	m.ended[key] = true
	for key, c := range m.local {
		if c.UserID == user && c.SessionID == session {
			m.deliverLocked(c.ConfirmationID, ConfirmResponse{Source: "unknown"})
			delete(m.local, key)
		}
	}
	return nil
}

// These entry points serve preparations without a chat card. They cannot
// attach to, answer, cancel or consume an interactive registration.
func (m *ConfirmationManager) Resolve(ctx context.Context, session, call string, resp ConfirmResponse) bool {
	return m.ResolveForUser(ctx, "", session, call, resp)
}

func (m *ConfirmationManager) ResolveForUser(ctx context.Context, user, session, call string, resp ConfirmResponse) bool {
	_, ok := m.change(ctx, target{user: user, session: session, call: call}, decide, resp)
	return ok
}

func (m *ConfirmationManager) MarkConsumed(ctx context.Context, session, call string) bool {
	_, ok := m.change(ctx, target{session: session, call: call}, consume, ConfirmResponse{})
	return ok
}

func (m *ConfirmationManager) lookupAction(ctx context.Context, id string) (*confirmationRow, error) {
	if m == nil || id == "" {
		return nil, nil
	}
	if m.pool != nil {
		ctx, cancel := confirmDBContext(ctx)
		defer cancel()
		c, err := scanConfirmation(m.pool.QueryRow(ctx, "SELECT "+confirmationColumns+" FROM agent_confirmations WHERE action_id=$1", id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if c.ConfirmationID == "" || c.consumed || c.expired {
			return nil, nil
		}
		return c, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.local {
		if c.ActionID == id && !c.consumed && c.ExpiresAt.After(time.Now()) {
			v := *c
			return &v, nil
		}
	}
	return nil, nil
}

func (m *ConfirmationManager) action(ctx context.Context, id string) *confirmationRow {
	c, _ := m.lookupAction(ctx, id)
	return c
}

// ActionRegistration distinguishes a failed lookup from an absent or expired
// registration. A decision awaiting consumption still has a live registration.
func (m *ConfirmationManager) ActionRegistration(ctx context.Context, id string) (*PendingConfirm, error) {
	c, err := m.lookupAction(ctx, id)
	if err != nil || c == nil {
		return nil, err
	}
	return c.registration(), nil
}

func (c *confirmationRow) registration() *PendingConfirm {
	c.respCh = nil
	c.Args = bytes.Clone(c.Args)
	c.Metadata = bytes.Clone(c.Metadata)
	return &c.PendingConfirm
}

func (m *ConfirmationManager) PendingAction(ctx context.Context, id string) (*PendingConfirm, error) {
	c, err := m.lookupAction(ctx, id)
	if c == nil || c.status != "pending" {
		return nil, err
	}
	return c.registration(), nil
}

func (p *PendingConfirm) Interactive() bool { return p.interactive }

func (m *ConfirmationManager) PendingActionResponse(ctx context.Context, id string) (<-chan ConfirmResponse, error) {
	p, err := m.PendingAction(ctx, id)
	if p == nil || p.interactive {
		return nil, err
	}
	m.mu.Lock()
	if existing := m.pending[p.ConfirmationID]; existing != nil {
		m.mu.Unlock()
		return existing.respCh, nil
	}
	if m.pool == nil {
		m.mu.Unlock()
		return nil, err
	}
	p.respCh = make(chan ConfirmResponse, 1)
	m.pending[p.ConfirmationID] = p
	m.mu.Unlock()
	m.startLoops(context.Background())
	m.syncBatchFromDB(ctx, []*PendingConfirm{p})
	return p.respCh, nil
}

func (m *ConfirmationManager) CancelAction(ctx context.Context, id string) bool {
	ctx, cancel := confirmDBContext(context.WithoutCancel(ctx))
	defer cancel()
	c := m.action(ctx, id)
	if c == nil || c.interactive {
		return false
	}
	_, ok := m.change(ctx, targetFor(&c.PendingConfirm), cancelRegistration, ConfirmResponse{})
	return ok
}

func (m *ConfirmationManager) ResolvedAction(ctx context.Context, id string) (ConfirmResponse, bool) {
	c := m.action(ctx, id)
	if c == nil || c.status == "pending" {
		return ConfirmResponse{}, false
	}
	return c.response(), true
}

func (m *ConfirmationManager) ConfirmedAction(ctx context.Context, id string) (ConfirmResponse, bool) {
	resp, _, err := m.PeekConfirmedAction(ctx, id)
	return resp, err == nil && resp.Confirmed
}

func (m *ConfirmationManager) PeekConfirmedAction(ctx context.Context, id string) (ConfirmResponse, json.RawMessage, error) {
	c, err := m.lookupAction(ctx, id)
	if c == nil || c.interactive || c.status != "confirmed" {
		return ConfirmResponse{}, nil, err
	}
	return c.response(), bytes.Clone(c.Args), nil
}

func (m *ConfirmationManager) ConsumeConfirmedAction(ctx context.Context, id string) (ConfirmResponse, json.RawMessage, error) {
	c, err := m.lookupAction(ctx, id)
	if c == nil || c.interactive {
		return ConfirmResponse{}, nil, err
	}
	prev, ok := m.change(ctx, targetFor(&c.PendingConfirm), consume, ConfirmResponse{})
	if !ok {
		return ConfirmResponse{}, nil, err
	}
	return prev.response(), bytes.Clone(prev.Args), nil
}

func (m *ConfirmationManager) gcLoop(ctx context.Context) {
	gcTicker := time.NewTicker(m.gcInterval)
	defer gcTicker.Stop()

	var pollCh <-chan time.Time
	var pollTicker *time.Ticker
	if m.pool != nil {
		pollTicker = time.NewTicker(m.pollInterval)
		defer pollTicker.Stop()
		pollCh = pollTicker.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case now := <-gcTicker.C:
			m.resolveExpired(ctx, now)
			m.sweepRouteReferences(ctx)
			m.sweepOperations(ctx)
		case <-pollCh:
			if m.hasPendingLocal() {
				m.syncPendingFromDB(ctx)
			}
		}
	}
}

func (m *ConfirmationManager) listenLoop(ctx context.Context) {
	backoff := 250 * time.Millisecond
	const maxBackoff = 5 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := m.pool.Acquire(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("agent confirmation LISTEN acquire failed", "error", err)
			if !sleepContext(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		if _, err := conn.Exec(ctx, "LISTEN "+confirmNotifyChannel); err != nil {
			_ = conn.Conn().Close(context.WithoutCancel(ctx))
			conn.Release()
			if ctx.Err() != nil {
				return
			}
			slog.Warn("agent confirmation LISTEN failed", "error", err)
			if !sleepContext(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		// Reset backoff on healthy subscribe and catch up any missed updates.
		backoff = 250 * time.Millisecond
		m.syncPendingFromDB(ctx)

		for {
			notif, err := conn.Conn().WaitForNotification(ctx)
			if err != nil {
				if ctx.Err() != nil {
					unlistenCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
					_, unlistenErr := conn.Exec(unlistenCtx, "UNLISTEN "+confirmNotifyChannel)
					cancel()
					if unlistenErr != nil {
						_ = conn.Conn().Close(context.WithoutCancel(ctx))
					}
					conn.Release()
					return
				}
				// Never recycle a broken or still-listening connection back into pgxpool.
				_ = conn.Conn().Close(context.WithoutCancel(ctx))
				conn.Release()
				slog.Warn("agent confirmation WaitForNotification failed; reconnecting", "error", err)
				break
			}
			sessionID, toolCallID, ok := strings.Cut(notif.Payload, "|")
			if ok && m.hasLocalWaiter(sessionID, toolCallID) {
				m.syncOneFromDB(ctx, sessionID, toolCallID)
			}
		}

		if !sleepContext(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (m *ConfirmationManager) hasPendingLocal() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pending) > 0
}

func (m *ConfirmationManager) hasLocalWaiter(sessionID, toolCallID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.pending {
		if p.SessionID == sessionID && p.ToolCallID == toolCallID {
			return true
		}
	}
	return false
}

func (m *ConfirmationManager) syncPendingFromDB(ctx context.Context) {
	m.syncBatchFromDB(ctx, m.waiters("", ""))
}

func (m *ConfirmationManager) waiters(session, call string) []*PendingConfirm {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ps []*PendingConfirm
	for _, p := range m.pending {
		if session == "" || p.SessionID == session && p.ToolCallID == call {
			ps = append(ps, p)
		}
	}
	return ps
}

func (m *ConfirmationManager) syncOneFromDB(ctx context.Context, session, call string) {
	m.syncBatchFromDB(ctx, m.waiters(session, call))
}

// Reconcile exactly the registrations captured before the query. A stale
// snapshot cannot remove a new waiter, even if the slot is reused twice.
func (m *ConfirmationManager) syncBatchFromDB(ctx context.Context, ps []*PendingConfirm) {
	if m.pool == nil || len(ps) == 0 {
		return
	}
	ctx, cancel := confirmDBContext(ctx)
	defer cancel()
	sessions, calls := make([]string, len(ps)), make([]string, len(ps))
	for i, p := range ps {
		sessions[i], calls[i] = p.SessionID, p.ToolCallID
	}
	rows, err := m.pool.Query(ctx, `
 SELECT req.n,coalesce(c.user_id::text,''),coalesce(c.action_id,''),coalesce(c.kind,''),coalesce(c.tool_name,''),
 coalesce(c.metadata->>'confirmation_id',''),coalesce(c.metadata->>'interactive','')='true',
 coalesce(c.summary,''),coalesce(c.expires_at,'epoch'),coalesce(c.status,''),coalesce(c.source,''),c.metadata
 FROM unnest($1::uuid[],$2::text[]) WITH ORDINALITY AS req(sid,call_id,n)
 LEFT JOIN agent_confirmations c ON c.session_id=req.sid AND c.tool_call_id=req.call_id`, sessions, calls)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var i int
		var c confirmationRow
		if err := rows.Scan(&i, &c.UserID, &c.ActionID, &c.Kind, &c.Tool, &c.ConfirmationID, &c.interactive, &c.Summary, &c.ExpiresAt, &c.status, &c.source, &c.Metadata); err != nil {
			return
		}
		p := ps[i-1]
		c.SessionID, c.ToolCallID = p.SessionID, p.ToolCallID
		resp := c.response()
		switch {
		case !c.matches(p):
			resp = ConfirmResponse{Source: "unknown"}
		case c.status == "pending":
			continue
		case c.status == "cancelled":
			resp.Source = ConfirmSourceCancelled
		}
		m.mu.Lock()
		m.deliverLocked(p.ConfirmationID, resp)
		m.mu.Unlock()
	}
}

// FinalCheck settles a registration once its waiting time is over. The stored
// deadline can be a little later than that: it starts when the registration is
// stored, and on the clock of the database. A card that is still open is
// checked again at that deadline if ctx allows the wait. WaitUntil moves along,
// so that a yes given until then can still be carried out.
func (r *ChatRegistration) FinalCheck(ctx context.Context) ConfirmResponse {
	defer r.Detach()
	for {
		c, expired := r.manager.change(ctx, targetFor(r.p), expireRegistration, ConfirmResponse{})
		if expired {
			return r.receivedResponse()
		}
		var left time.Duration
		if c != nil {
			left = c.ExpiresAt.Sub(c.checkedAt)
		}
		if until := time.Now().Add(left); left > 0 && until.After(r.waitUntil) {
			r.waitUntil = until
		}
		if end, ok := ctx.Deadline(); left <= 0 || c.status != "pending" || !ok || time.Until(end) <= left {
			r.manager.syncBatchFromDB(ctx, []*PendingConfirm{r.p})
			return r.receivedResponse()
		}
		select {
		case answer := <-r.Response():
			return answer
		case <-time.After(left):
		case <-ctx.Done():
			return r.receivedResponse()
		}
	}
}

func (r *ChatRegistration) receivedResponse() ConfirmResponse {
	select {
	case answer := <-r.Response():
		return answer
	default:
		return ConfirmResponse{Source: "unknown"}
	}
}

func (m *ConfirmationManager) resolveExpired(ctx context.Context, now time.Time) {
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		for key, c := range m.local {
			if !c.ExpiresAt.After(now) {
				// Keep only the proof of an unconsumed yes long enough for a
				// concurrent admission timeout to cancel it and finish the audit.
				if c.interactive && c.status == "confirmed" && !c.consumed && now.Before(c.ExpiresAt.Add(confirmDBTimeout)) {
					c.Args = json.RawMessage("{}")
					continue
				}
				if c.status == "pending" {
					m.deliverLocked(c.ConfirmationID, ConfirmResponse{Source: ConfirmSourceTimeout, Metadata: c.Metadata})
				}
				delete(m.local, key)
			}
		}
		return
	}
	// Step 1: Dedicated expiry transition (never routed through Resolve, which
	// requires expires_at > now()). Notifies all replicas and scrubs args.
	expCtx, expCancel := confirmDBContext(ctx)
	rows, err := m.pool.Query(expCtx, `
		WITH expired AS (
			UPDATE agent_confirmations
			SET status = 'timeout',
				source = 'timeout',
				resolved_at = now(),
				args = '{}'::jsonb
			WHERE status = 'pending'
			  AND expires_at <= now()
			RETURNING session_id::text, tool_call_id
		)
		SELECT session_id, tool_call_id,
			   CASE WHEN octet_length(session_id || '|' || tool_call_id) <= 7000
					THEN pg_notify('skadia_agent_confirm', session_id || '|' || tool_call_id) END
		FROM expired
	`)
	if err == nil {
		for rows.Next() {
			var sid, tcid string
			var notifyRes any
			_ = rows.Scan(&sid, &tcid, &notifyRes)
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			slog.Warn("agent confirmation expiry sweep rows error", "error", rowsErr)
		}
		rows.Close()
	}
	expCancel()

	m.syncPendingFromDB(ctx)
	// Step 3: Prune terminal/stale rows older than 1 hour with its own timeout.
	pruneCtx, pruneCancel := confirmDBContext(ctx)
	_, _ = m.pool.Exec(pruneCtx, `DELETE FROM agent_confirmations WHERE expires_at < now() - interval '1 hour'`)
	pruneCancel()
}

// sweepRouteReferences removes the expired references to places and previews.
func (m *ConfirmationManager) sweepRouteReferences(ctx context.Context) {
	if m.pool == nil {
		return
	}
	ctx, cancel := confirmDBContext(ctx)
	defer cancel()
	if err := database.SweepRouteReferences(ctx, m.pool); err != nil && !errors.Is(err, context.Canceled) {
		slog.Warn("route reference cleanup failed", "error", err)
	}
}

func confirmDBContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, confirmDBTimeout)
}

func normalizeConfirmArgsJSON(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte("{}")
	}
	return trimmed
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func confirmKey(sessionID, toolCallID string) string {
	return sessionID + ":" + toolCallID
}

// PreparedWrite returns the exact arguments the owner checked before asking.
// The locked consume still has to succeed before the write may start.
func (r *ChatRegistration) PreparedWrite(ctx context.Context, user, session, call, tool, action string) (ConfirmResponse, json.RawMessage, bool) {
	p := r.p
	if p.Kind != ConfirmKindWriteTool || p.UserID != user || p.SessionID != session || p.ToolCallID != call || p.Tool != tool || p.ActionID != action {
		return ConfirmResponse{}, nil, false
	}
	c := r.manager.action(ctx, action)
	if !c.matches(p) || c.status != "confirmed" {
		return ConfirmResponse{}, nil, false
	}
	return c.response(), bytes.Clone(p.Args), true
}

func (m *ConfirmationManager) sweepOperations(ctx context.Context) {
	if m.pool == nil {
		return
	}
	ctx, cancel := confirmDBContext(dbaccount.System(ctx, dbaccount.Cleanup))
	defer cancel()
	if _, err := m.pool.Exec(ctx, `UPDATE agent_operations SET preview_hash=NULL
 WHERE audit_id IN (SELECT audit_id FROM agent_operations
 WHERE has_request AND expires_at <= statement_timestamp() FOR UPDATE SKIP LOCKED)`); err != nil && !errors.Is(err, context.Canceled) {
		slog.Warn("operation cleanup failed", "error", err)
	}
}
