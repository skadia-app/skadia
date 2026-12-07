package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
	UserID     string
	ActionID   string
	SessionID  string
	ToolCallID string
	Kind       ConfirmKind
	Tool       string
	Args       json.RawMessage
	Summary    string
	ExpiresAt  time.Time
	Metadata   json.RawMessage
	respCh     chan ConfirmResponse
	resolved   atomic.Bool
	persisted  atomic.Bool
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
	actions      map[string]*PendingConfirm
	resolved     map[string]resolvedConfirm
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

type resolvedConfirm struct {
	resp      ConfirmResponse
	args      json.RawMessage
	expiresAt time.Time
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
		pollInterval = ttl / 2
		if pollInterval < 20*time.Millisecond {
			pollInterval = 20 * time.Millisecond
		}
	}
	return &ConfirmationManager{
		pool:         pool,
		pending:      make(map[string]*PendingConfirm),
		actions:      make(map[string]*PendingConfirm),
		resolved:     make(map[string]resolvedConfirm),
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
	loopCtx, loopCancel := context.WithCancel(parent)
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

func (m *ConfirmationManager) Register(ctx context.Context, p *PendingConfirm) (<-chan ConfirmResponse, error) {
	if p == nil {
		return nil, fmt.Errorf("pending confirmation is nil")
	}
	if p.SessionID == "" || p.ToolCallID == "" {
		return nil, fmt.Errorf("pending confirmation requires session_id and tool_call_id")
	}
	if p.Kind == "" {
		p.Kind = ConfirmKindWriteTool
	}
	key := confirmKey(p.SessionID, p.ToolCallID)
	if p.ExpiresAt.IsZero() {
		p.ExpiresAt = time.Now().Add(m.ttl)
	}
	if p.respCh == nil {
		p.respCh = make(chan ConfirmResponse, 1)
	}

	// Register locally BEFORE inserting into Postgres so an immediate
	// cross-replica NOTIFY cannot race ahead of local waiter registration.
	m.mu.Lock()
	if _, exists := m.pending[key]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("confirmation already pending")
	}
	m.pending[key] = p
	if p.ActionID != "" {
		m.actions[p.ActionID] = p
	}
	m.mu.Unlock()

	if m.pool != nil {
		dbCtx, cancel := confirmDBContext(ctx)
		defer cancel()
		var actionIDArg any
		if p.ActionID != "" {
			actionIDArg = p.ActionID
		}
		var metaArg any
		if trimmed := bytes.TrimSpace(p.Metadata); len(trimmed) > 0 {
			metaArg = trimmed
		}
		argsJSON := normalizeConfirmArgsJSON(p.Args)
		tag, err := m.pool.Exec(dbCtx, `
			INSERT INTO agent_confirmations
				(session_id, tool_call_id, user_id, action_id, kind, tool_name, args, summary, metadata, status, expires_at)
			VALUES ($1::uuid, $2, $3::uuid, $4, $5, $6, $7::jsonb, $8, $9::jsonb, 'pending', $10)
			ON CONFLICT (session_id, tool_call_id) DO UPDATE
			SET user_id     = EXCLUDED.user_id,
			    action_id   = EXCLUDED.action_id,
			    kind        = EXCLUDED.kind,
			    tool_name   = EXCLUDED.tool_name,
			    args        = EXCLUDED.args,
			    summary     = EXCLUDED.summary,
			    metadata    = EXCLUDED.metadata,
			    status      = 'pending',
			    source      = NULL,
			    created_at  = now(),
			    resolved_at = NULL,
			    consumed_at = NULL,
			    expires_at  = EXCLUDED.expires_at
			WHERE (agent_confirmations.status <> 'pending'
			       AND (agent_confirmations.status <> 'confirmed' OR agent_confirmations.consumed_at IS NOT NULL))
			   OR agent_confirmations.expires_at <= now()
		`, p.SessionID, p.ToolCallID, p.UserID, actionIDArg, string(p.Kind), p.Tool, argsJSON, p.Summary, metaArg, p.ExpiresAt.UTC())
		if err != nil || tag.RowsAffected() == 0 {
			m.mu.Lock()
			if m.pending[key] == p {
				delete(m.pending, key)
			}
			if p.ActionID != "" && m.actions[p.ActionID] == p {
				delete(m.actions, p.ActionID)
			}
			m.mu.Unlock()
			if err != nil {
				return nil, fmt.Errorf("register confirmation: %w", err)
			}
			return nil, fmt.Errorf("confirmation already pending")
		}
		p.persisted.Store(true)
		// Re-check once after INSERT commits in case a fast cross-replica
		// resolve arrived before persisted was marked true.
		m.syncOneFromDB(ctx, p.SessionID, p.ToolCallID)
	} else {
		p.persisted.Store(true)
	}

	// Never bind singleton background loops to a per-request ctx: if RunGC has
	// not been started by application lifecycle, fall back to manager-scoped
	// loops stoppable via Close().
	m.startLoops(context.Background())
	return p.respCh, nil
}

