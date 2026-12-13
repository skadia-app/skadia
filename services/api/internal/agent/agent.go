package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	// defaultMaxHops is used when the profile sets no round limit.
	defaultMaxHops          = 5
	defaultResultCharFactor = 200
	defaultContextWindow    = 8000
	minResponseTokens       = 256
)

type Config struct {
	DB             *database.DB
	LLMResolver    *LLMResolver
	ProfileStore   ProfileStore
	Preferences    *PreferenceLoader
	Skills         map[string]*Skill
	Tools          ToolRuntime
	DefaultProfile string
	StreamChat     ChatStreamFunc
	// FirstStep is the first-step policy of index and domains mode
	// (FirstStepNone, FirstStepTool, FirstStepRoute); "" uses the default.
	// Other values than the default are used to measure the policies.
	FirstStep string
	// Now returns the current time for the turn context; nil uses time.Now.
	Now func() time.Time
	// TrustStore holds write-trust levels; nil makes every write ask.
	TrustStore TrustStore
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
	firstStep      string
	now            func() time.Time
	trustStore     TrustStore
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
		firstStep:      normalizeFirstStep(cfg.FirstStep),
		now:            cfg.Now,
		trustStore:     cfg.TrustStore,
	}
	if a.now == nil {
		a.now = time.Now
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
		sendChatError(sink, req.MessageID, ErrChatProfileDisabled)
		return ErrChatProfileDisabled
	}

	cfg, err := a.resolveLLM(ctx, req.UserID)
	if err != nil {
		sendChatError(sink, req.MessageID, err)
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

	contextWindow := effectiveContextWindow(profile, cfg)
	exposure, err := selectExposure(a.toolCatalog(ctx, prefs, req.IsAdmin, profile), a.skills, profile, contextWindow, BaseSystemPrompt(*profile), TurnContext{Today: a.now(), Locale: req.Locale}, a.firstStep)
	if err != nil {
		sendChatError(sink, req.MessageID, err)
		return err
	}
	exposure.preselect(buildPreselection(profile, req.PreviousTurnTools))

	if err := sink.Send(SSEEvent{Type: EventThinking, ID: req.MessageID, Code: CodeAnalyze, Step: ThinkingAnalyze}); err != nil {
		return err
	}

	trust := NewWriteTrustTurn(a.trustStore, req.UserID, req.SessionID, cfg)
	// Earlier turns of the history (and the tool results replayed from them)
	// put their tool results in front of the model again.
	if a.historyHasForeignText(req.History) {
		trust.MarkForeignContent(ctx)
	}

	// The system message is set from the exposure before every step.
	messages := buildConversation("", req.History, req.Message, profile.HistoryMessages, replayOptions{Turns: profile.ReplayTurns, Allowed: exposure.replayAllowed})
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
	maxHops := maxHopsForProfile(profile)
	hops := 0
	metaSteps := 0
	// routePending: the next call is the tool-choice step. forcePending: the
	// next call over the whole offer requires a tool call.
	routePending := exposure.routeFirst
	forcePending := exposure.forceFirstTool
	lastOffer := ""
	stopReason := ""
	for hops < maxHops {
		// The last round offers no tools, so the model has to answer.
		toolsAllowed := hops < maxHops-1
		routing := routePending && toolsAllowed && !exposure.answerWithoutTools
		routePending = false
		offer := func() []llmwire.ToolDefinition {
			if routing {
				return exposure.choiceDefs()
			}
			if toolsAllowed {
				if defs := exposure.activeDefs(); len(defs) > 0 {
					return defs
				}
			}
			if cfg.BackendType == model.LLMBackendAnthropic && conversationHasToolHistory(messages) {
				return exposure.historyDefs()
			}
			return nil
		}
		messages[0] = exposure.systemMessage()
		// The choice step's offer does not hold the loaded tools, so evicting
		// them would not shrink the request.
		fit, ok := fitExposedRequest(messages, exposure, offer, toolsAllowed && !routing, profile, contextWindow)
		if !ok {
			sendChatError(sink, req.MessageID, ErrContextWindowExceeded)
			return ErrContextWindowExceeded
		}
		messages = fit.Messages
		activeTools := fit.Tools
		passToolsForHistory := len(activeTools) > 0 && (!toolsAllowed || exposure.answerWithoutTools)
		// A tool-choice step with only the meta tools is not reported; the
		// offer is reported once it holds tools.
		if !passToolsForHistory && len(activeTools) > 0 && (!routing || len(activeTools) > 2) {
			if key := exposure.mode + "|" + strings.Join(toolDefinitionNames(activeTools), ","); key != lastOffer {
				lastOffer = key
				if err := sink.Send(exposure.toolsLoadedEvent(req.MessageID, activeTools)); err != nil {
					return err
				}
			}
		}
		toolChoice := ""
		if passToolsForHistory {
			toolChoice = "none"
		} else if routing {
			toolChoice = "required"
		} else if forcePending && len(activeTools) > 0 {
			toolChoice = "required"
			forcePending = false
		} else {
			forcePending = false
		}
		params := a.chatParams(cfg, profile, messages, activeTools, len(activeTools) > 0, toolChoice, fit.MaxTokens)
		stream := streamHop(ctx, cfg, params)

		res, err := collectLLMStream(req.MessageID, stream, sink, &usage)
		if err != nil {
			sendChatError(sink, req.MessageID, err)
			return err
		}
		if res.usage.TotalTokens > 0 {
			lastHopUsage = res.usage
		}
		toolCalls := res.toolCalls
		finishReason := res.finishReason
		// Calls returned in a step that offered no callable tools (last
		// round, after answer_without_tools, or nothing offered) are not run.
		ignoreCalls := passToolsForHistory || len(activeTools) == 0
		if len(toolCalls) > 0 && !ignoreCalls && (finishReason == "" || finishReason == "stop") {
			finishReason = "tool_calls"
		}
		if finishReason != "tool_calls" || len(toolCalls) == 0 || ignoreCalls {
			if len(toolCalls) > 0 && !ignoreCalls && (finishReason == "length" || finishReason == "content_filter") {
				cause := ErrTruncatedMaxTokens
				if finishReason == "content_filter" {
					cause = ErrContentFiltered
				}
				sendChatError(sink, req.MessageID, cause)
				return fmt.Errorf("tool call aborted (%s): %w", finishReason, cause)
			}
			if !res.streamed && finishReason == "length" && res.hasReasoning {
				sendChatError(sink, req.MessageID, ErrTruncatedReasoning)
				return ErrTruncatedReasoning
			}
			hasStreamedContent = hasStreamedContent || res.streamed
			stopReason = StopReasonCompleted
			// The tool-free last round is only reached when the step before
			// still called tools, so the answer may be cut short even if the
			// model would have stopped there; the note errs on that side.
			if !toolsAllowed {
				stopReason = StopReasonHopLimit
			}
			break
		}

		// Every call keeps its place in the assistant message and gets a
		// result, so call/result pairs stay complete. Calls run in the
		// delivered order; registry calls over the per-step limit are
		// answered with notExecutedToolResult instead of running.
		overLimit := registryCallsOverLimit(toolCalls, profile.MaxToolsPerTurn)
		messages = append(messages, conversationMessage{
			Role:             "assistant",
			Content:          res.content,
			ToolCalls:        toolCalls,
			ReasoningContent: res.reasoningContent,
			ReasoningDetails: res.reasoningDetails,
		})
		executedRegistryTool := false
		// Read tools for a resolved entity are loaded after the step, so
		// loading them cannot evict a tool a later call of the step uses.
		var entityLoads [][2]string
		exposure.choosing = routing
		for idx, call := range toolCalls {
			if content, isMeta, isErr := exposure.handleMetaCall(call); isMeta {
				messages = append(messages, conversationMessage{Role: "tool", Content: content, ToolCallID: call.ID, IsError: isErr, IsMeta: true})
				continue
			}
			if overLimit[idx] {
				if err := a.reportNotExecutedToolCall(req, call, hops+1, sink, exposure); err != nil {
					return err
				}
				messages = append(messages, conversationMessage{Role: "tool", Content: notExecutedToolResult, ToolCallID: call.ID})
				continue
			}
			executedRegistryTool = true
			resultText, stop, execErr := a.executeToolCall(ctx, req, call, hops+1, sink, exposure, trust)
			if execErr != nil && resultText == "" {
				resultText = safeToolErrorSummary(execErr)
			}
			if stop {
				exposure.choosing = false
				return nil
			}
			exposure.markCalled(call.Name)
			if call.Name == "resolve_entity" && execErr == nil {
				entityLoads = append(entityLoads, [2]string{call.Args, resultText})
			}
			messages = append(messages, conversationMessage{
				Role:       "tool",
				Content:    truncate(resultText, resultLimit),
				ToolCallID: call.ID,
				IsError:    execErr != nil,
			})
		}

		exposure.choosing = false
		for _, load := range entityLoads {
			exposure.loadForEntity(load[0], load[1])
		}
		// A choice step that already ran a tool was the required first call.
		if routing && executedRegistryTool {
			forcePending = false
		}

		// Steps with only load_tools or answer_without_tools do not count as a
		// step; their number is bounded by the load_tools limit.
		if !executedRegistryTool && metaSteps < maxMetaStepsPerTurn {
			metaSteps++
			continue
		}
		hops++
		compressOldToolResults(messages)
		if err := sink.Send(SSEEvent{
			Type:   EventThinking,
			ID:     req.MessageID,
			Code:   CodeHop,
			Params: map[string]any{ParamHopN: hops, ParamHopMax: maxHops},
			Step:   fmt.Sprintf(ThinkingHopFmt, hops, maxHops),
		}); err != nil {
			return err
		}
	}
	if stopReason == "" {
		// The loop ran out of rounds: the model returned tool calls even in
		// the last round.
		stopReason = StopReasonHopLimit
	}

	if !hasStreamedContent && hops > 0 {
		messages = append(messages, conversationMessage{
			Role: "user",
			Content: "You received tool results but have not answered yet. " +
				"Summarize the results now, briefly and factually, in the language of the user's last message. If no data was found, say so briefly.",
			IsSummaryPrompt: true,
		})
		var summaryTools []llmwire.ToolDefinition
		summaryToolChoice := ""
		if cfg.BackendType == model.LLMBackendAnthropic && conversationHasToolHistory(messages) {
			summaryTools = exposure.historyDefs()
			summaryToolChoice = "none"
		}
		fit, ok := fitChatRequest(messages, summaryTools, profile, contextWindow)
		if !ok {
			sendChatError(sink, req.MessageID, ErrContextWindowExceeded)
			return ErrContextWindowExceeded
		}
		messages = fit.Messages
		params := a.chatParams(cfg, profile, messages, fit.Tools, len(fit.Tools) > 0, summaryToolChoice, fit.MaxTokens)
		stream := streamHop(ctx, cfg, params)
		if res, err := collectLLMStream(req.MessageID, stream, sink, &usage); err != nil {
			sendChatError(sink, req.MessageID, err)
			return err
		} else {
			if res.usage.TotalTokens > 0 {
				lastHopUsage = res.usage
			}
			if !res.streamed && res.finishReason == "length" && res.hasReasoning {
				sendChatError(sink, req.MessageID, ErrTruncatedReasoning)
				return ErrTruncatedReasoning
			}
		}
	}

	done := SSEEvent{Type: EventDone, ID: req.MessageID, Sources: []string{"llm"}, Hops: hops, StopReason: stopReason, ContextWindow: contextWindow}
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
		Model:        cfg.Model,
		Messages:     toLLMMessages(messages),
		Temperature:  floatPtr(profile.Temperature),
		TopP:         floatPtr(profile.TopP),
		MaxTokens:    intPtr(maxTokens),
		IncludeUsage: cfg.SupportsStreamingUsage(),
		// Parallel tool calls are only switched off when the profile allows a
		// single registry call per step; otherwise calls over the limit get a
		// not_executed result.
		DisableParallelToolCalls: allowTools && toolChoice != "none" && profile.MaxToolsPerTurn <= 1 && cfg.SupportsParallelToolControl(),
		// Tool definitions and the fixed system part form a stable prefix;
		// backends with explicit cache breakpoints mark it.
		PromptCache: true,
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

// fitChatRequest fits a request with a fixed tool list (the summary step).
func fitChatRequest(messages []conversationMessage, tools []llmwire.ToolDefinition, profile *ModelProfile, contextWindow int) (fittedChatRequest, bool) {
	maxTokens := responseTokenBudget(profile, contextWindow)
	if contextWindow <= 0 {
		return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, true
	}
	messages = trimReplayToContext(messages, tools, maxTokens, contextWindow)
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
	const suffix = "...[truncated]"
	out := append([]conversationMessage(nil), messages...)
	for estimatedRequestTokens(out, tools, maxTokens) > contextWindow {
		longest := -1
		for idx, msg := range out {
			if msg.Role == "tool" && !msg.IsMeta && len(msg.Content) > minKeepRunes+len(suffix) && (longest == -1 || len(msg.Content) > len(out[longest].Content)) {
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

// executeToolCall runs a registry tool. Only tools of the current offer are
// executable; a visible tool that is not loaded gets a hint to load it.
// step numbers the turn's steps with registry calls from 1; it is stored
// with the call for replay.
func (a *Agent) executeToolCall(ctx context.Context, req ChatRequest, call pendingToolCall, step int, sink SSESink, exposure *exposureState, trust *WriteTrustTurn) (string, bool, error) {
	args := json.RawMessage(call.Args)
	if len(strings.TrimSpace(string(args))) == 0 {
		args = json.RawMessage(`{}`)
	}
	allowedTools := exposure.allowedNames()
	if !slices.Contains(allowedTools, call.Name) {
		resultText := exposure.notLoadedMessage(call.Name)
		event := SSEEvent{Type: EventToolResult, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Summary: resultText, ToolStep: step, NotExecuted: true}
		if exposure.replayAllowed(call.Name) {
			event.ModelArgs, event.ModelResult = args, resultText
		}
		if err := sink.Send(event); err != nil {
			return "", false, err
		}
		return resultText, false, fmt.Errorf("tool %q was not available for this turn", call.Name)
	}
	replay := exposure.replayAllowed(call.Name)
	callEvent := SSEEvent{Type: EventToolCall, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Args: a.publicToolCallArgs(call.Name, args), ToolStep: step}
	if replay {
		callEvent.ModelArgs = args
	}
	if err := sink.Send(callEvent); err != nil {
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
		IsAdmin:      req.IsAdmin,
		ChoiceStep:   exposure.choosing,
		WriteTrust:   trust,
	}, sink)
	// The call reached the runtime: whatever it returns, an error included,
	// can carry third-party text. Mark it before the result goes to the
	// model and before any later write of this turn is decided.
	if a.resultHasForeignText(call.Name, args) {
		trust.MarkForeignContent(ctx)
	}
	if result.AskUser {
		question := result.Question
		if question == "" {
			question = "Should I create the missing item first?"
		}
		_ = sink.Send(SSEEvent{
			Type:       EventUserQuestion,
			ID:         req.MessageID,
			ToolCallID: call.ID,
			Tool:       call.Name,
			Code:       result.QuestionCode,
			Params:     result.QuestionParams,
			Question:   question,
		})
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
	resultEvent := SSEEvent{Type: EventToolResult, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Summary: truncate(resultText, 500), ToolStep: step}
	if replay {
		resultEvent.ModelResult = condenseForReplay(resultText)
	}
	if sendErr := sink.Send(resultEvent); sendErr != nil {
		return "", false, sendErr
	}
	return resultText, false, err
}

// resultHasForeignText reports whether a registry tool result can carry
// third-party text. Without a classifying runtime every result counts.
func (a *Agent) resultHasForeignText(toolName string, args json.RawMessage) bool {
	if isMetaTool(toolName) {
		return false
	}
	classifier, ok := a.tools.(ForeignTextClassifier)
	if !ok {
		return true
	}
	return classifier.ResultHasForeignText(toolName, args)
}

// historyHasForeignText reports whether a stored tool call of the history
// can have put third-party text in front of the model. Calls stored as not
// executed are skipped; every other stored call counts, an error result
// included, like a live call (see executeToolCall).
// ToolCalls already holds every stored call; ToolSteps is scanned as well
// as a fail-closed safety net (see ChatHistoryMessage).
func (a *Agent) historyHasForeignText(history []ChatHistoryMessage) bool {
	for _, item := range history {
		for _, call := range item.ToolCalls {
			if !call.NotExecuted && a.resultHasForeignText(call.Tool, call.Args) {
				return true
			}
		}
		for _, step := range item.ToolSteps {
			for _, call := range step {
				if !call.NotExecuted && a.resultHasForeignText(call.Tool, call.Args) {
					return true
				}
			}
		}
	}
	return false
}

// notExecutedToolResult is the tool result of a registry call over the
// per-step limit. The model may call the tool again in the next step.
const notExecutedToolResult = `{"status":"not_executed","reason":"per_step_limit"}`

// maxHopsForProfile returns the round limit of a turn.
func maxHopsForProfile(profile *ModelProfile) int {
	if profile == nil || profile.MaxHops <= 0 {
		return defaultMaxHops
	}
	return profile.MaxHops
}

// registryCallsOverLimit marks, in delivered order, the registry tool calls
// of a step after the first maxCalls. Meta tool calls are never marked and do
// not count towards the limit.
func registryCallsOverLimit(calls []pendingToolCall, maxCalls int) []bool {
	if maxCalls <= 0 {
		maxCalls = 1
	}
	over := make([]bool, len(calls))
	registry := 0
	skipped := 0
	for idx, call := range calls {
		if isMetaTool(call.Name) {
			continue
		}
		if registry >= maxCalls {
			over[idx] = true
			skipped++
			continue
		}
		registry++
	}
	if skipped > 0 {
		slog.Info("chat tool calls over the per-step limit", "count", len(calls), "max", maxCalls, "not_executed", skipped)
	}
	return over
}

// publicToolCallArgs returns the arguments of a call that may be shown to the
// user, or nil.
func (a *Agent) publicToolCallArgs(name string, args json.RawMessage) json.RawMessage {
	if gate, ok := a.tools.(interface {
		PublicToolCallArgs(toolName string, args json.RawMessage) (json.RawMessage, bool)
	}); ok {
		if sanitized, include := gate.PublicToolCallArgs(name, args); include {
			return sanitized
		}
	}
	return nil
}

// reportNotExecutedToolCall sends the call and its not_executed result like a
// regular tool call, so it shows in the chat and in the stored history.
func (a *Agent) reportNotExecutedToolCall(req ChatRequest, call pendingToolCall, step int, sink SSESink, exposure *exposureState) error {
	args := json.RawMessage(call.Args)
	if len(strings.TrimSpace(string(args))) == 0 {
		args = json.RawMessage(`{}`)
	}
	callEvent := SSEEvent{Type: EventToolCall, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Args: a.publicToolCallArgs(call.Name, args), ToolStep: step}
	resultEvent := SSEEvent{Type: EventToolResult, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, Summary: notExecutedToolResult, ToolStep: step, NotExecuted: true}
	if exposure.replayAllowed(call.Name) {
		callEvent.ModelArgs = args
		resultEvent.ModelResult = notExecutedToolResult
	}
	if err := sink.Send(callEvent); err != nil {
		return err
	}
	return sink.Send(resultEvent)
}

// fitExposedRequest fits a request into the context window. It trims, in
// order, the history, then unprotected loaded tools (when adjustOffer), then
// tool results of the running turn. In full mode tools are never removed;
// when trimming the history is not enough, the turn continues in index mode.
func fitExposedRequest(messages []conversationMessage, exposure *exposureState, offer func() []llmwire.ToolDefinition, adjustOffer bool, profile *ModelProfile, contextWindow int) (fittedChatRequest, bool) {
	maxTokens := responseTokenBudget(profile, contextWindow)
	if contextWindow <= 0 {
		return fittedChatRequest{Messages: messages, Tools: offer(), MaxTokens: maxTokens}, true
	}
	over := func() bool { return estimatedRequestTokens(messages, offer(), maxTokens) > contextWindow }
	messages = trimReplayToContext(messages, offer(), maxTokens, contextWindow)
	messages = trimConversationToContext(messages, offer(), maxTokens, contextWindow)
	if adjustOffer && over() && exposure.mode == ExposureFull {
		exposure.switchToIndex()
		messages[0] = exposure.systemMessage()
		messages = trimConversationToContext(messages, offer(), maxTokens, contextWindow)
	}
	for adjustOffer && over() {
		if _, ok := exposure.evictOne(); !ok {
			break
		}
	}
	tools := offer()
	messages = shrinkToolResultsToContext(messages, tools, maxTokens, contextWindow)
	if estimatedRequestTokens(messages, tools, maxTokens) <= contextWindow {
		return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, true
	}
	available := contextWindow - estimatedRequestTokens(messages, tools, 0)
	if available < minResponseTokens {
		return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, false
	}
	if maxTokens > available {
		maxTokens = available
	}
	return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, true
}

// toolCatalog describes the tools visible to the user in this turn, with the
// tool schemas as the model sees them.
func (a *Agent) toolCatalog(ctx context.Context, prefs *ChatPreferences, isAdmin bool, profile *ModelProfile) ToolCatalog {
	return withModelFacingSchemas(a.registryToolCatalog(ctx, prefs, isAdmin, profile))
}

func (a *Agent) registryToolCatalog(ctx context.Context, prefs *ChatPreferences, isAdmin bool, profile *ModelProfile) ToolCatalog {
	req := ToolCatalogRequest{Prefs: prefs, IsAdmin: isAdmin, SQLEnabled: profileAllowsSQL(profile)}
	if provider, ok := a.tools.(ToolCatalogProvider); ok {
		return provider.ToolCatalog(ctx, req)
	}
	catalog := ToolCatalog{Unavailable: map[string]string{}, Areas: []ToolArea{{Name: "other", Description: "Tools"}}}
	for _, def := range a.toolDefinitions(nil, prefs, isAdmin) {
		if def.Name == "run_sql" && !req.SQLEnabled {
			catalog.Unavailable[def.Name] = ToolUnavailableDisabledByUser
			continue
		}
		catalog.Visible = append(catalog.Visible, ToolInfo{Name: def.Name, Area: "other", Summary: truncate(def.Description, 90), Definition: def})
	}
	slices.SortFunc(catalog.Visible, func(x, y ToolInfo) int { return strings.Compare(x.Name, y.Name) })
	return catalog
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

func (a *Agent) resolveLLM(ctx context.Context, userID string) (LLMConfig, error) {
	if a.llmResolver == nil {
		return LLMConfig{}, fmt.Errorf("LLM resolver is not configured")
	}
	cfg, err := a.llmResolver.Resolve(ctx, userID, "tool_agent")
	if err != nil {
		return LLMConfig{}, err
	}
	if strings.TrimSpace(cfg.BaseURL) == "" || strings.TrimSpace(cfg.Model) == "" {
		return LLMConfig{}, fmt.Errorf("LLM configuration is incomplete: %w", ErrLLMRoleIncomplete)
	}
	return cfg, nil
}

func (a *Agent) loadPrefs(ctx context.Context, userID string) (*ChatPreferences, error) {
	return a.preferences.LoadChatPreferences(ctx, userID)
}

type conversationMessage struct {
	Role    string
	Content string
	// SystemSuffix is, for the system message, the variable part of the
	// system prompt; Content is then the fixed part.
	SystemSuffix    string
	ToolCallID      string
	ToolCalls       []pendingToolCall
	IsError         bool
	IsSummaryPrompt bool
	// IsMeta marks results of load_tools and answer_without_tools; they are
	// neither truncated nor compressed.
	IsMeta bool
	// IsReplay marks tool call/result pairs replayed from earlier turns.
	// They are already condensed and are trimmed first when space runs out.
	IsReplay         bool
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

func buildConversation(systemPrompt string, history []ChatHistoryMessage, message string, limit int, replay replayOptions) []conversationMessage {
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
	// The stored tool steps of the last replay.Turns assistant turns are
	// replayed before the turn's answer.
	replayFrom := len(history)
	for idx, remaining := len(history)-1, replay.Turns; idx >= 0 && remaining > 0; idx-- {
		if history[idx].Role == "assistant" {
			replayFrom = idx
			remaining--
		}
	}
	// Keep history turns separate until wire serialization (toLLMMessages) so
	// trimConversationToContext can drop oldest turns individually without ever
	// discarding the active user message.
	for idx, item := range history {
		if item.Content == "" || (item.Role != "user" && item.Role != "assistant") {
			continue
		}
		if item.Role == "assistant" && idx >= replayFrom {
			msgs = append(msgs, replayedSteps(idx, item.ToolSteps, replay.Allowed)...)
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
			// The fixed part leads, so it is a stable prefix for caching.
			out = append(out, llmwire.ChatMessage{
				Role:            "system",
				Content:         joinSystemPrompt(msg.Content, msg.SystemSuffix),
				StablePrefixLen: len(msg.Content),
			})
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
	uniqueModelCallIDs(out)
	return out
}

// The model pairs results by ID. The stream loop and replay both place
// results directly after their calls in delivery order. Rename collisions
// only in the wire copy, leaving execution, confirmations and audit intact.
func uniqueModelCallIDs(messages []llmwire.ChatMessage) {
	used := make(map[string]bool)
	for _, msg := range messages {
		for _, call := range msg.ToolCalls {
			used[call.ID] = false // Reserve original IDs, even in later steps.
		}
	}
	next := 0
	for i, msg := range messages {
		for j := range msg.ToolCalls {
			call := &msg.ToolCalls[j]
			if !used[call.ID] {
				used[call.ID] = true
				continue
			}
			k := i + 1 + j
			if k >= len(messages) || messages[k].Role != "tool" || messages[k].ToolCallID != call.ID {
				continue
			}
			for {
				next++
				id := fmt.Sprintf("call_%d", next)
				if _, reserved := used[id]; reserved {
					continue
				}
				used[id] = true
				call.ID, messages[k].ToolCallID = id, id
				break
			}
		}
	}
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
			return buildResult(nil), llmwire.NewUpstreamStreamError("chat", event.Error)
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
				if event.Usage.CachedPromptTokens > hopUsage.CachedPromptTokens {
					hopUsage.CachedPromptTokens = event.Usage.CachedPromptTokens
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
				if err := sink.Send(SSEEvent{Type: EventThinking, ID: messageID, Code: CodeReasoning, Step: ThinkingReasoning}); err != nil {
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
		usage.CachedPromptTokens += hopUsage.CachedPromptTokens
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
	// Only steps of the running turn count; replayed pairs are condensed.
	boundaries := make([]int, 0)
	for idx, msg := range messages {
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 && !msg.IsReplay {
			boundaries = append(boundaries, idx)
		}
	}
	if len(boundaries) < 3 {
		return
	}
	cutoff := boundaries[len(boundaries)-2]
	const compressedSuffix = "...[compressed]"
	for idx := 0; idx < cutoff; idx++ {
		if messages[idx].Role == "tool" && !messages[idx].IsMeta && !messages[idx].IsReplay && !strings.HasSuffix(messages[idx].Content, compressedSuffix) {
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
