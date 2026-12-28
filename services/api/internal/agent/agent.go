package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

type Config struct {
	DB             *database.DB
	LLMResolver    *LLMResolver
	ProfileStore   ProfileStore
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

type turnDayKey struct{}

// TurnDay returns the trusted account day. A zero day within a turn
// records a failed profile read and must never trigger another lookup.
func TurnDay(ctx context.Context) (time.Time, bool) {
	day, ok := ctx.Value(turnDayKey{}).(time.Time)
	return day, ok
}

func (a *Agent) turnContext(ctx context.Context, req ChatRequest) (context.Context, TurnContext) {
	turn := TurnContext{Locale: req.Locale, DayUnavailable: req.AccountZone == nil}
	if req.AccountZone != nil {
		turn.Today = calendar.AccountDay(a.now(), *req.AccountZone)
	}
	return context.WithValue(ctx, turnDayKey{}, turn.Today), turn
}

// Stream runs one chat turn. All mutable conversation state belongs to this call.
func (a *Agent) Stream(ctx context.Context, req ChatRequest, sink SSESink) error {
	if sink == nil {
		return fmt.Errorf("sse sink is nil")
	}

	ctx, current := a.turnContext(ctx, req)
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

	contextWindow := effectiveContextWindow(profile, cfg)
	catalog := a.toolCatalog(ctx, req.UserID, req.IsAdmin, profile)
	exposure, err := selectExposure(catalog, a.skills, profile, contextWindow, BaseSystemPrompt(*profile),
		current, a.firstStep)
	if err != nil {
		sendChatError(sink, req.MessageID, err)
		return err
	}
	exposure.preselect(buildPreselection(profile, req.PreviousTurnTools))

	if err := sink.Send(SSEEvent{Type: EventThinking, ID: req.MessageID, Code: CodeAnalyze, Step: ThinkingAnalyze}); err != nil {
		return err
	}

	trust := NewWriteTrustTurn(a.trustStore, req.UserID, req.SessionID, cfg)
	// Earlier turns can put third-party text back in front of the model.
	if a.historyHasForeignText(req.History) {
		trust.MarkForeignContent(ctx)
	}

	replay := replayOptions{Turns: profile.ReplayTurns, Allowed: exposure.replayAllowed}
	const defaultResultCharFactor = 200
	resultLimit := profile.ToolResultLimit * defaultResultCharFactor
	if resultLimit <= 0 {
		resultLimit = 1000
	}

	turn := chatTurn{
		agent: a, req: req, sink: sink, cfg: cfg, stream: a.streamChat,
		profile: profile, contextWindow: contextWindow, exposure: exposure,
		trust: trust, tools: toolTurn{limit: resultLimit},
		messages: buildConversation("", req.History, req.Message, profile.HistoryMessages, replay),
		maxHops:  maxHopsForProfile(profile), forcePending: exposure.forceFirstTool,
	}
	if turn.stream == nil {
		stream, closeClient := newTurnStream(cfg)
		defer closeClient()
		turn.stream = stream
	}
	return turn.run(ctx)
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