// Resolve resolves a pending confirmation without a user_id filter.
// Prefer ResolveForUser in user-facing HTTP handlers.
func (m *ConfirmationManager) Resolve(sessionID, toolCallID string, resp ConfirmResponse) bool {
	return m.ResolveForUser(context.Background(), "", sessionID, toolCallID, resp)
}

// ResolveForUser resolves a pending confirmation belonging to userID (when
// userID is non-empty), transitions its state atomically in PostgreSQL when
// pool-backed, scrubs args on non-confirmed terminal states, and notifies
// waiting replicas via pg_notify.
func (m *ConfirmationManager) ResolveForUser(ctx context.Context, userID, sessionID, toolCallID string, resp ConfirmResponse) bool {
	if m == nil || sessionID == "" || toolCallID == "" {
		return false
	}
	if m.pool == nil {
		return m.resolveInMemory(userID, sessionID, toolCallID, resp)
	}

	status := "declined"
	if resp.Confirmed {
		status = "confirmed"
	}
	source := resp.Source
	if source == "" {
		if resp.Confirmed {
			source = "user"
		} else {
			source = "declined"
		}
	}
	resp.Source = source
	payload := sessionID + "|" + toolCallID

	dbCtx, cancel := confirmDBContext(ctx)
	defer cancel()

	var (
		actionID  string
		dbArgs    []byte
		dbMeta    []byte
		expiresAt time.Time
		notifyRes any
	)
	err := m.pool.QueryRow(dbCtx, `
		WITH updated AS (
			UPDATE agent_confirmations
			SET status = $3,
				source = $4,
				resolved_at = now(),
				args = CASE WHEN $3 = 'confirmed' THEN args ELSE '{}'::jsonb END
			WHERE session_id = $1::uuid
			  AND tool_call_id = $2
			  AND status = 'pending'
			  AND expires_at > now()
			  AND ($5 = '' OR user_id = $5::uuid)
			RETURNING COALESCE(action_id, '') AS action_id, args, metadata, expires_at
		)
		SELECT action_id, args, metadata, expires_at,
			   CASE WHEN octet_length($6) <= 7000
					THEN pg_notify('skadia_agent_confirm', $6) END
		FROM updated
	`, sessionID, toolCallID, status, source, userID, payload).Scan(&actionID, &dbArgs, &dbMeta, &expiresAt, &notifyRes)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("agent confirmation resolve query failed", "session_id", sessionID, "tool_call_id", toolCallID, "error", err)
		}
		return false
	}
	if len(resp.Metadata) == 0 && len(dbMeta) > 0 {
		resp.Metadata = append(json.RawMessage(nil), dbMeta...)
	}
	m.deliverLocal(sessionID, toolCallID, actionID, resp)
	return true
}

