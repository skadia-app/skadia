package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	defaultMaxHops          = 5
	defaultResultCharFactor = 200
	defaultContextWindow    = 8000
	minResponseTokens       = 256
)

var dataQuestionPattern = regexp.MustCompile(`(?i)\b(wann|when|wie viele|how many|wieviele|wie oft|how often|welche|welcher|welches|which|wo|where|wieviel|how much|was war|what was|was ist|what is|zuletzt|last|latest|recent|letzte|letzten|letztes|höchste|hoechste|highest|schnellste|fastest|längste|laengste|longest|bestzeit|personal record|rekord|record|pr|zeige|show|finde|find|suche|search|trend|trends|zeitreihe|zeitreihen|pro jahr|pro monat|jahresvergleich|bestwert|bestwerte)\b`)

type Config struct {
	DB             *database.DB
	LLMResolver    *LLMResolver
	ProfileStore   ProfileStore
	Preferences    *PreferenceLoader
	Skills         map[string]*Skill
	Tools          ToolRuntime
	DefaultProfile string
	StreamChat     ChatStreamFunc
}

type Agent struct {
	db             *database.DB
	llmResolver    *LLMResolver
	profileStore   ProfileStore
	preferences    *PreferenceLoader
	skills         map[string]*Skill
	tools          ToolRuntime
	defaultProfile string
	streamChat     ChatStreamFunc
}

func New(cfg Config) *Agent {
	a := &Agent{
		db:             cfg.DB,
		llmResolver:    cfg.LLMResolver,
		profileStore:   cfg.ProfileStore,
		preferences:    cfg.Preferences,
		skills:         cfg.Skills,
		tools:          cfg.Tools,
		defaultProfile: cfg.DefaultProfile,
		streamChat:     cfg.StreamChat,
	}
	if a.defaultProfile == "" {
		a.defaultProfile = "auto"
	}
	return a
}

// DefaultProfile returns the configured default chat profile name.
func (a *Agent) DefaultProfile() string {
	if a == nil || a.defaultProfile == "" {
		return "auto"
	}
	return a.defaultProfile
}

