package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

const (
	LLMRoleToolAgent       = "tool_agent"
	LLMRoleDocumentExtract = "document_extract"
	LLMRoleMarkdownExtract = "markdown_extract"
	LLMRoleVision          = "vision"

	LLMEvalStatusUntested = "untested"
	LLMEvalStatusPassed   = "passed"
	LLMEvalStatusFailed   = "failed"
	LLMEvalStatusWaived   = "waived"

	LLMBackendDisabled    = "disabled"
	LLMBackendOllama      = "ollama"
	LLMBackendLlamaServer = "llama_server"
	LLMBackendOpenAI      = "openai"
	LLMBackendAnthropic   = "anthropic"

	LLMAPIKeyStateUnchanged = "unchanged"
	LLMAPIKeyStateSet       = "set"
	LLMAPIKeyStateClear     = "clear"

	LLMEvalSuiteID   = "skadia-agent-eval-v2"
	LLMEvalSuiteHash = "3dd2df2f8ceb1f5aef56f5e6bf137a12774dfef4f9326d0c291502f3a2f31839"

	LLMContextWindowMin = 1024
	LLMContextWindowMax = 2000000

	legacyEvalContextWindowFallback = 8000
)

var ValidLLMRoles = []string{
	LLMRoleToolAgent,
	LLMRoleDocumentExtract,
	LLMRoleMarkdownExtract,
	LLMRoleVision,
}

var ValidLLMBackendTypes = []string{
	LLMBackendDisabled,
	LLMBackendOllama,
	LLMBackendLlamaServer,
	LLMBackendOpenAI,
	LLMBackendAnthropic,
}

type LLMSystemConfig struct {
	Revision               int64          `json:"revision,string"`
	ReasoningEffort        *string        `json:"reasoning_effort,omitempty"`
	EvalCaseCount          int            `json:"eval_case_count"`
	Role                   string         `json:"role"`
	BackendType            string         `json:"backend_type"`
	APIBase                *string        `json:"api_base,omitempty"`
	ModelName              *string        `json:"model_name,omitempty"`
	ContextWindow          *int           `json:"context_window,omitempty"`
	APIKeyMasked           *string        `json:"api_key_masked,omitempty"` // never return plaintext
	HasAPIKey              bool           `json:"has_api_key"`
	Enabled                bool           `json:"enabled"`
	CapabilityFlags        []string       `json:"capability_flags"`
	EvalStatus             string         `json:"eval_status"`
	EvalReport             map[string]any `json:"eval_report"`
	ApprovedOverrideModels []string       `json:"approved_override_models,omitempty"`
	UpdatedAt              time.Time      `json:"updated_at"`
}

type LLMSystemConfigUpdate struct {
	Revision        *int64           `json:"revision,omitempty,string"`
	ReasoningEffort Optional[string] `json:"reasoning_effort"`
	BackendType     string           `json:"backend_type"`
	APIBase         *string          `json:"api_base,omitempty"`
	ModelName       *string          `json:"model_name,omitempty"`
	ContextWindow   Optional[int]    `json:"context_window"`
	APIKey          *string          `json:"api_key,omitempty"` // plaintext input, encrypted before storage
	APIKeyState     string           `json:"api_key_state,omitempty"`
	Enabled         bool             `json:"enabled"`
}

func (u *LLMSystemConfigUpdate) UnmarshalJSON(data []byte) error {
	type alias LLMSystemConfigUpdate
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*u = LLMSystemConfigUpdate(decoded)
	if _, ok := raw["revision"]; ok && (u.Revision == nil || *u.Revision < 0) {
		return fmt.Errorf("revision must be a nonnegative decimal string")
	}
	return nil
}

type LLMEvalIdentity struct {
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	Role            string `json:"role"`
	BackendType     string `json:"backend_type"`
	APIBaseHost     string `json:"api_base_host"`
	APIBasePath     string `json:"api_base_path,omitempty"`
	ModelName       string `json:"model_name"`
	ContextWindow   int    `json:"context_window,omitempty"`
	SuiteID         string `json:"suite_id"`
	SuiteHash       string `json:"suite_hash"`
}

type LLMUserConfig struct {
	UserID    string  `json:"user_id"`
	Role      string  `json:"role"`
	ModelName *string `json:"model_name,omitempty"`
}

type UserLLMRoleOption struct {
	Role               string   `json:"role"`
	DefaultModel       string   `json:"default_model"`
	SelectedModel      *string  `json:"selected_model,omitempty"`
	SelectedModelValid bool     `json:"selected_model_valid"`
	ApprovedModels     []string `json:"approved_models"`
}

type LLMModelInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	OwnedBy     string `json:"owned_by,omitempty"`
	ModifiedAt  string `json:"modified_at,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

// OllamaModel is a backwards-compatible alias for LLMModelInfo.
type OllamaModel = LLMModelInfo

type LLMTestResult struct {
	Success     bool   `json:"success"`
	Message     string `json:"message"`
	MessageCode string `json:"message_code,omitempty"`
	Warning     string `json:"warning,omitempty"`
	WarningCode string `json:"warning_code,omitempty"`
	LatencyMs   int64  `json:"latency_ms,omitempty"`
}

func IsValidLLMRole(role string) bool {
	return slices.Contains(ValidLLMRoles, role)
}

func IsValidLLMBackendType(backendType string) bool {
	return slices.Contains(ValidLLMBackendTypes, backendType)
}

func IsDirectLLMBackendType(backendType string) bool {
	switch backendType {
	case LLMBackendOllama, LLMBackendLlamaServer, LLMBackendOpenAI, LLMBackendAnthropic:
		return true
	default:
		return false
	}
}

func IsValidLLMAPIKeyState(state string) bool {
	switch state {
	case LLMAPIKeyStateUnchanged, LLMAPIKeyStateSet, LLMAPIKeyStateClear:
		return true
	default:
		return false
	}
}

// IsValidLLMReasoningEffort validates an explicitly requested effort level.
func IsValidLLMReasoningEffort(backendType, effort string) bool {
	switch backendType {
	case LLMBackendLlamaServer, LLMBackendOllama, LLMBackendOpenAI:
		return effort == "low" || effort == "medium" || effort == "high"
	}
	return false
}

func (c LLMSystemConfig) EffectiveReasoningEffort() string {
	if c.ReasoningEffort != nil {
		return *c.ReasoningEffort
	}
	return ""
}

func (c LLMSystemConfig) EvalGatePassed() bool {
	return c.EvalGatePassedWithFallback(0)
}

func (c LLMSystemConfig) EvalGatePassedWithFallback(contextWindowFallback int) bool {
	if !c.Enabled {
		return false
	}
	if !c.EvalIdentityMatchesCurrentConfigWithFallback(contextWindowFallback) {
		return false
	}
	switch c.EvalStatus {
	case LLMEvalStatusPassed:
		return true
	case LLMEvalStatusWaived:
		return c.HasAdminWaiverReason()
	default:
		return false
	}
}

func (c LLMSystemConfig) EffectiveContextWindow(fallback int) int {
	if c.ContextWindow != nil {
		return *c.ContextWindow
	}
	if fallback > 0 {
		return fallback
	}
	return 0
}

func (c LLMSystemConfig) CurrentEvalIdentity() (LLMEvalIdentity, bool) {
	return c.CurrentEvalIdentityWithFallback(0)
}

func (c LLMSystemConfig) CurrentEvalIdentityWithFallback(contextWindowFallback int) (LLMEvalIdentity, bool) {
	modelName := ""
	if c.ModelName != nil {
		modelName = strings.TrimSpace(*c.ModelName)
	}
	host, basePath := apiBaseHostAndPath(c.APIBase)
	identity := LLMEvalIdentity{
		Role:            strings.TrimSpace(c.Role),
		BackendType:     strings.TrimSpace(c.BackendType),
		APIBaseHost:     host,
		APIBasePath:     basePath,
		ModelName:       modelName,
		ReasoningEffort: c.EffectiveReasoningEffort(),
		SuiteID:         LLMEvalSuiteID,
		SuiteHash:       LLMEvalSuiteHash,
	}
	if contextWindow := c.EffectiveContextWindow(contextWindowFallback); contextWindow > 0 {
		identity.ContextWindow = contextWindow
	}
	return identity, identity.Role != "" && identity.BackendType != "" && identity.APIBaseHost != "" && identity.ModelName != "" && identity.SuiteID != "" && identity.SuiteHash != ""
}

func (c LLMSystemConfig) EvalIdentityMatchesCurrentConfig() bool {
	return c.EvalIdentityMatchesCurrentConfigWithFallback(0)
}

func (c LLMSystemConfig) EvalIdentityMatchesCurrentConfigWithFallback(contextWindowFallback int) bool {
	current, ok := c.CurrentEvalIdentityWithFallback(contextWindowFallback)
	if !ok {
		return false
	}
	report, ok := c.EvalReport["identity"].(map[string]any)
	return ok && c.matchesEvalIdentity(report, current)
}

// matchesEvalIdentity is shared by the primary gate, override gates and
// replacement of historical reports. Only an implicit default window is
// equivalent to the missing field in legacy records.
func (c LLMSystemConfig) matchesEvalIdentity(report llmEvalRecord, current LLMEvalIdentity) bool {
	record := report.identity()
	if c.ContextWindow == nil && current.ContextWindow == legacyEvalContextWindowFallback && !report.hasContextWindow() {
		record.ContextWindow = legacyEvalContextWindowFallback
	}
	return record == current
}

// SameModelEval compares an existing alternative with a completed evaluation
// independently of their outcomes. A new failure supersedes all matching passes.
func (c LLMSystemConfig) SameModelEval(existing, incoming map[string]any) bool {
	return c.matchesEvalIdentity(existing, llmEvalRecord(incoming).identity())
}

func (c LLMSystemConfig) HasAdminWaiverReason() bool {
	for _, key := range []string{"admin_reason", "waiver_reason"} {
		if v, ok := c.EvalReport[key].(string); ok && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

func (c LLMSystemConfig) AllowsModelOverride(modelName string) bool {
	return c.AllowsModelOverrideWithFallback(modelName, 0)
}

func (c LLMSystemConfig) AllowsModelOverrideWithFallback(modelName string, contextWindowFallback int) bool {
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return true
	}
	if !c.Enabled {
		return false
	}
	if c.ModelName != nil && strings.TrimSpace(*c.ModelName) == modelName {
		return true
	}
	current, ok := c.CurrentEvalIdentityWithFallback(contextWindowFallback)
	if !ok {
		return false
	}
	current.ModelName = modelName
	for _, record := range slices.Backward(llmEvalRecords(c.EvalReport["model_evals"])) {
		if c.matchesEvalIdentity(record, current) {
			return record.gatePassed()
		}
	}
	return false
}

func (c LLMSystemConfig) ApprovedOverrideModelsWithFallback(contextWindowFallback int) []string {
	var models []string
	for name, record := range c.currentModelEvals(contextWindowFallback) {
		if record.gatePassed() {
			models = append(models, name)
		}
	}
	slices.Sort(models)
	return models
}

// MarkCurrentModelEvals annotates the admin projection only. A matching
// failure remains current even though it does not grant an override.
func (c LLMSystemConfig) MarkCurrentModelEvals(contextWindowFallback int) {
	for _, record := range llmEvalRecords(c.EvalReport["model_evals"]) {
		record["is_current"] = false
	}
	for _, record := range c.currentModelEvals(contextWindowFallback) {
		record["is_current"] = true
	}
}

func (c LLMSystemConfig) currentModelEvals(contextWindowFallback int) map[string]llmEvalRecord {
	current, ok := c.CurrentEvalIdentityWithFallback(contextWindowFallback)
	if !c.Enabled || !ok {
		return nil
	}
	primary := current.ModelName
	latest := make(map[string]llmEvalRecord)
	for _, record := range slices.Backward(llmEvalRecords(c.EvalReport["model_evals"])) {
		candidate := llmEvalRecordString(record, "model_name")
		if candidate == "" || candidate == primary || latest[candidate] != nil {
			continue
		}
		current.ModelName = candidate
		if c.matchesEvalIdentity(record, current) {
			latest[candidate] = record
		}
	}
	return latest
}

type llmEvalRecord map[string]any

func (r llmEvalRecord) identity() LLMEvalIdentity {
	path := llmEvalRecordString(r, "api_base_path")
	if path == "" {
		path = "/v1"
	}
	return LLMEvalIdentity{
		Role:            llmEvalRecordString(r, "role"),
		BackendType:     llmEvalRecordString(r, "backend_type"),
		APIBaseHost:     llmEvalRecordString(r, "api_base_host"),
		APIBasePath:     path,
		ModelName:       llmEvalRecordString(r, "model_name"),
		ReasoningEffort: llmEvalRecordString(r, "reasoning_effort"),
		ContextWindow:   llmEvalRecordInt(r, "context_window"),
		SuiteID:         llmEvalRecordString(r, "suite_id"),
		SuiteHash:       llmEvalRecordString(r, "suite_hash"),
	}
}

func llmEvalRecords(raw any) []llmEvalRecord {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	records := make([]llmEvalRecord, 0, len(items))
	for _, item := range items {
		if record, ok := item.(map[string]any); ok {
			records = append(records, record)
		}
	}
	return records
}

func (r llmEvalRecord) hasContextWindow() bool {
	if _, ok := r["context_window"]; ok {
		return true
	}
	identity, ok := r["identity"].(map[string]any)
	if !ok {
		return false
	}
	_, ok = identity["context_window"]
	return ok
}

func (r llmEvalRecord) gatePassed() bool {
	switch stringValue(r["status"]) {
	case LLMEvalStatusPassed:
		return true
	case LLMEvalStatusWaived:
		return strings.TrimSpace(stringValue(r["admin_reason"])) != "" ||
			strings.TrimSpace(stringValue(r["waiver_reason"])) != ""
	default:
		return false
	}
}

func llmEvalRecordString(r llmEvalRecord, key string) string {
	if value := stringValue(r[key]); value != "" {
		return value
	}
	identity, ok := r["identity"].(map[string]any)
	if !ok {
		return ""
	}
	return stringValue(identity[key])
}

func llmEvalRecordInt(r llmEvalRecord, key string) int {
	if value := intValue(r[key]); value != 0 {
		return value
	}
	identity, ok := r["identity"].(map[string]any)
	if !ok {
		return 0
	}
	return intValue(identity[key])
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func intValue(v any) int {
	switch typed := v.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float64:
		if typed == float64(int(typed)) {
			return int(typed)
		}
	case float32:
		if typed == float32(int(typed)) {
			return int(typed)
		}
	}
	return 0
}

func apiBaseHostAndPath(raw *string) (string, string) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return "", ""
	}
	parsed, err := url.Parse(strings.TrimSpace(*raw))
	if err != nil {
		return "", ""
	}
	host := canonicalURLHost(parsed)
	path := strings.TrimRight(parsed.Path, "/")
	if path == "" {
		path = "/v1"
	}
	return host, path
}

func canonicalURLHost(parsed *url.URL) string {
	hostname := NormalizeLLMHostname(parsed.Hostname())
	if hostname == "" {
		return ""
	}
	port := parsed.Port()
	if (parsed.Scheme == "http" && port == "80") || (parsed.Scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return net.JoinHostPort(hostname, port)
	}
	if strings.Contains(hostname, ":") {
		return "[" + hostname + "]"
	}
	return hostname
}

func NormalizeLLMAPIBase(backendType, raw string) (string, error) {
	return NormalizeLLMAPIBaseWithPolicy(backendType, raw, nil)
}

// NormalizeLLMAPIBaseWithPolicy validates URL syntax, normalizes host/port/path,
// and applies static SSRF checks without performing DNS lookups (safe for hot
// request paths such as LLMResolver.Resolve).
func NormalizeLLMAPIBaseWithPolicy(backendType, raw string, policy *LLMEndpointPolicy) (string, error) {
	backendType = strings.TrimSpace(backendType)
	raw = strings.TrimSpace(raw)
	if backendType == LLMBackendDisabled {
		if raw == "" {
			return "", nil
		}
		return "", fmt.Errorf("disabled LLM backend must not store api_base")
	}
	if !IsDirectLLMBackendType(backendType) {
		return "", fmt.Errorf("unsupported direct LLM backend_type %q", backendType)
	}
	if raw == "" {
		return "", fmt.Errorf("api_base is required for backend_type %q", backendType)
	}
	parsed, explicitPort, err := parseLLMAPIBase(raw)
	if err != nil {
		return "", err
	}
	effectivePort := explicitPort
	if effectivePort == "" {
		if parsed.Scheme == "https" {
			effectivePort = "443"
		} else {
			effectivePort = "80"
		}
	}

	if err := policy.CheckStatic(parsed.Hostname(), effectivePort, explicitPort != ""); err != nil {
		return "", err
	}
	return parsed.String(), nil
}

// SameLLMAPIBase compares endpoint identities without depending on the local
// allowlist. It must never be used to authorize an outgoing connection.
func SameLLMAPIBase(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	left, err := canonicalLLMAPIBase(a)
	if err != nil {
		return false
	}
	right, err := canonicalLLMAPIBase(b)
	return err == nil && left == right
}

func canonicalLLMAPIBase(address *string) (string, error) {
	if address == nil {
		return "", errors.New("api_base is missing")
	}
	parsed, _, err := parseLLMAPIBase(strings.TrimSpace(*address))
	if err != nil {
		return "", err
	}
	return parsed.String(), nil
}

// LLMKeyBinding is the place of the API key of a model role. The key is bound to
// the address it is sent to, in the form SameLLMAPIBase compares, so it stays
// readable when only the spelling of the address changes. Without a usable
// address a key has no place.
func LLMKeyBinding(role, backendType string, address *string) (secretstore.Binding, error) {
	canonical, err := canonicalLLMAPIBase(address)
	if err != nil {
		return secretstore.Binding{}, err
	}
	return secretstore.ModelRole(role, backendType, canonical), nil
}

// OpenLLMKey decrypts the API key stored with the configuration of a role.
func OpenLLMKey(secrets *secretstore.Ring, cfg LLMSystemConfig, stored string) (string, error) {
	place, err := LLMKeyBinding(cfg.Role, cfg.BackendType, cfg.APIBase)
	if err != nil {
		return "", err
	}
	return secrets.Open(place, stored)
}

func parseLLMAPIBase(raw string) (*url.URL, string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, "", fmt.Errorf("parse api_base: %w", err)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, "", fmt.Errorf("api_base scheme must be http or https")
	}
	if parsed.User != nil {
		return nil, "", fmt.Errorf("api_base must not contain userinfo")
	}
	if parsed.Hostname() == "" {
		return nil, "", fmt.Errorf("api_base host is required")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return nil, "", fmt.Errorf("api_base must not contain query or fragment")
	}

	explicitPort := parsed.Port()
	rewriteLocalLLMHost(parsed)
	parsed.Host = canonicalURLHost(parsed)

	if err := normalizeLLMAPIPath(parsed); err != nil {
		return nil, "", err
	}
	return parsed, explicitPort, nil
}

// ValidateLLMAPIBaseWithPolicy performs syntax normalization plus a bounded-
// timeout DNS check for admin save flows. Unresolvable hosts and hosts
// resolving to any blocked IP are rejected immediately.
func ValidateLLMAPIBaseWithPolicy(ctx context.Context, backendType, raw string, policy *LLMEndpointPolicy) (string, error) {
	normalized, err := NormalizeLLMAPIBaseWithPolicy(backendType, raw, policy)
	if err != nil || normalized == "" {
		return normalized, err
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return "", fmt.Errorf("parse normalized api_base: %w", err)
	}
	host := NormalizeLLMHostname(parsed.Hostname())
	// Skip save-time DNS for built-in local container/host names (e.g. ollama,
	// host.containers.internal) which may not resolve in non-container test runs
	// and are checked fail-closed at dial time.
	if isBuiltinLocalLLMHost(host) {
		return normalized, nil
	}
	port := parsed.Port()
	if port == "" {
		if parsed.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ips, lookupErr := policy.lookup(lookupCtx, host)
	if lookupErr != nil {
		return "", fmt.Errorf("cannot resolve api_base host: %w", lookupErr)
	}
	if len(ips) == 0 {
		return "", fmt.Errorf("cannot resolve api_base host: no addresses returned")
	}
	if _, err := policy.EvaluateDial(lookupCtx, host, port, func(context.Context, string) ([]string, error) {
		return ips, nil
	}); err != nil {
		return "", err
	}
	return normalized, nil
}

// CanonicalLLMAPIBaseHost returns the canonical host[:port] representation used
// across URL normalization and eval identity matching.
func CanonicalLLMAPIBaseHost(parsed *url.URL) string {
	return canonicalURLHost(parsed)
}

func normalizeLLMAPIPath(parsed *url.URL) error {
	rawPath := parsed.EscapedPath()
	for i := 0; i < len(rawPath); i++ {
		c := rawPath[i]
		if c < 0x20 || c == 0x7f || c == '\\' {
			return fmt.Errorf("api_base path contains invalid control characters or backslash")
		}
	}
	trimmed := strings.TrimRight(rawPath, "/")
	if trimmed == "" {
		parsed.Path = "/v1"
		parsed.RawPath = ""
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(trimmed, "/"), "/")
	cleaned := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" {
			return fmt.Errorf("api_base path must not contain empty segments")
		}
		unescaped, err := url.PathUnescape(seg)
		if err != nil {
			return fmt.Errorf("api_base path contains invalid escape sequence")
		}
		if unescaped == "." || unescaped == ".." || strings.ContainsAny(unescaped, "/\\") {
			return fmt.Errorf("api_base path must not contain dot segments or slashes")
		}
		for i := 0; i < len(unescaped); i++ {
			if unescaped[i] < 0x20 || unescaped[i] == 0x7f {
				return fmt.Errorf("api_base path contains invalid control characters")
			}
		}
		cleaned = append(cleaned, unescaped)
	}
	parsed.Path = "/" + strings.Join(cleaned, "/")
	parsed.RawPath = ""
	return nil
}

func rewriteLocalLLMHost(parsed *url.URL) {
	host := NormalizeLLMHostname(parsed.Hostname())
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return
	}
	if port := parsed.Port(); port != "" {
		parsed.Host = net.JoinHostPort("host.containers.internal", port)
		return
	}
	parsed.Host = "host.containers.internal"
}