func (m *ConfirmationManager) resolveInMemory(userID, sessionID, toolCallID string, resp ConfirmResponse) bool {
	key := confirmKey(sessionID, toolCallID)
	m.mu.Lock()
	p, ok := m.pending[key]
	m.mu.Unlock()
	if !ok {
		return false
	}
	if userID != "" && p.UserID != userID {
		return false
	}
	if !p.resolved.CompareAndSwap(false, true) {
		return false
	}
	if len(resp.Metadata) == 0 {
		resp.Metadata = p.Metadata
	}
	m.mu.Lock()
	delete(m.pending, key)
	if p.ActionID != "" {
		delete(m.actions, p.ActionID)
		expiresAt := p.ExpiresAt
		if expiresAt.IsZero() {
			expiresAt = time.Now().Add(m.ttl)
		}
		var savedArgs json.RawMessage
		if resp.Confirmed {
			savedArgs = append(json.RawMessage(nil), p.Args...)
		}
		m.resolved[p.ActionID] = resolvedConfirm{
			resp:      resp,
			args:      savedArgs,
			expiresAt: expiresAt,
		}
	}
	m.mu.Unlock()
	select {
	case p.respCh <- resp:
	default:
	}
	return true
}

// Cancel cancels a pending or confirmed confirmation by (sessionID, toolCallID),
// scrubbing args and waking any local or remote waiter.
func (m *ConfirmationManager) Cancel(ctx context.Context, sessionID, toolCallID string) bool {
	if m == nil || sessionID == "" || toolCallID == "" {
		return false
	}
	if m.pool == nil {
		key := confirmKey(sessionID, toolCallID)
		m.mu.Lock()
		p, ok := m.pending[key]
		if ok {
			delete(m.pending, key)
			if p.ActionID != "" {
				delete(m.actions, p.ActionID)
				delete(m.resolved, p.ActionID)
			}
		}
		m.mu.Unlock()
		if ok && p.resolved.CompareAndSwap(false, true) {
			select {
			case p.respCh <- ConfirmResponse{Confirmed: false, Source: "cancelled", Metadata: p.Metadata}:
			default:
			}
		}
		return ok
	}

	dbCtx, cancel := confirmDBContext(ctx)
	defer cancel()
	payload := sessionID + "|" + toolCallID
	var (
		actionID  string
		notifyRes any
	)
	err := m.pool.QueryRow(dbCtx, `
		WITH updated AS (
			UPDATE agent_confirmations
			SET status = 'cancelled',
				source = 'cancelled',
				resolved_at = now(),
				args = '{}'::jsonb
			WHERE session_id = $1::uuid
			  AND tool_call_id = $2
			  AND status IN ('pending', 'confirmed')
			  AND consumed_at IS NULL
			RETURNING COALESCE(action_id, '') AS action_id
		)
		SELECT action_id,
			   CASE WHEN octet_length($3) <= 7000
					THEN pg_notify('skadia_agent_confirm', $3) END
		FROM updated
	`, sessionID, toolCallID, payload).Scan(&actionID, &notifyRes)
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		m.deliverLocal(sessionID, toolCallID, actionID, ConfirmResponse{Confirmed: false, Source: "cancelled"})
	}
	return err == nil
}

// MarkConsumed marks a confirmed confirmation row (e.g. external_read) as
// consumed and scrubs its args JSON without altering its 'confirmed' status.
func (m *ConfirmationManager) MarkConsumed(ctx context.Context, sessionID, toolCallID string) bool {
	if m == nil || sessionID == "" || toolCallID == "" {
		return false
	}
	if m.pool == nil {
		return true
	}
	dbCtx, cancel := confirmDBContext(ctx)
	defer cancel()
	tag, err := m.pool.Exec(dbCtx, `
		UPDATE agent_confirmations
		SET consumed_at = now(),
			args = '{}'::jsonb,
			summary = ''
		WHERE session_id = $1::uuid
		  AND tool_call_id = $2
		  AND status = 'confirmed'
		  AND consumed_at IS NULL
	`, sessionID, toolCallID)
	return err == nil && tag.RowsAffected() > 0
}