func (a *Agent) Stream(ctx context.Context, req ChatRequest, sink SSESink) error {
	if sink == nil {
		return fmt.Errorf("sse sink is nil")
	}

	setting, hasSetting := loadUserProfileSetting(ctx, a.profileStore, req.UserID)
	if hasSetting && setting.Enabled != nil && !*setting.Enabled {
		_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: "Chat ist deaktiviert."})
		return ErrChatProfileDisabled
	}

	cfg, err := a.resolveLLM(ctx, req.UserID)
	if err != nil {
		_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: chatUnavailableMessage(err)})
		return err
	}

	resolvedProfile, profileResolution := resolveProfileFromSetting(setting, hasSetting, a.defaultProfile, cfg.Model, cfg.ContextWindow)
	profile := &resolvedProfile
	slog.Debug("chat profile resolved",
		"budget_profile", profileResolution.BudgetProfile,
		"budget_resolved_from", profileResolution.BudgetResolvedFrom,
		"capability_profile", profileResolution.CapabilityProfile,
		"capability_resolved_from", profileResolution.CapabilityResolvedFrom,
	)

	prefs, err := a.loadPrefs(ctx, req.UserID)
	if err != nil {
		slog.Warn("chat preferences load failed", "error", err)
		prefs = &ChatPreferences{}
	}

	toolPlan := BuildToolPlan(req.Message, profile, prefs)
	domains := toolPlan.Intent.Domains
	activeSkills := a.skillsForDomains(domains)
	systemPrompt := AssembleSystemPrompt(*profile, activeSkills, time.Now())
	toolNames := toolPlan.Tools
	toolDefs := a.toolDefinitions(toolNames, prefs, req.IsAdmin)
	requireTool := shouldRequireTool(req.Message, domains, toolDefs)

	if err := sink.Send(SSEEvent{Type: EventThinking, ID: req.MessageID, Step: ThinkingAnalyze}); err != nil {
		return err
	}

	contextWindow := effectiveContextWindow(profile, cfg)
	messages := buildConversation(systemPrompt, req.History, req.Message, profile.HistoryMessages)
	resultLimit := profile.ToolResultLimit * defaultResultCharFactor
	if resultLimit <= 0 {
		resultLimit = 1000
	}

	streamHop := a.streamChat
	if streamHop == nil {
		httpClient := llmwire.NewSSRFProtectedHTTPClientWithPolicy(10*time.Minute, cfg.EndpointPolicy)
		defer httpClient.CloseIdleConnections()
		client, clientErr := newLLMClientWithHTTP(cfg, httpClient)
		if clientErr != nil {
			streamHop = func(context.Context, LLMConfig, llmwire.ChatRequest) ChatStream {
				return &errorChatStream{err: clientErr}
			}
		} else {
			streamHop = func(callCtx context.Context, _ LLMConfig, params llmwire.ChatRequest) ChatStream {
				return client.Stream(callCtx, params)
			}
		}
	}

	var usage TokenUsage
	var lastHopUsage TokenUsage
	hasStreamedContent := false
	hops := 0
	for hops < defaultMaxHops {
		allowTools := len(toolDefs) > 0 && hops < defaultMaxHops-1
		passToolsForHistory := !allowTools && len(toolDefs) > 0 && cfg.BackendType == model.LLMBackendAnthropic && conversationHasToolHistory(messages)
		activeTools := []llmwire.ToolDefinition(nil)
		if allowTools || passToolsForHistory {
			activeTools = toolDefs
		}
		fit, ok := fitChatRequest(messages, activeTools, profile, contextWindow, toolPlan.RequiredTools)
		if !ok {
			msg := "Chat nicht verfügbar: Anfrage passt nicht in das konfigurierte Kontextfenster."
			_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: msg})
			return fmt.Errorf("chat request exceeds configured context window")
		}
		messages = fit.Messages
		activeTools = fit.Tools
		if hops == 0 && len(activeTools) > 0 {
			if err := sink.Send(toolLoadedEvent(req.MessageID, activeTools, toolPlan)); err != nil {
				return err
			}
		}
		toolChoice := ""
		if passToolsForHistory && len(activeTools) > 0 {
			toolChoice = "none"
		} else if requireTool && hops == 0 && len(activeTools) > 0 {
			toolChoice = "required"
		}
		params := a.chatParams(cfg, profile, messages, activeTools, len(activeTools) > 0, toolChoice, fit.MaxTokens)
		stream := streamHop(ctx, cfg, params)

		res, err := collectLLMStream(req.MessageID, stream, sink, &usage)
		if err != nil {
			_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: chatUnavailableMessage(err)})
			return err
		}
		if res.usage.TotalTokens > 0 {
			lastHopUsage = res.usage
		}
		toolCalls := res.toolCalls
		finishReason := res.finishReason
		if len(toolCalls) > 0 && !passToolsForHistory && (finishReason == "" || finishReason == "stop") {
			finishReason = "tool_calls"
		}
		if finishReason != "tool_calls" || len(toolCalls) == 0 || passToolsForHistory {
			if len(toolCalls) > 0 && !passToolsForHistory && (finishReason == "length" || finishReason == "content_filter") {
				msg := "Antwort wurde durch das Token-Limit abgeschnitten."
				if finishReason == "content_filter" {
					msg = "Antwort wurde durch den Inhaltsfilter des Modells blockiert."
				}
				_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: msg})
				return fmt.Errorf("tool call aborted (%s)", finishReason)
			}
			if !res.streamed && finishReason == "length" && res.hasReasoning {
				msg := "Antwort wurde während der Denkphase durch das Token-Limit abgeschnitten."
				_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: msg})
				return fmt.Errorf("response truncated during reasoning phase (max_tokens reached)")
			}
			hasStreamedContent = hasStreamedContent || res.streamed
			break
		}

		maxCalls := profile.MaxToolsPerTurn
		if maxCalls <= 0 {
			maxCalls = 1
		}
		if len(toolCalls) > maxCalls {
			slog.Warn("chat tool-call cap reached", "count", len(toolCalls), "max", maxCalls)
			toolCalls = toolCalls[:maxCalls]
		}

		messages = append(messages, conversationMessage{
			Role:             "assistant",
			Content:          res.content,
			ToolCalls:        toolCalls,
			ReasoningContent: res.reasoningContent,
			ReasoningDetails: res.reasoningDetails,
		})
		for _, call := range toolCalls {
			resultText, stop, execErr := a.executeToolCall(ctx, req, call, sink, activeTools, toolPlan.Intent)
			if execErr != nil && resultText == "" {
				resultText = safeToolErrorSummary(execErr)
			}
			if stop {
				return nil
			}
			messages = append(messages, conversationMessage{
				Role:       "tool",
				Content:    truncate(resultText, resultLimit),
				ToolCallID: call.ID,
				IsError:    execErr != nil,
			})
		}

		if expandedPlan, expandedDefs := a.expandToolPlanAfterResults(toolPlan, prefs, req.IsAdmin, toolDefs, messages); len(expandedDefs) > len(toolDefs) {
			toolPlan = expandedPlan
			toolDefs = expandedDefs
			if err := sink.Send(toolLoadedEvent(req.MessageID, toolDefs, toolPlan)); err != nil {
				return err
			}
		}

		hops++
		compressOldToolResults(messages)
		if err := sink.Send(SSEEvent{
			Type: EventThinking,
			ID:   req.MessageID,
			Step: fmt.Sprintf(ThinkingHopFmt, hops, defaultMaxHops),
		}); err != nil {
			return err
		}
	}

	if !hasStreamedContent && hops > 0 {
		messages = append(messages, conversationMessage{
			Role: "user",
			Content: "Du hast Tool-Ergebnisse erhalten aber noch keine Antwort gegeben. " +
				"Fasse die Ergebnisse jetzt knapp und sachlich zusammen. Wenn keine Daten gefunden wurden, sag das kurz.",
			IsSummaryPrompt: true,
		})
		var summaryTools []llmwire.ToolDefinition
		summaryToolChoice := ""
		if len(toolDefs) > 0 && cfg.BackendType == model.LLMBackendAnthropic && conversationHasToolHistory(messages) {
			summaryTools = toolDefs
			summaryToolChoice = "none"
		}
		fit, ok := fitChatRequest(messages, summaryTools, profile, contextWindow, nil)
		if !ok {
			msg := "Chat nicht verfügbar: Anfrage passt nicht in das konfigurierte Kontextfenster."
			_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: msg})
			return fmt.Errorf("chat request exceeds configured context window")
		}
		messages = fit.Messages
		params := a.chatParams(cfg, profile, messages, fit.Tools, len(fit.Tools) > 0, summaryToolChoice, fit.MaxTokens)
		stream := streamHop(ctx, cfg, params)
		if res, err := collectLLMStream(req.MessageID, stream, sink, &usage); err != nil {
			_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: chatUnavailableMessage(err)})
			return err
		} else {
			if res.usage.TotalTokens > 0 {
				lastHopUsage = res.usage
			}
			if !res.streamed && res.finishReason == "length" && res.hasReasoning {
				msg := "Antwort wurde während der Denkphase durch das Token-Limit abgeschnitten."
				_ = sink.Send(SSEEvent{Type: EventError, ID: req.MessageID, Error: msg})
				return fmt.Errorf("response truncated during reasoning phase (max_tokens reached)")
			}
		}
	}

	done := SSEEvent{Type: EventDone, ID: req.MessageID, Sources: []string{"llm"}, Hops: hops, ContextWindow: contextWindow}
	if usage.TotalTokens > 0 {
		done.Usage = &usage
	}
	if lastHopUsage.TotalTokens > 0 {
		done.ContextUsage = &lastHopUsage
	}
	return sink.Send(done)
}

