package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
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

// stripExternalReadConsentArgs removes the consent fields of a call and writes
// numbers in one form: 5.0 becomes 5, which integer fields of a tool can read.
// A number that would change its meaning stays as it was sent, so that the
// schema can refuse it.
func stripExternalReadConsentArgs(args json.RawMessage) json.RawMessage {
	value, err := decodeReadArgs(args)
	in, ok := value.(map[string]any)
	if err != nil || !ok {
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

// hashExternalReadArgs is the same for every notation of the same call, such as
// another order of the fields or 5.0 instead of 5.
func hashExternalReadArgs(args json.RawMessage) string {
	sum := sha256.Sum256(stripExternalReadConsentArgs(args))
	return hex.EncodeToString(sum[:])
}

// decodeReadArgs decodes arguments like json.Unmarshal into any, except for a
// number that a float64 cannot hold or would turn into zero. It keeps its
// notation, so it is neither shown nor released as another value.
func decodeReadArgs(args json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return plainNumbers(value), nil
}

func plainNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		number, err := v.Float64()
		mantissa, _, _ := strings.Cut(strings.ToLower(v.String()), "e")
		if err != nil || number == 0 && strings.ContainsAny(mantissa, "123456789") {
			return v
		}
		return number
	case []any:
		for i, child := range v {
			v[i] = plainNumbers(child)
		}
	case map[string]any:
		for key, child := range v {
			v[key] = plainNumbers(child)
		}
	}
	return value
}

func newExternalReadConsentToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("create external read consent token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