func (m *ConfirmationManager) deliverLocal(sessionID, toolCallID, actionID string, resp ConfirmResponse) {
	key := confirmKey(sessionID, toolCallID)
	m.mu.Lock()
	p, ok := m.pending[key]
	if ok {
		delete(m.pending, key)
		if p.ActionID != "" {
			delete(m.actions, p.ActionID)
		}
	}
	if actionID != "" {
		delete(m.actions, actionID)
	}
	m.mu.Unlock()
	if !ok || p == nil {
		return
	}
	if !p.resolved.CompareAndSwap(false, true) {
		return
	}
	if len(resp.Metadata) == 0 && len(p.Metadata) > 0 {
		resp.Metadata = p.Metadata
	}
	select {
	case p.respCh <- resp:
	default:
	}
}

func (m *ConfirmationManager) PendingAction(actionID string) (*PendingConfirm, bool) {
	if m == nil || actionID == "" {
		return nil, false
	}
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		p, ok := m.actions[actionID]
		return p, ok
	}

	dbCtx, cancel := confirmDBContext(context.Background())
	defer cancel()
	p, ok := m.loadPendingActionFromDB(dbCtx, actionID)
	return p, ok
}

func (m *ConfirmationManager) loadPendingActionFromDB(ctx context.Context, actionID string) (*PendingConfirm, bool) {
	var (
		p       PendingConfirm
		kindStr string
		args    []byte
		meta    []byte
	)
	err := m.pool.QueryRow(ctx, `
		SELECT user_id::text, COALESCE(action_id, ''), session_id::text, tool_call_id,
		       kind, tool_name, args, summary, expires_at, metadata
		FROM agent_confirmations
		WHERE action_id = $1 AND status = 'pending' AND expires_at > now()
	`, actionID).Scan(
		&p.UserID, &p.ActionID, &p.SessionID, &p.ToolCallID,
		&kindStr, &p.Tool, &args, &p.Summary, &p.ExpiresAt, &meta,
	)
	if err != nil {
		return nil, false
	}
	p.Kind = ConfirmKind(kindStr)
	if len(args) > 0 {
		p.Args = append(json.RawMessage(nil), args...)
	}
	if len(meta) > 0 {
		p.Metadata = append(json.RawMessage(nil), meta...)
	}
	return &p, true
}

func (m *ConfirmationManager) CancelAction(actionID string) bool {
	if m == nil || actionID == "" {
		return false
	}
	if m.pool == nil {
		m.mu.Lock()
		p, ok := m.actions[actionID]
		if !ok {
			delete(m.resolved, actionID)
			m.mu.Unlock()
			return false
		}
		delete(m.actions, actionID)
		delete(m.pending, confirmKey(p.SessionID, p.ToolCallID))
		delete(m.resolved, actionID)
		m.mu.Unlock()
		if p.resolved.CompareAndSwap(false, true) {
			select {
			case p.respCh <- ConfirmResponse{Confirmed: false, Source: "cancelled", Metadata: p.Metadata}:
			default:
			}
		}
		return true
	}

	dbCtx, cancel := confirmDBContext(context.Background())
	defer cancel()
	var (
		sessionID  string
		toolCallID string
		notifyRes  any
	)
	err := m.pool.QueryRow(dbCtx, `
		WITH updated AS (
			UPDATE agent_confirmations
			SET status = 'cancelled',
				source = 'cancelled',
				resolved_at = now(),
				args = '{}'::jsonb
			WHERE action_id = $1
			  AND status IN ('pending', 'confirmed')
			  AND consumed_at IS NULL
			RETURNING session_id::text, tool_call_id
		)
		SELECT session_id, tool_call_id,
			   CASE WHEN octet_length(session_id || '|' || tool_call_id) <= 7000
					THEN pg_notify('skadia_agent_confirm', session_id || '|' || tool_call_id) END
		FROM updated
	`, actionID).Scan(&sessionID, &toolCallID, &notifyRes)
	if err != nil {
		return false
	}
	m.deliverLocal(sessionID, toolCallID, actionID, ConfirmResponse{Confirmed: false, Source: "cancelled"})
	return true
}