func (a *Agent) chatParams(cfg LLMConfig, profile *ModelProfile, messages []conversationMessage, tools []llmwire.ToolDefinition, allowTools bool, toolChoice string, maxTokens int) llmwire.ChatRequest {
	if maxTokens <= 0 {
		maxTokens = profile.MaxResponseTokens
	}
	params := llmwire.ChatRequest{
		Model:                    cfg.Model,
		Messages:                 toLLMMessages(messages),
		Temperature:              floatPtr(profile.Temperature),
		TopP:                     floatPtr(profile.TopP),
		MaxTokens:                intPtr(maxTokens),
		IncludeUsage:             cfg.SupportsStreamingUsage(),
		DisableParallelToolCalls: allowTools && toolChoice != "none" && cfg.SupportsParallelToolControl(),
	}
	if profile.PresencePenalty != 0 && cfg.BackendType != model.LLMBackendAnthropic {
		params.PresencePenalty = floatPtr(profile.PresencePenalty)
	}
	if allowTools && len(tools) > 0 {
		params.Tools = tools
		if toolChoice != "" {
			params.ToolChoice = toolChoice
		}
	}
	return params
}

func conversationHasToolHistory(messages []conversationMessage) bool {
	for _, msg := range messages {
		if msg.Role == "tool" || len(msg.ToolCalls) > 0 {
			return true
		}
	}
	return false
}

type errorChatStream struct {
	err error
}

func (s *errorChatStream) Next() bool                       { return false }
func (s *errorChatStream) Current() llmwire.ChatStreamEvent { return llmwire.ChatStreamEvent{} }
func (s *errorChatStream) Err() error                       { return s.err }

func effectiveContextWindow(profile *ModelProfile, cfg LLMConfig) int {
	if cfg.ContextWindow > 0 {
		window := cfg.ContextWindow
		if profile != nil && profile.HasContextTokenOverride && profile.MaxContextTokens > 0 && profile.MaxContextTokens < window {
			window = profile.MaxContextTokens
		}
		return window
	}
	if profile != nil && profile.MaxContextTokens > 0 {
		if profile.HasContextTokenOverride && profile.MaxContextTokens > defaultProfiles["large"].MaxContextTokens {
			return defaultProfiles["large"].MaxContextTokens
		}
		return profile.MaxContextTokens
	}
	return defaultContextWindow
}

func responseTokenBudget(profile *ModelProfile, contextWindow int) int {
	maxTokens := 1000
	if profile != nil && profile.MaxResponseTokens > 0 {
		maxTokens = profile.MaxResponseTokens
	}
	if contextWindow <= 0 {
		return maxTokens
	}
	capTokens := contextWindow / 4
	if capTokens < minResponseTokens {
		capTokens = minResponseTokens
	}
	if maxTokens > capTokens {
		maxTokens = capTokens
	}
	return maxTokens
}

type fittedChatRequest struct {
	Messages  []conversationMessage
	Tools     []llmwire.ToolDefinition
	MaxTokens int
}

func fitChatRequest(messages []conversationMessage, tools []llmwire.ToolDefinition, profile *ModelProfile, contextWindow int, requiredTools []string) (fittedChatRequest, bool) {
	maxTokens := responseTokenBudget(profile, contextWindow)
	if contextWindow <= 0 {
		return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, true
	}
	messages = shrinkToolResultsToContext(messages, tools, maxTokens, contextWindow)
	messages = trimConversationToContext(messages, tools, maxTokens, contextWindow)
	tools = trimToolsToContext(messages, tools, maxTokens, contextWindow, requiredTools)
	messages = trimConversationToContext(messages, tools, maxTokens, contextWindow)
	messages = shrinkToolResultsToContext(messages, tools, maxTokens, contextWindow)
	if estimatedRequestTokens(messages, tools, maxTokens) <= contextWindow {
		return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, true
	}
	baseTokens := estimatedRequestTokens(messages, tools, 0)
	available := contextWindow - baseTokens
	if available < minResponseTokens {
		return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, false
	}
	if maxTokens > available {
		maxTokens = available
	}
	if estimatedRequestTokens(messages, tools, maxTokens) > contextWindow {
		return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, false
	}
	return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, true
}

func shrinkToolResultsToContext(messages []conversationMessage, tools []llmwire.ToolDefinition, maxTokens int, contextWindow int) []conversationMessage {
	if contextWindow <= 0 || estimatedRequestTokens(messages, tools, maxTokens) <= contextWindow {
		return messages
	}
	const minKeepRunes = 200
	const suffix = "...[gekürzt]"
	out := append([]conversationMessage(nil), messages...)
	for estimatedRequestTokens(out, tools, maxTokens) > contextWindow {
		longest := -1
		for idx, msg := range out {
			if msg.Role == "tool" && len(msg.Content) > minKeepRunes+len(suffix) && (longest == -1 || len(msg.Content) > len(out[longest].Content)) {
				longest = idx
			}
		}
		if longest == -1 {
			return out
		}
		excessTokens := estimatedRequestTokens(out, tools, maxTokens) - contextWindow
		cutBytes := excessTokens*3 + minKeepRunes
		nextLen := len(out[longest].Content) - cutBytes
		if nextLen < minKeepRunes {
			nextLen = minKeepRunes
		}
		if nextLen >= len(out[longest].Content) {
			nextLen = len(out[longest].Content) / 2
		}
		nextContent := truncate(out[longest].Content, nextLen) + suffix
		if len(nextContent) >= len(out[longest].Content) {
			return out
		}
		out[longest].Content = nextContent
	}
	return out
}

