package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

type PendingConfirm struct {
	UserID     string
	ActionID   string
	SessionID  string
	ToolCallID string
	Tool       string
	Args       json.RawMessage
	Summary    string
	ExpiresAt  time.Time
	Metadata   json.RawMessage
	respCh     chan ConfirmResponse
	resolved   atomic.Bool
}

type ConfirmResponse struct {
	Confirmed     bool
	ArgsOverrides json.RawMessage
	Source        string
	Metadata      json.RawMessage
}

type ConfirmationManager struct {
	mu         sync.Mutex
	pending    map[string]*PendingConfirm
	actions    map[string]*PendingConfirm
	resolved   map[string]resolvedConfirm
	ttl        time.Duration
	gcInterval time.Duration
	gcStarted  atomic.Bool
	stopCh     chan struct{}
	closeOnce  sync.Once
}

type resolvedConfirm struct {
	resp      ConfirmResponse
	args      json.RawMessage
	expiresAt time.Time
}

func NewConfirmationManager(ttl time.Duration) *ConfirmationManager {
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
	return &ConfirmationManager{
		pending:    make(map[string]*PendingConfirm),
		actions:    make(map[string]*PendingConfirm),
		resolved:   make(map[string]resolvedConfirm),
		ttl:        ttl,
		gcInterval: gcInterval,
		stopCh:     make(chan struct{}),
	}
}

// RunGC runs the expiry sweep loop until ctx is canceled or Close is called.
// Call this once from application lifecycle management (e.g. shutdown.Go) so
// GC is never tied to an individual HTTP request context.
func (m *ConfirmationManager) RunGC(ctx context.Context) {
	if m == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if m.gcStarted.CompareAndSwap(false, true) {
		m.gcLoop(ctx)
		return
	}
	select {
	case <-ctx.Done():
		m.Close()
	case <-m.stopCh:
	}
}

// Close stops the background expiry sweep loop if it was started.
func (m *ConfirmationManager) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		if m.stopCh != nil {
			close(m.stopCh)
		}
	})
}

func (m *ConfirmationManager) Register(ctx context.Context, p *PendingConfirm) (<-chan ConfirmResponse, error) {
	if p == nil {
		return nil, fmt.Errorf("pending confirmation is nil")
	}
	if p.SessionID == "" || p.ToolCallID == "" {
		return nil, fmt.Errorf("pending confirmation requires session_id and tool_call_id")
	}
	key := confirmKey(p.SessionID, p.ToolCallID)
	if p.ExpiresAt.IsZero() {
		p.ExpiresAt = time.Now().Add(m.ttl)
	}
	if p.respCh == nil {
		p.respCh = make(chan ConfirmResponse, 1)
	}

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

	// Never bind the singleton GC loop to a per-request ctx: if RunGC has not
	// been started by the application lifecycle, fall back to a manager-scoped
	// loop stoppable via Close(). CompareAndSwap never blocks if RunGC is
	// already running.
	if m.gcStarted.CompareAndSwap(false, true) {
		go m.gcLoop(context.Background())
	}
	return p.respCh, nil
}

func (m *ConfirmationManager) Resolve(sessionID, toolCallID string, resp ConfirmResponse) bool {
	key := confirmKey(sessionID, toolCallID)
	m.mu.Lock()
	p, ok := m.pending[key]
	m.mu.Unlock()
	if !ok {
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
		m.resolved[p.ActionID] = resolvedConfirm{
			resp:      resp,
			args:      append(json.RawMessage(nil), p.Args...),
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

func (m *ConfirmationManager) PendingAction(actionID string) (*PendingConfirm, bool) {
	if m == nil || actionID == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.actions[actionID]
	return p, ok
}

func (m *ConfirmationManager) CancelAction(actionID string) bool {
	if m == nil || actionID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.actions[actionID]
	if !ok {
		delete(m.resolved, actionID)
		return false
	}
	delete(m.actions, actionID)
	delete(m.pending, confirmKey(p.SessionID, p.ToolCallID))
	delete(m.resolved, actionID)
	return true
}

func (m *ConfirmationManager) ConfirmedAction(actionID string) (ConfirmResponse, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, false
	}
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

func (m *ConfirmationManager) ResolvedAction(actionID string) (ConfirmResponse, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, false
	}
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

func (m *ConfirmationManager) PendingActionResponse(actionID string) (<-chan ConfirmResponse, bool) {
	if m == nil || actionID == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.actions[actionID]
	if !ok || p.respCh == nil {
		return nil, false
	}
	return p.respCh, true
}

func (m *ConfirmationManager) ConsumeConfirmedAction(actionID string) (ConfirmResponse, json.RawMessage, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, nil, false
	}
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

func (m *ConfirmationManager) PeekConfirmedAction(actionID string) (ConfirmResponse, json.RawMessage, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, nil, false
	}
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

func (m *ConfirmationManager) ConsumeResolvedAction(actionID string) (ConfirmResponse, bool) {
	if m == nil || actionID == "" {
		return ConfirmResponse{}, false
	}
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

func (m *ConfirmationManager) gcLoop(ctx context.Context) {
	ticker := time.NewTicker(m.gcInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case now := <-ticker.C:
			m.resolveExpired(now)
		}
	}
}

func (m *ConfirmationManager) resolveExpired(now time.Time) {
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
}

func confirmKey(sessionID, toolCallID string) string {
	return sessionID + ":" + toolCallID
}

func resolvedExpired(resolved resolvedConfirm, now time.Time) bool {
	return !resolved.expiresAt.IsZero() && !resolved.expiresAt.After(now)
}