func (m *ConfirmationManager) ConfirmedAction(actionID string) (ConfirmResponse, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, false
	}
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		resolved, ok := m.resolved[actionID]
		if !ok || resolvedExpired(resolved, time.Now()) {
			if ok {
				delete(m.resolved, actionID)
			}
			return ConfirmResponse{}, false
		}
		return resolved.resp, resolved.resp.Confirmed
	}

	dbCtx, cancel := confirmDBContext(context.Background())
	defer cancel()
	var (
		source string
		meta   []byte
	)
	err := m.pool.QueryRow(dbCtx, `
		SELECT COALESCE(source, ''), metadata
		FROM agent_confirmations
		WHERE action_id = $1 AND status = 'confirmed' AND consumed_at IS NULL AND expires_at > now()
	`, actionID).Scan(&source, &meta)
	if err != nil {
		return ConfirmResponse{}, false
	}
	return ConfirmResponse{
		Confirmed: true,
		Source:    source,
		Metadata:  append(json.RawMessage(nil), meta...),
	}, true
}

func (m *ConfirmationManager) ResolvedAction(actionID string) (ConfirmResponse, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, false
	}
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		resolved, ok := m.resolved[actionID]
		if !ok || resolvedExpired(resolved, time.Now()) {
			if ok {
				delete(m.resolved, actionID)
			}
			return ConfirmResponse{}, false
		}
		return resolved.resp, true
	}

	dbCtx, cancel := confirmDBContext(context.Background())
	defer cancel()
	var (
		status string
		source string
		meta   []byte
	)
	err := m.pool.QueryRow(dbCtx, `
		SELECT status, COALESCE(source, ''), metadata
		FROM agent_confirmations
		WHERE action_id = $1
		  AND status IN ('confirmed', 'declined', 'timeout', 'cancelled')
		  AND consumed_at IS NULL
		  AND expires_at > now()
	`, actionID).Scan(&status, &source, &meta)
	if err != nil {
		return ConfirmResponse{}, false
	}
	return ConfirmResponse{
		Confirmed: status == "confirmed",
		Source:    source,
		Metadata:  append(json.RawMessage(nil), meta...),
	}, true
}

func (m *ConfirmationManager) PendingActionResponse(actionID string) (<-chan ConfirmResponse, bool) {
	if m == nil || actionID == "" {
		return nil, false
	}
	m.mu.Lock()
	if p, ok := m.actions[actionID]; ok && p.respCh != nil {
		ch := p.respCh
		m.mu.Unlock()
		return ch, true
	}
	m.mu.Unlock()
	if m.pool == nil {
		return nil, false
	}

	// Cross-replica idempotent PrepareAction retry on Pod B: load the pending
	// row from Postgres and attach a local waiter channel driven by LISTEN/poll.
	dbCtx, cancel := confirmDBContext(context.Background())
	defer cancel()
	p, ok := m.loadPendingActionFromDB(dbCtx, actionID)
	if !ok {
		return nil, false
	}
	p.respCh = make(chan ConfirmResponse, 1)
	p.persisted.Store(true)
	key := confirmKey(p.SessionID, p.ToolCallID)

	m.mu.Lock()
	if existing, exists := m.pending[key]; exists && existing.respCh != nil {
		ch := existing.respCh
		m.mu.Unlock()
		return ch, true
	}
	m.pending[key] = p
	m.actions[actionID] = p
	m.mu.Unlock()

	m.startLoops(context.Background())
	// Re-check immediately in case the row resolved between load and local attach.
	m.syncOneFromDB(dbCtx, p.SessionID, p.ToolCallID)
	return p.respCh, true
}