func currentUserAnchorIndex(messages []conversationMessage) int {
	for i := len(messages) - 1; i >= 1; i-- {
		if messages[i].Role == "user" && !messages[i].IsSummaryPrompt {
			return i
		}
	}
	for i := len(messages) - 1; i >= 1; i-- {
		if messages[i].Role == "user" {
			return i
		}
	}
	return -1
}

func trimConversationToContext(messages []conversationMessage, tools []llmwire.ToolDefinition, maxTokens int, contextWindow int) []conversationMessage {
	if contextWindow <= 0 || len(messages) <= 2 {
		return messages
	}
	out := append([]conversationMessage(nil), messages...)
	for estimatedRequestTokens(out, tools, maxTokens) > contextWindow {
		anchorIdx := currentUserAnchorIndex(out)
		if anchorIdx <= 1 {
			break
		}
		// Remove oldest history message before the current user question atomically
		// with any paired tool results so we never leave orphaned role="tool"
		// messages or discard the active user turn.
		dropEnd := 2
		if out[1].Role == "assistant" && len(out[1].ToolCalls) > 0 {
			for dropEnd < anchorIdx && out[dropEnd].Role == "tool" {
				dropEnd++
			}
		} else if out[1].Role == "tool" {
			for dropEnd < anchorIdx && out[dropEnd].Role == "tool" {
				dropEnd++
			}
		}
		out = append(out[:1], out[dropEnd:]...)
		// Keep conversation starting with a user message right after system prompt.
		for {
			anchorIdx = currentUserAnchorIndex(out)
			if anchorIdx <= 1 || out[1].Role == "user" {
				break
			}
			nextEnd := 2
			if out[1].Role == "assistant" && len(out[1].ToolCalls) > 0 {
				for nextEnd < anchorIdx && out[nextEnd].Role == "tool" {
					nextEnd++
				}
			}
			out = append(out[:1], out[nextEnd:]...)
		}
	}
	return out
}

func trimToolsToContext(messages []conversationMessage, tools []llmwire.ToolDefinition, maxTokens int, contextWindow int, requiredTools []string) []llmwire.ToolDefinition {
	if contextWindow <= 0 || len(tools) == 0 {
		return tools
	}
	required := map[string]bool{}
	for _, name := range requiredTools {
		required[name] = true
	}
	out := append([]llmwire.ToolDefinition(nil), tools...)
	for len(out) > 0 && estimatedRequestTokens(messages, out, maxTokens) > contextWindow {
		drop := -1
		for idx := len(out) - 1; idx >= 0; idx-- {
			if !required[out[idx].Name] {
				drop = idx
				break
			}
		}
		if drop == -1 {
			return out
		}
		out = append(out[:drop], out[drop+1:]...)
	}
	return out
}

func estimatedRequestTokens(messages []conversationMessage, tools []llmwire.ToolDefinition, maxTokens int) int {
	raw, _ := json.Marshal(struct {
		Messages []llmwire.ChatMessage    `json:"messages"`
		Tools    []llmwire.ToolDefinition `json:"tools,omitempty"`
	}{
		Messages: toLLMMessages(messages),
		Tools:    tools,
	})
	total := (len(raw) + 2) / 3
	if maxTokens > 0 {
		total += maxTokens
	}
	return total
}

func shouldRequireTool(message string, domains []string, toolDefs []llmwire.ToolDefinition) bool {
	if len(toolDefs) == 0 || !dataQuestionPattern.MatchString(message) {
		return false
	}
	for _, domain := range domains {
		switch domain {
		case "activities", "health", "training", "gear", "geo", "segments", "photos", "routing", "documents":
			return true
		}
	}
	return false
}

func toolLoadedEvent(messageID string, tools []llmwire.ToolDefinition, plan ToolPlan) SSEEvent {
	loadedTools := make([]string, 0, len(tools))
	for _, def := range tools {
		loadedTools = append(loadedTools, def.Name)
	}
	expansionLevel := plan.Intent.ExpansionLevel
	return SSEEvent{
		Type:           EventToolsLoaded,
		ID:             messageID,
		Tools:          loadedTools,
		Reason:         plan.Reason,
		Intent:         plan.Intent.DebugLabel(),
		ExpansionLevel: &expansionLevel,
		OmittedTools:   omittedToolsAfterFit(plan.OmittedTools, plan.Tools, loadedTools),
	}
}

func omittedToolsAfterFit(existing []ToolOmission, planned []string, loaded []string) []ToolOmission {
	out := make([]ToolOmission, 0, len(existing)+len(planned))
	for _, name := range planned {
		if containsToolName(loaded, name) || containsOmittedTool(out, name) {
			continue
		}
		out = append(out, ToolOmission{Name: name, Reason: "context_budget"})
	}
	for _, omission := range existing {
		if !containsToolName(loaded, omission.Name) && !containsOmittedTool(out, omission.Name) {
			out = append(out, omission)
		}
	}
	return out
}

func containsOmittedTool(values []ToolOmission, want string) bool {
	for _, value := range values {
		if value.Name == want {
			return true
		}
	}
	return false
}

