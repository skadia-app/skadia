package agent

import (
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// historyTools supplies definitions to backends that require them to accept
// past tool calls, even when the current request forbids new calls.
func (t *chatTurn) historyTools() []llmwire.ToolDefinition {
	if t.cfg.BackendType == model.LLMBackendAnthropic && conversationHasToolHistory(t.messages) {
		return t.exposure.historyDefs()
	}
	return nil
}

func (t *chatTurn) stepRequest(toolsAllowed, routing bool) (llmwire.ChatRequest, error) {
	exposure := t.exposure
	offer := func() []llmwire.ToolDefinition {
		if routing {
			return exposure.choiceDefs()
		}
		if toolsAllowed {
			if defs := exposure.activeDefs(); len(defs) > 0 {
				return defs
			}
		}
		return t.historyTools()
	}
	t.messages[0] = exposure.systemMessage()
	// Keep the routing offer fixed, including tools carried over for follow-ups.
	var adjustable *exposureState
	if toolsAllowed && !routing {
		adjustable = exposure
	}
	fit, ok := fitRequest(t.messages, t.profile, t.contextWindow, offer, adjustable)
	if !ok {
		sendChatError(t.sink, t.req.MessageID, ErrContextWindowExceeded)
		return llmwire.ChatRequest{}, ErrContextWindowExceeded
	}
	t.messages = fit.Messages
	historyOnly := len(fit.Tools) > 0 && (!toolsAllowed || exposure.answerWithoutTools)
	if !historyOnly {
		if err := t.reportOffer(fit.Tools, routing); err != nil {
			return llmwire.ChatRequest{}, err
		}
	}

	choice := ""
	switch {
	case historyOnly:
		choice = "none"
	case routing:
		choice = "required"
	default:
		if t.forcePending && len(fit.Tools) > 0 {
			choice = "required"
		}
		t.forcePending = false
	}

	// Only the results that survived fitting are evidence for this response.
	t.reads = assessReads(t.messages)
	params := fit.chatParams(t.cfg, t.profile, choice)
	storeFirstProjections(t.sink, t.messages)
	return params, nil
}

func (t *chatTurn) reportOffer(tools []llmwire.ToolDefinition, routing bool) error {
	// A choice step offering only the two meta tools has nothing to report.
	if len(tools) == 0 || routing && len(tools) <= 2 {
		return nil
	}
	key := t.exposure.mode + "|" + strings.Join(toolDefinitionNames(tools), ",")
	if key == t.lastOffer {
		return nil
	}
	t.lastOffer = key
	return t.sink.Send(t.exposure.toolsLoadedEvent(t.req.MessageID, tools))
}

func (fit fittedChatRequest) chatParams(cfg LLMConfig, profile *ModelProfile, toolChoice string) llmwire.ChatRequest {
	maxTokens := fit.MaxTokens
	if maxTokens <= 0 {
		maxTokens = profile.MaxResponseTokens
	}
	params := llmwire.ChatRequest{
		Model:        cfg.Model,
		Messages:     toLLMMessages(fit.Messages),
		Temperature:  new(profile.Temperature),
		TopP:         new(profile.TopP),
		MaxTokens:    new(maxTokens),
		IncludeUsage: cfg.SupportsStreamingUsage(),
		// Parallel tool calls are only switched off when the profile allows a
		// single registry call per step; otherwise calls over the limit get a
		// not_executed result.
		DisableParallelToolCalls: len(fit.Tools) > 0 && toolChoice != "none" && profile.MaxToolsPerTurn <= 1 && cfg.SupportsParallelToolControl(),
		// Tool definitions and the fixed system part form a stable prefix;
		// backends with explicit cache breakpoints mark it.
		PromptCache: true,
	}
	if profile.PresencePenalty != 0 && cfg.BackendType != model.LLMBackendAnthropic {
		params.PresencePenalty = new(profile.PresencePenalty)
	}
	if len(fit.Tools) > 0 {
		params.Tools = fit.Tools
		params.ToolChoice = toolChoice
	}
	return params
}