func (m *ConfirmationManager) ConsumeConfirmedAction(actionID string) (ConfirmResponse, json.RawMessage, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, nil, false
	}
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		resolved, ok := m.resolved[actionID]
		if !ok || resolvedExpired(resolved, time.Now()) {
			if ok {
				delete(m.resolved, actionID)
			}
			return ConfirmResponse{}, nil, false
		}
		if !resolved.resp.Confirmed {
			return ConfirmResponse{}, nil, false
		}
		delete(m.resolved, actionID)
		return resolved.resp, append(json.RawMessage(nil), resolved.args...), true
	}

	dbCtx, cancel := confirmDBContext(context.Background())
	defer cancel()
	var (
		source string
		args   []byte
		meta   []byte
	)
	// Atomic single-statement consume: prev locks and reads original args before
	// upd sets consumed_at=now() and scrubs args='{}'::jsonb while preserving
	// status='confirmed' so waiters on other replicas never misread it as declined.
	err := m.pool.QueryRow(dbCtx, `
		WITH prev AS (
			SELECT session_id, tool_call_id, COALESCE(source, '') AS source, args, metadata
			FROM agent_confirmations
			WHERE action_id = $1 AND status = 'confirmed' AND consumed_at IS NULL AND expires_at > now()
			FOR UPDATE
		), upd AS (
			UPDATE agent_confirmations c
			SET consumed_at = now(),
				args = '{}'::jsonb
			FROM prev
			WHERE c.session_id = prev.session_id
			  AND c.tool_call_id = prev.tool_call_id
			RETURNING 1
		)
		SELECT prev.source, prev.args, prev.metadata
		FROM prev
		JOIN upd ON true
	`, actionID).Scan(&source, &args, &meta)
	if err != nil {
		return ConfirmResponse{}, nil, false
	}
	return ConfirmResponse{
		Confirmed: true,
		Source:    source,
		Metadata:  append(json.RawMessage(nil), meta...),
	}, append(json.RawMessage(nil), args...), true
}

func (m *ConfirmationManager) PeekConfirmedAction(actionID string) (ConfirmResponse, json.RawMessage, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, nil, false
	}
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		resolved, ok := m.resolved[actionID]
		if !ok || resolvedExpired(resolved, time.Now()) {
			if ok {
				delete(m.resolved, actionID)
			}
			return ConfirmResponse{}, nil, false
		}
		if !resolved.resp.Confirmed {
			return ConfirmResponse{}, nil, false
		}
		return resolved.resp, append(json.RawMessage(nil), resolved.args...), true
	}

	dbCtx, cancel := confirmDBContext(context.Background())
	defer cancel()
	var (
		source string
		args   []byte
		meta   []byte
	)
	err := m.pool.QueryRow(dbCtx, `
		SELECT COALESCE(source, ''), args, metadata
		FROM agent_confirmations
		WHERE action_id = $1 AND status = 'confirmed' AND consumed_at IS NULL AND expires_at > now()
	`, actionID).Scan(&source, &args, &meta)
	if err != nil {
		return ConfirmResponse{}, nil, false
	}
	return ConfirmResponse{
		Confirmed: true,
		Source:    source,
		Metadata:  append(json.RawMessage(nil), meta...),
	}, append(json.RawMessage(nil), args...), true
}

