package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	// defaultMaxHops is used when the profile sets no round limit.
	defaultMaxHops          = 5
	defaultResultCharFactor = 200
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
		stream, closeClient := newTurnStream(cfg)
		defer closeClient()
		streamHop = stream
	}

	var usage TokenUsage
	var lastHopUsage TokenUsage
	hasStreamedContent := false
	var preface bool
	turn := toolTurn{limit: resultLimit}
	var reads readAssessment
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
		// Keep the routing offer fixed, including tools carried over for follow-ups.
		var adjustable *exposureState
		if toolsAllowed && !routing {
			adjustable = exposure
		}
		fit, ok := fitRequest(messages, profile, contextWindow, offer, adjustable)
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
		reads = assessReads(messages)
		params := a.chatParams(cfg, profile, messages, activeTools, len(activeTools) > 0, toolChoice, fit.MaxTokens)
		storeFirstProjections(sink, messages)
		stream := streamHop(ctx, cfg, params)

		res, err := collectStream(req.MessageID, stream, sink, &usage, reads.status == "failed")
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
		preface = preface || res.streamed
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
			msg, raw, err := a.executeToolCall(ctx, req, call, hops+1, sink, exposure, trust, &turn, overLimit[idx])
			if err != nil {
				return err
			}
			if msg.Role == "" {
				exposure.choosing = false
				return nil
			}
			if !overLimit[idx] {
				executedRegistryTool = true
				exposure.markCalled(call.Name)
				if call.Name == "resolve_entity" && !msg.IsError {
					entityLoads = append(entityLoads, [2]string{call.Args, raw})
				}
			}
			messages = append(messages, msg)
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

	if !hasStreamedContent && hops > 0 && reads.status != "failed" {
		messages = append(messages, conversationMessage{
			Role: "user",
			Content: "You received tool results but have not answered yet. " +
				"Summarize the results now, briefly and factually, in the language of the user's last message. Only successful empty queries mean no matches. Identify failures, missing details and open questions separately.",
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
		reads = assessReads(messages)
		if reads.status != "failed" {
			params := a.chatParams(cfg, profile, messages, fit.Tools, len(fit.Tools) > 0, summaryToolChoice, fit.MaxTokens)
			stream := streamHop(ctx, cfg, params)
			if res, err := collectStream(req.MessageID, stream, sink, &usage, reads.status == "failed"); err != nil {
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
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := SSEEvent{
		Type: EventDone, ID: req.MessageID, Sources: []string{"llm"},
		ReadStatus: reads.status, AuxiliaryRead: reads.auxiliary,
		Hops: hops, StopReason: stopReason, ContextWindow: contextWindow,
	}
	if reads.status == "failed" {
		done.Code, done.CodeText = CodeReadFailed, "I could not check the data just now."
		if reads.declined {
			done.Code, done.CodeText = CodeReadDeclined, "I left the requested data unchecked because you declined the query."
		}
		delta := done.CodeText
		if preface {
			delta = "\n\n" + delta
		}
		if err := sink.Send(SSEEvent{Type: EventChunk, ID: req.MessageID, Delta: delta}); err != nil {
			return err
		}
	}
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
		Temperature:  new(profile.Temperature),
		TopP:         new(profile.TopP),
		MaxTokens:    new(maxTokens),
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
		params.PresencePenalty = new(profile.PresencePenalty)
	}
	if allowTools && len(tools) > 0 {
		params.Tools = tools
		if toolChoice != "" {
			params.ToolChoice = toolChoice
		}
	}
	return params
}

// maxHopsForProfile returns the round limit of a turn.
func maxHopsForProfile(profile *ModelProfile) int {
	if profile == nil || profile.MaxHops <= 0 {
		return defaultMaxHops
	}
	return profile.MaxHops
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
