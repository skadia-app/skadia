package agent

import (
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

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