func (a *Agent) executeToolCall(ctx context.Context, req ChatRequest, call pendingToolCall, sink SSESink, activeTools []llmwire.ToolDefinition, intent AgentIntent) (string, bool, error) {
	args := json.RawMessage(call.Args)
	if len(strings.TrimSpace(string(args))) == 0 {
		args = json.RawMessage(`{}`)
	}
	allowedTools := toolDefinitionNames(activeTools)
	if !containsToolName(allowedTools, call.Name) {
		resultText := fmt.Sprintf("Error: tool %q was not available for this turn", call.Name)
		if err := sink.Send(SSEEvent{Type: EventToolResult, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Summary: resultText}); err != nil {
			return "", false, err
		}
		return resultText, false, fmt.Errorf("tool %q was not planned for this turn", call.Name)
	}
	var publicArgs json.RawMessage
	if gate, ok := a.tools.(interface {
		PublicToolCallArgs(toolName string, args json.RawMessage) (json.RawMessage, bool)
	}); ok {
		if sanitized, include := gate.PublicToolCallArgs(call.Name, args); include {
			publicArgs = sanitized
		}
	}
	if err := sink.Send(SSEEvent{Type: EventToolCall, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Args: publicArgs}); err != nil {
		return "", false, err
	}
	if a.tools == nil {
		return "", false, fmt.Errorf("tool runtime is not configured")
	}
	result, err := a.tools.Execute(ctx, ToolRuntimeRequest{
		UserID:       req.UserID,
		SessionID:    req.SessionID,
		MessageID:    req.MessageID,
		ToolCallID:   call.ID,
		ToolName:     call.Name,
		Args:         args,
		AllowedTools: allowedTools,
		EnforceTools: true,
		WriteIntent:  intent.WriteRequested,
		IsAdmin:      req.IsAdmin,
	}, sink)
	if result.AskUser {
		question := result.Question
		if question == "" {
			question = "Soll ich das fehlende Objekt zuerst anlegen?"
		}
		_ = sink.Send(SSEEvent{Type: EventUserQuestion, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Question: question})
		return "", true, nil
	}
	resultText := result.Summary
	if resultText == "" {
		resultText = marshalResult(result.Result)
	}
	if err != nil {
		slog.Warn("agent tool execution failed", "tool", call.Name, "error", err)
		resultText = safeToolErrorSummary(err)
	}
	if sendErr := sink.Send(SSEEvent{Type: EventToolResult, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Summary: truncate(resultText, 500)}); sendErr != nil {
		return "", false, sendErr
	}
	return resultText, false, err
}

func safeToolErrorSummary(err error) string {
	if err == nil {
		return "Error: tool execution failed"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Error: tool execution timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "Error: tool execution cancelled"
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "not available for this turn"):
		return "Error: tool is not available for this turn"
	case strings.Contains(lower, "unknown tool"):
		return "Error: unknown tool"
	case strings.Contains(lower, "admin"), strings.Contains(lower, "forbidden"), strings.Contains(lower, "permission"):
		return "Error: insufficient permissions"
	case strings.Contains(lower, "invalid"), strings.Contains(lower, "validation"), strings.Contains(lower, "schema"):
		return "Error: invalid tool arguments"
	default:
		return "Error: tool execution failed"
	}
}

func toolDefinitionNames(tools []llmwire.ToolDefinition) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}

func (a *Agent) toolDefinitions(filter []string, prefs *ChatPreferences, isAdmin bool) []llmwire.ToolDefinition {
	if a.tools == nil {
		return nil
	}
	if adminAware, ok := a.tools.(interface {
		DefinitionsForUser(filter []string, prefs *ChatPreferences, isAdmin bool) []llmwire.ToolDefinition
	}); ok {
		return adminAware.DefinitionsForUser(filter, prefs, isAdmin)
	}
	return a.tools.Definitions(filter, prefs)
}

func (a *Agent) expandToolPlanAfterResults(plan ToolPlan, prefs *ChatPreferences, isAdmin bool, currentDefs []llmwire.ToolDefinition, messages []conversationMessage) (ToolPlan, []llmwire.ToolDefinition) {
	if a.tools == nil {
		return plan, currentDefs
	}
	candidates := toolExpansionCandidates(messages)
	if len(candidates) == 0 {
		return plan, currentDefs
	}
	candidates = filterNewToolNames(candidates, plan.Tools)
	if len(candidates) == 0 {
		return plan, currentDefs
	}
	next := plan
	next.Intent.ExpansionLevel++
	additional := len(candidates)
	if additional > 4 {
		additional = 4
	}
	candidates = candidates[:additional]
	next.RequiredTools = appendUniqueToolNames(next.RequiredTools, candidates...)
	next.Tools = appendUniqueToolNames(next.Tools, candidates...)
	next.OmittedTools = removeToolOmissions(next.OmittedTools, candidates)
	defs := a.toolDefinitions(next.Tools, prefs, isAdmin)
	if len(defs) <= len(currentDefs) {
		return plan, currentDefs
	}
	return next, defs
}

