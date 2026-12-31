package tools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

type ExternalReadPolicy string

const (
	ExternalReadPolicyManualConfirm ExternalReadPolicy = "manual_confirm"
)

type ExternalReadRequirement struct {
	Policy  ExternalReadPolicy
	Purpose string
	TTL     time.Duration
}

type ExternalReadConsentRequest struct {
	ID        string    `json:"id"`
	Token     string    `json:"token"`
	ToolName  string    `json:"tool_name"`
	Purpose   string    `json:"purpose"`
	ExpiresAt time.Time `json:"expires_at"`
}

// errExternalReadConfirmNeeded is an internal sentinel returned by read tools
// during Pass 1 when an external lookup requires interactive user confirmation
// via ConfirmationManager + SSE. Tools return this ONLY when
// hasInteractiveExternalConfirm(ctx) is true.
type errExternalReadConfirmNeeded struct {
	ToolName string
	Purpose  string
	Summary  string
	Preview  map[string]any
	// Plan is what the user is asked to release, as a comparable value.
	// It lives in memory for this one question and reaches nobody else.
	Plan any
}

func (e *errExternalReadConfirmNeeded) Error() string {
	return "external read requires user confirmation: " + e.Purpose
}

type interactiveExternalConfirmCtxKey struct{}

type externalReadApproval struct {
	ToolName string
	Purpose  string
	Plan     any
}

type externalReadApprovalCtxKey struct{}

func withInteractiveExternalConfirm(ctx context.Context) context.Context {
	return context.WithValue(ctx, interactiveExternalConfirmCtxKey{}, true)
}

func hasInteractiveExternalConfirm(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(interactiveExternalConfirmCtxKey{}).(bool)
	return v
}

func withExternalReadApproval(ctx context.Context, toolName, purpose string, plan any) context.Context {
	return context.WithValue(ctx, externalReadApprovalCtxKey{}, externalReadApproval{
		ToolName: toolName,
		Purpose:  purpose,
		Plan:     plan,
	})
}

func hasExternalReadApproval(ctx context.Context, toolName, purpose string) bool {
	_, ok := approvedExternalRead(ctx, toolName, purpose)
	return ok
}

// approvedExternalRead returns the plan the user released. A tool that asked
// with a plan compares it with what it is about to send.
func approvedExternalRead(ctx context.Context, toolName, purpose string) (any, bool) {
	if ctx == nil {
		return nil, false
	}
	approval, ok := ctx.Value(externalReadApprovalCtxKey{}).(externalReadApproval)
	if !ok || approval.ToolName != toolName || (purpose != "" && approval.Purpose != purpose) {
		return nil, false
	}
	return approval.Plan, true
}

// ExternalReadConsentManager is the non-SSE single-process fallback for
// declarative Tool.ExternalRead policies when no interactive SSE sink is present.
type ExternalReadConsentManager struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	entries map[string]*externalReadConsentEntry
}

type externalReadConsentEntry struct {
	request   ExternalReadConsentRequest
	userID    string
	sessionID string
	argsHash  string
	confirmed bool
	used      bool
}

func NewExternalReadConsentManager(ttl time.Duration) *ExternalReadConsentManager {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &ExternalReadConsentManager{
		ttl:     ttl,
		now:     time.Now,
		entries: make(map[string]*externalReadConsentEntry),
	}
}

func (m *ExternalReadConsentManager) Request(ctx context.Context, req agentExternalReadConsentRequest) (ExternalReadConsentRequest, error) {
	if err := ctx.Err(); err != nil {
		return ExternalReadConsentRequest{}, err
	}
	if m == nil {
		return ExternalReadConsentRequest{}, fmt.Errorf("external read consent manager is not configured")
	}
	token, err := newExternalReadConsentToken()
	if err != nil {
		return ExternalReadConsentRequest{}, err
	}
	ttl := req.TTL
	if ttl <= 0 {
		ttl = m.ttl
	}
	request := ExternalReadConsentRequest{
		ID:        token[:16],
		Token:     token,
		ToolName:  req.ToolName,
		Purpose:   req.Purpose,
		ExpiresAt: m.now().Add(ttl).UTC(),
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked()
	m.entries[token] = &externalReadConsentEntry{
		request:   request,
		userID:    req.UserID,
		sessionID: req.SessionID,
		argsHash:  hashExternalReadArgs(req.Args),
	}
	return request, nil
}

func (m *ExternalReadConsentManager) Confirm(userID, token string) bool {
	if m == nil || token == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.entries[token]
	if entry == nil || entry.userID != userID || entry.used || m.now().After(entry.request.ExpiresAt) {
		return false
	}
	entry.confirmed = true
	return true
}

func (m *ExternalReadConsentManager) Consume(ctx context.Context, req agentExternalReadConsentRequest, token string) bool {
	if err := ctx.Err(); err != nil || m == nil || token == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked()
	entry := m.entries[token]
	if entry == nil || entry.used || !entry.confirmed || m.now().After(entry.request.ExpiresAt) {
		return false
	}
	if entry.userID != req.UserID || entry.sessionID != req.SessionID || entry.request.ToolName != req.ToolName {
		return false
	}
	if entry.argsHash != hashExternalReadArgs(req.Args) {
		return false
	}
	entry.used = true
	delete(m.entries, token)
	return true
}

// pruneExpiredLocked drops requests past their expiry. Requests that are
// never confirmed or consumed would otherwise stay in memory for the life of
// the process; every new request sweeps them, so the map only holds
// requests made within the longest consent TTL.
func (m *ExternalReadConsentManager) pruneExpiredLocked() {
	now := m.now()
	for token, entry := range m.entries {
		if entry == nil || entry.used || now.After(entry.request.ExpiresAt) {
			delete(m.entries, token)
		}
	}
}

type agentExternalReadConsentRequest struct {
	UserID    string
	SessionID string
	ToolName  string
	Purpose   string
	TTL       time.Duration
	Args      json.RawMessage
}

func externalReadConsentToken(args json.RawMessage) string {
	var in map[string]any
	if err := json.Unmarshal(args, &in); err != nil {
		return ""
	}
	for _, key := range []string{"consent_token", "external_consent_token"} {
		if raw, ok := in[key].(string); ok {
			return raw
		}
	}
	return ""
}

func stripExternalReadConsentArgs(args json.RawMessage) json.RawMessage {
	var in map[string]any
	if err := json.Unmarshal(args, &in); err != nil {
		return append(json.RawMessage(nil), args...)
	}
	delete(in, "consent_token")
	delete(in, "external_consent_token")
	delete(in, "confirmed")
	delete(in, "user_confirmed")
	raw, err := json.Marshal(in)
	if err != nil {
		return append(json.RawMessage(nil), args...)
	}
	return raw
}

func hashExternalReadArgs(args json.RawMessage) string {
	clean := stripExternalReadConsentArgs(args)
	sum := sha256.Sum256(clean)
	return hex.EncodeToString(sum[:])
}

func newExternalReadConsentToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("create external read consent token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