func (m *ConfirmationManager) ConsumeResolvedAction(actionID string) (ConfirmResponse, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, false
	}
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		resolved, ok := m.resolved[actionID]
		if !ok || resolvedExpired(resolved, time.Now()) {
			if ok {
				delete(m.resolved, actionID)
			}
			return ConfirmResponse{}, false
		}
		delete(m.resolved, actionID)
		return resolved.resp, true
	}

	dbCtx, cancel := confirmDBContext(context.Background())
	defer cancel()
	var (
		status string
		source string
		meta   []byte
	)
	err := m.pool.QueryRow(dbCtx, `
		WITH prev AS (
			SELECT session_id, tool_call_id, status, COALESCE(source, '') AS source, metadata
			FROM agent_confirmations
			WHERE action_id = $1
			  AND status IN ('confirmed', 'declined', 'timeout', 'cancelled')
			  AND consumed_at IS NULL
			  AND expires_at > now()
			FOR UPDATE
		), upd AS (
			UPDATE agent_confirmations c
			SET consumed_at = now(),
				args = '{}'::jsonb
			FROM prev
			WHERE c.session_id = prev.session_id
			  AND c.tool_call_id = prev.tool_call_id
			RETURNING 1
		)
		SELECT prev.status, prev.source, prev.metadata
		FROM prev
		JOIN upd ON true
	`, actionID).Scan(&status, &source, &meta)
	if err != nil {
		return ConfirmResponse{}, false
	}
	return ConfirmResponse{
		Confirmed: status == "confirmed",
		Source:    source,
		Metadata:  append(json.RawMessage(nil), meta...),
	}, true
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
			_ = conn.Conn().Close(context.Background())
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
					unlistenCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					_, unlistenErr := conn.Exec(unlistenCtx, "UNLISTEN "+confirmNotifyChannel)
					cancel()
					if unlistenErr != nil {
						_ = conn.Conn().Close(context.Background())
					}
					conn.Release()
					return
				}
				// Never recycle a broken or still-listening connection back into pgxpool.
				_ = conn.Conn().Close(context.Background())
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
	_, ok := m.pending[confirmKey(sessionID, toolCallID)]
	return ok
}

type pendingPair struct {
	sessionID  string
	toolCallID string
}

func (m *ConfirmationManager) syncPendingFromDB(ctx context.Context) {
	if m.pool == nil {
		return
	}
	m.mu.Lock()
	pairs := make([]pendingPair, 0, len(m.pending))
	for _, p := range m.pending {
		if p.persisted.Load() {
			pairs = append(pairs, pendingPair{sessionID: p.SessionID, toolCallID: p.ToolCallID})
		}
	}
	m.mu.Unlock()
	m.syncBatchFromDB(ctx, pairs)
}

func (m *ConfirmationManager) syncBatchFromDB(ctx context.Context, pairs []pendingPair) {
	if m.pool == nil || len(pairs) == 0 {
		return
	}
	dbCtx, cancel := confirmDBContext(ctx)
	defer cancel()

	sessionIDs := make([]string, len(pairs))
	toolCallIDs := make([]string, len(pairs))
	for i, pair := range pairs {
		sessionIDs[i] = pair.sessionID
		toolCallIDs[i] = pair.toolCallID
	}

	rows, err := m.pool.Query(dbCtx, `
		SELECT req.session_id,
		       req.tool_call_id,
		       (c.session_id IS NOT NULL) AS found,
		       COALESCE(c.action_id, ''),
		       COALESCE(c.status, ''),
		       COALESCE(c.source, ''),
		       c.metadata
		FROM unnest($1::uuid[], $2::text[]) AS req(session_id, tool_call_id)
		LEFT JOIN agent_confirmations c
		  ON c.session_id = req.session_id
		 AND c.tool_call_id = req.tool_call_id
	`, sessionIDs, toolCallIDs)
	if err != nil {
		return
	}
	defer rows.Close()

	type rowResult struct {
		sessionID  string
		toolCallID string
		found      bool
		actionID   string
		status     string
		source     string
		meta       []byte
	}
	results := make([]rowResult, 0, len(pairs))
	for rows.Next() {
		var r rowResult
		if scanErr := rows.Scan(&r.sessionID, &r.toolCallID, &r.found, &r.actionID, &r.status, &r.source, &r.meta); scanErr != nil {
			continue
		}
		results = append(results, r)
	}
	if rows.Err() != nil {
		return
	}
	for _, r := range results {
		if !r.found {
			if m.isLocalPersisted(r.sessionID, r.toolCallID) {
				m.deliverLocal(r.sessionID, r.toolCallID, "", ConfirmResponse{Confirmed: false, Source: "timeout"})
			}
			continue
		}
		if r.status == "pending" {
			continue
		}
		source := r.source
		if source == "" {
			source = r.status
		}
		m.deliverLocal(r.sessionID, r.toolCallID, r.actionID, ConfirmResponse{
			Confirmed: r.status == "confirmed",
			Source:    source,
			Metadata:  append(json.RawMessage(nil), r.meta...),
		})
	}
}