func toolExpansionCandidates(messages []conversationMessage) []string {
	candidateSet := map[string]bool{}
	for idx := len(messages) - 1; idx >= 0; idx-- {
		msg := messages[idx]
		if msg.Role != "tool" {
			continue
		}
		content := strings.ToLower(msg.Content)
		needs := toolResultNeedTokens(msg.Content)
		if len(needs) == 0 && (strings.Contains(content, `"status":"not_found"`) ||
			strings.Contains(content, `"status":"insufficient_capability"`) ||
			strings.Contains(content, `"ambiguous":true`)) {
			needs = append(needs, "resolve", "context")
		}
		for _, need := range needs {
			for _, name := range expansionToolsForNeed(need) {
				candidateSet[name] = true
			}
		}
	}
	out := []string{}
	for _, name := range knownExpansionToolOrder() {
		if candidateSet[name] && !containsToolName(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func filterNewToolNames(candidates, existing []string) []string {
	out := []string{}
	for _, name := range candidates {
		if !containsToolName(existing, name) && !containsToolName(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func removeToolOmissions(values []ToolOmission, names []string) []ToolOmission {
	out := values[:0]
	for _, value := range values {
		if !containsToolName(names, value.Name) {
			out = append(out, value)
		}
	}
	return out
}

func toolResultNeedTokens(content string) []string {
	var doc map[string]any
	if err := json.Unmarshal([]byte(content), &doc); err != nil {
		return nil
	}
	out := []string{}
	add := func(value string) {
		value = strings.ToLower(strings.TrimSpace(value))
		if value != "" && !containsToolName(out, value) {
			out = append(out, value)
		}
	}
	for _, key := range []string{"status", "blocking_reason", "next_action"} {
		if raw, ok := doc[key].(string); ok {
			add(raw)
		}
	}
	switch raw := doc["needs"].(type) {
	case string:
		add(raw)
	case []any:
		for _, item := range raw {
			if value, ok := item.(string); ok {
				add(value)
			}
		}
	}
	if ambiguous, ok := doc["ambiguous"].(bool); ok && ambiguous {
		add("ambiguous")
	}
	return out
}

func expansionToolsForNeed(need string) []string {
	switch {
	case strings.Contains(need, "weather"):
		return []string{"query_weather_at_point_time", "get_agent_service_status"}
	case strings.Contains(need, "coverage"):
		return []string{"get_routing_coverage", "query_coverage", "get_agent_service_status"}
	case strings.Contains(need, "profile"):
		return []string{"list_routing_profiles"}
	case strings.Contains(need, "planning") || strings.Contains(need, "plan_route") || strings.Contains(need, "routing_planning"):
		return []string{"plan_route_between", "plan_route", "suggest_route_goal", "list_routing_profiles", "get_routing_coverage"}
	case strings.Contains(need, "route"):
		return []string{"plan_route_between", "plan_route", "suggest_route_goal"}
	case strings.Contains(need, "place") || strings.Contains(need, "geocode") || strings.Contains(need, "resolve") || strings.Contains(need, "ambiguous") || strings.Contains(need, "not_found"):
		return []string{"geocode_place", "resolve_route_place", "resolve_route_feature", "resolve_entity"}
	case strings.Contains(need, "terrain") || strings.Contains(need, "surface") || strings.Contains(need, "forest") || strings.Contains(need, "water"):
		return []string{"query_activity_terrain_summary", "query_geo_features", "search_pois_nearby", "search_trails_by_difficulty"}
	case strings.Contains(need, "rule") || strings.Contains(need, "dry_run"):
		return []string{"dry_run_rule", "resolve_entity"}
	case strings.Contains(need, "component") || strings.Contains(need, "chain_rotation") || strings.Contains(need, "rotation"):
		return []string{"find_gear", "add_gear_component", "create_chain_rotation", "query_gear_maintenance"}
	case strings.Contains(need, "sql") || strings.Contains(need, "schema") || strings.Contains(need, "database"):
		return []string{"run_sql"}
	default:
		return []string{"resolve_entity"}
	}
}

func knownExpansionToolOrder() []string {
	return []string{
		"get_agent_service_status",
		"geocode_place",
		"resolve_user_location",
		"resolve_route_place",
		"resolve_route_feature",
		"analyze_route_points",
		"get_routing_coverage",
		"query_coverage",
		"list_routing_profiles",
		"plan_route_between",
		"suggest_route_goal",
		"plan_route",
		"query_weather_at_point_time",
		"query_activity_terrain_summary",
		"query_geo_features",
		"search_pois_nearby",
		"search_trails_by_difficulty",
		"resolve_entity",
		"dry_run_rule",
		"find_gear",
		"add_gear_component",
		"create_chain_rotation",
		"query_gear_maintenance",
		"run_sql",
	}
}

func chatUnavailableMessage(err error) string {
	if err == nil {
		return "Chat nicht verfügbar: unbekannter Fehler."
	}
	if errors.Is(err, context.Canceled) {
		return "Chat abgebrochen."
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Chat nicht verfügbar: Zeitlimit überschritten."
	}
	if errors.Is(err, ErrLLMRoleDisabled) ||
		errors.Is(err, ErrLLMRoleNotApproved) ||
		errors.Is(err, ErrLLMRoleIncomplete) {
		return err.Error()
	}
	return "Chat nicht verfügbar: Das Modell oder ein Tool ist derzeit nicht erreichbar."
}

func (a *Agent) resolveLLM(ctx context.Context, userID string) (LLMConfig, error) {
	if a.llmResolver == nil {
		return LLMConfig{}, fmt.Errorf("LLM resolver is not configured")
	}
	cfg, err := a.llmResolver.Resolve(ctx, userID, "tool_agent")
	if err != nil {
		return LLMConfig{}, err
	}
	if strings.TrimSpace(cfg.BaseURL) == "" || strings.TrimSpace(cfg.Model) == "" {
		return LLMConfig{}, fmt.Errorf("LLM configuration is incomplete")
	}
	return cfg, nil
}

func (a *Agent) loadPrefs(ctx context.Context, userID string) (*ChatPreferences, error) {
	return a.preferences.LoadChatPreferences(ctx, userID)
}

func (a *Agent) skillsForDomains(domains []string) []*Skill {
	out := make([]*Skill, 0, len(domains))
	for _, domain := range domains {
		if skill := a.skills[domain]; skill != nil {
			out = append(out, skill)
		}
	}
	return out
}

type conversationMessage struct {
	Role             string
	Content          string
	ToolCallID       string
	ToolCalls        []pendingToolCall
	IsError          bool
	IsSummaryPrompt  bool
	ReasoningContent string
	ReasoningDetails json.RawMessage
}

type pendingToolCall struct {
	Index        int64
	ID           string
	Name         string
	Args         string
	ExtraContent json.RawMessage
}

func buildConversation(systemPrompt string, history []ChatHistoryMessage, message string, limit int) []conversationMessage {
	if limit <= 0 {
		limit = 10
	}
	msgs := []conversationMessage{{Role: "system", Content: systemPrompt}}
	if len(history) > limit {
		history = history[len(history)-limit:]
	}
	// Ensure conversation history after the system prompt begins with a user turn.
	for len(history) > 0 && history[0].Role != "user" {
		history = history[1:]
	}
	// Keep history turns separate until wire serialization (toLLMMessages) so
	// trimConversationToContext can drop oldest turns individually without ever
	// discarding the active user message.
	for _, item := range history {
		if item.Content == "" || (item.Role != "user" && item.Role != "assistant") {
			continue
		}
		msgs = append(msgs, conversationMessage{Role: item.Role, Content: item.Content})
	}
	msgs = append(msgs, conversationMessage{Role: "user", Content: message})
	return msgs
}

func toLLMMessages(messages []conversationMessage) []llmwire.ChatMessage {
	out := make([]llmwire.ChatMessage, 0, len(messages))
	// Coalesce consecutive same-role text-only messages (e.g. after filtering out
	// persisted error replies) at wire-serialization time so strict chat templates
	// (llama-server --jinja, Mistral, Gemma, DeepSeek, Anthropic) always see
	// alternating roles while trimConversationToContext can still drop old turns.
	appendText := func(role, content string) {
		if len(out) > 0 && out[len(out)-1].Role == role && len(out[len(out)-1].ToolCalls) == 0 {
			out[len(out)-1].Content += "\n\n" + content
			return
		}
		out = append(out, llmwire.ChatMessage{Role: role, Content: content})
	}
	for _, msg := range messages {
		switch msg.Role {
		case "system":
			out = append(out, llmwire.ChatMessage{Role: "system", Content: msg.Content})
		case "assistant":
			if len(msg.ToolCalls) > 0 {
				out = append(out, llmwire.ChatMessage{
					Role:             "assistant",
					Content:          msg.Content,
					ToolCalls:        toLLMToolCalls(msg.ToolCalls),
					ReasoningContent: msg.ReasoningContent,
					ReasoningDetails: msg.ReasoningDetails,
				})
			} else {
				appendText("assistant", msg.Content)
			}
		case "tool":
			out = append(out, llmwire.ChatMessage{
				Role:       "tool",
				Content:    msg.Content,
				ToolCallID: msg.ToolCallID,
				IsError:    msg.IsError,
			})
		default:
			appendText("user", msg.Content)
		}
	}
	return out
}

func toLLMToolCalls(calls []pendingToolCall) []llmwire.ChatToolCall {
	out := make([]llmwire.ChatToolCall, 0, len(calls))
	for _, call := range calls {
		out = append(out, llmwire.ChatToolCall{
			ID:           call.ID,
			Name:         call.Name,
			Args:         call.Args,
			ExtraContent: call.ExtraContent,
		})
	}
	return out
}

var rawToolMarkupMarkers = []string{"<tool_call>", "<function="}

type collectedStreamResult struct {
	toolCalls        []pendingToolCall
	content          string
	reasoningContent string
	hasReasoning     bool
	reasoningDetails json.RawMessage
	finishReason     string
	streamed         bool
	usage            TokenUsage
}

func collectLLMStream(messageID string, stream ChatStream, sink SSESink, usage *TokenUsage) (collectedStreamResult, error) {
	acc := llmwire.NewToolCallAccumulator(0)
	visibleContent := strings.Builder{}
	reasoningContent := strings.Builder{}
	var reasoningDetails json.RawMessage
	emittedReasoning := false
	pendingText := ""
	suppressMarkup := false
	streamed := false
	finishReason := ""
	var hopUsage TokenUsage

	emitVisible := func(chunk string) error {
		if chunk == "" {
			return nil
		}
		visibleContent.WriteString(chunk)
		streamed = true
		return sink.Send(SSEEvent{Type: EventChunk, ID: messageID, Delta: chunk})
	}

	buildResult := func(calls []pendingToolCall) collectedStreamResult {
		return collectedStreamResult{
			toolCalls:        calls,
			content:          visibleContent.String(),
			reasoningContent: reasoningContent.String(),
			hasReasoning:     emittedReasoning,
			reasoningDetails: reasoningDetails,
			finishReason:     finishReason,
			streamed:         streamed,
			usage:            hopUsage,
		}
	}

	for stream.Next() {
		event := stream.Current()
		if event.Error != nil {
			return buildResult(nil), fmt.Errorf("%s", event.Error.Message)
		}
		if event.Usage != nil {
			// Providers may emit cumulative usage on every streaming chunk or split
			// prompt/completion counts across start/delta events; track the per-hop
			// high-water mark and add to the cumulative turn total once at end.
			evTotal := event.Usage.TotalTokens
			if evTotal == 0 && (event.Usage.PromptTokens > 0 || event.Usage.CompletionTokens > 0) {
				evTotal = event.Usage.PromptTokens + event.Usage.CompletionTokens
			}
			if evTotal > 0 {
				if event.Usage.PromptTokens > hopUsage.PromptTokens {
					hopUsage.PromptTokens = event.Usage.PromptTokens
				}
				if event.Usage.CompletionTokens > hopUsage.CompletionTokens {
					hopUsage.CompletionTokens = event.Usage.CompletionTokens
				}
				if evTotal > hopUsage.TotalTokens {
					hopUsage.TotalTokens = evTotal
				}
				if sum := hopUsage.PromptTokens + hopUsage.CompletionTokens; sum > hopUsage.TotalTokens {
					hopUsage.TotalTokens = sum
				}
			}
		}
		if event.FinishReason != "" {
			finishReason = event.FinishReason
		}
		if event.ReasoningDelta != "" {
			// Only echo back reasoning_content when the provider emitted that
			// specific field (e.g. DeepSeek); avoid fabricating reasoning_content
			// from providers that stream under "reasoning" (Groq/OpenRouter/Ollama).
			if event.ReasoningField == "" || event.ReasoningField == "reasoning_content" {
				reasoningContent.WriteString(event.ReasoningDelta)
			}
			if !emittedReasoning {
				emittedReasoning = true
				if err := sink.Send(SSEEvent{Type: EventThinking, ID: messageID, Step: ThinkingReasoning}); err != nil {
					return buildResult(nil), err
				}
			}
		}
		if len(event.ReasoningDetails) > 0 && string(event.ReasoningDetails) != "null" {
			reasoningDetails = mergeReasoningDetails(reasoningDetails, event.ReasoningDetails)
		}
		for _, tc := range event.ToolCalls {
			if err := acc.Add(tc); err != nil {
				return buildResult(nil), err
			}
		}
		if event.Delta != "" && !suppressMarkup {
			pendingText += event.Delta
			if idx := firstMarkerIndex(pendingText, rawToolMarkupMarkers); idx >= 0 {
				if err := emitVisible(pendingText[:idx]); err != nil {
					return buildResult(nil), err
				}
				pendingText = ""
				suppressMarkup = true
				continue
			}
			holdback := trailingMarkerPrefixLen(pendingText, rawToolMarkupMarkers)
			flushLen := len(pendingText) - holdback
			if flushLen > 0 {
				if err := emitVisible(pendingText[:flushLen]); err != nil {
					return buildResult(nil), err
				}
				pendingText = pendingText[flushLen:]
			}
		}
	}
	if err := stream.Err(); err != nil {
		return buildResult(nil), err
	}
	if pendingText != "" && !suppressMarkup {
		if err := emitVisible(pendingText); err != nil {
			return buildResult(nil), err
		}
	}
	rawCalls := acc.Finalize()
	calls := make([]pendingToolCall, 0, len(rawCalls))
	for _, slot := range rawCalls {
		callID := slot.ID
		if callID == "" {
			callID = uuid.NewString()
		}
		calls = append(calls, pendingToolCall{
			Index:        slot.Index,
			ID:           callID,
			Name:         slot.Name,
			Args:         slot.Args,
			ExtraContent: slot.ExtraContent,
		})
	}
	if usage != nil && hopUsage.TotalTokens > 0 {
		usage.PromptTokens += hopUsage.PromptTokens
		usage.CompletionTokens += hopUsage.CompletionTokens
		usage.TotalTokens += hopUsage.TotalTokens
	}
	return buildResult(calls), nil
}

// mergeReasoningDetails merges streamed reasoning_details payloads. When both
// existing and incoming values are JSON arrays (e.g. OpenRouter streaming
// reasoning blocks across chunks), their elements are concatenated in order.
func mergeReasoningDetails(existing, incoming json.RawMessage) json.RawMessage {
	if len(existing) == 0 {
		return append(json.RawMessage(nil), incoming...)
	}
	var prevArr []json.RawMessage
	var nextArr []json.RawMessage
	if json.Unmarshal(existing, &prevArr) == nil && json.Unmarshal(incoming, &nextArr) == nil {
		combined := append(prevArr, nextArr...)
		if raw, err := json.Marshal(combined); err == nil {
			return raw
		}
	}
	return append(json.RawMessage(nil), incoming...)
}

func firstMarkerIndex(text string, markers []string) int {
	best := -1
	for _, marker := range markers {
		if idx := strings.Index(text, marker); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	return best
}

func trailingMarkerPrefixLen(text string, markers []string) int {
	best := 0
	for _, marker := range markers {
		maxLen := min(len(text), len(marker)-1)
		for n := maxLen; n > best; n-- {
			if strings.HasSuffix(text, marker[:n]) {
				best = n
				break
			}
		}
	}
	return best
}

func floatPtr(value float64) *float64 {
	return &value
}

func intPtr(value int) *int {
	return &value
}

func compressOldToolResults(messages []conversationMessage) {
	boundaries := make([]int, 0)
	for idx, msg := range messages {
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			boundaries = append(boundaries, idx)
		}
	}
	if len(boundaries) < 3 {
		return
	}
	cutoff := boundaries[len(boundaries)-2]
	const compressedSuffix = "...[komprimiert]"
	for idx := 0; idx < cutoff; idx++ {
		if messages[idx].Role == "tool" && !strings.HasSuffix(messages[idx].Content, compressedSuffix) {
			messages[idx].Content = truncate(messages[idx].Content, 400) + compressedSuffix
		}
	}
}

func marshalResult(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(raw)
}

func truncate(value string, max int) string {
	if max <= 0 || utf8.RuneCountInString(value) <= max {
		return value
	}
	count := 0
	for idx := range value {
		if count == max {
			return value[:idx]
		}
		count++
	}
	return value
}