func (m *ConfirmationManager) isLocalPersisted(sessionID, toolCallID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.pending[confirmKey(sessionID, toolCallID)]
	return ok && p != nil && p.persisted.Load()
}

func (m *ConfirmationManager) syncOneFromDB(ctx context.Context, sessionID, toolCallID string) {
	if m.pool == nil {
		return
	}
	dbCtx, cancel := confirmDBContext(ctx)
	defer cancel()

	var (
		actionID string
		status   string
		source   string
		meta     []byte
	)
	err := m.pool.QueryRow(dbCtx, `
		SELECT COALESCE(action_id, ''), status, COALESCE(source, ''), metadata
		FROM agent_confirmations
		WHERE session_id = $1::uuid AND tool_call_id = $2
	`, sessionID, toolCallID).Scan(&actionID, &status, &source, &meta)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) && m.isLocalPersisted(sessionID, toolCallID) {
			// Row was pruned or deleted after INSERT committed: unblock waiter as timeout.
			m.deliverLocal(sessionID, toolCallID, "", ConfirmResponse{Confirmed: false, Source: "timeout"})
		}
		return
	}
	if status == "pending" {
		return
	}
	if source == "" {
		source = status
	}
	m.deliverLocal(sessionID, toolCallID, actionID, ConfirmResponse{
		Confirmed: status == "confirmed",
		Source:    source,
		Metadata:  append(json.RawMessage(nil), meta...),
	})
}

func (m *ConfirmationManager) resolveExpired(ctx context.Context, now time.Time) {
	if m.pool == nil {
		m.mu.Lock()
		expired := make([]*PendingConfirm, 0)
		for _, p := range m.pending {
			if !p.ExpiresAt.After(now) {
				expired = append(expired, p)
			}
		}
		for actionID, resolved := range m.resolved {
			if resolvedExpired(resolved, now) {
				delete(m.resolved, actionID)
			}
		}
		m.mu.Unlock()

		for _, p := range expired {
			m.Resolve(p.SessionID, p.ToolCallID, ConfirmResponse{
				Confirmed: false,
				Source:    "timeout",
			})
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

	// Step 2: Batched authoritative DB read for any locally pending waiter whose
	// expiry has passed (avoids split-brain if another replica confirmed 1ms earlier).
	m.mu.Lock()
	checkPairs := make([]pendingPair, 0)
	for _, p := range m.pending {
		if p.persisted.Load() && !p.ExpiresAt.After(now) {
			checkPairs = append(checkPairs, pendingPair{sessionID: p.SessionID, toolCallID: p.ToolCallID})
		}
	}
	m.mu.Unlock()
	m.syncBatchFromDB(ctx, checkPairs)

	// Step 3: Prune terminal/stale rows older than 1 hour with its own timeout.
	pruneCtx, pruneCancel := confirmDBContext(ctx)
	_, _ = m.pool.Exec(pruneCtx, `DELETE FROM agent_confirmations WHERE expires_at < now() - interval '1 hour'`)
	pruneCancel()
}

func confirmDBContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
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

func resolvedExpired(resolved resolvedConfirm, now time.Time) bool {
	return !resolved.expiresAt.IsZero() && !resolved.expiresAt.After(now)
}
