package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
)

// Confirmation sources stored in agent_confirmations.source and
// agent_audit_log.confirmation_source.
const (
	ConfirmSourceUser        = "user"
	ConfirmSourceDeclined    = "declined"
	ConfirmSourceCancelled   = "cancelled"
	ConfirmSourceTimeout     = "timeout"
	ConfirmSourceAutoSingle  = "auto_single"
	ConfirmSourceAutoAll     = "auto_all"
	ConfirmSourceAutoSession = "auto_session"
)

// IsAutoConfirmSource reports whether source is one of the automatic
// confirmation sources.
func IsAutoConfirmSource(source string) bool {
	switch source {
	case ConfirmSourceAutoSingle, ConfirmSourceAutoAll, ConfirmSourceAutoSession:
		return true
	}
	return false
}

// Reasons why a write asks although a trust level could apply. The first
// three are also reported by the settings API.
const (
	// AutoConfirmModelNotTrusted: the current model has no level and the
	// session has no grant for it.
	AutoConfirmModelNotTrusted = "model_not_trusted"
	// AutoConfirmInstanceLimit: the instance cap lowers the level to ask.
	AutoConfirmInstanceLimit = "instance_limit"
	// AutoConfirmForeignContent: third-party text reached the model in this
	// session.
	AutoConfirmForeignContent = "foreign_content"
	// AutoConfirmChoiceStep: the write was called in the tool-choice step.
	AutoConfirmChoiceStep = "choice_step"
	// AutoConfirmMessageLimit: the turn already ran MaxAutoConfirmsPerMessage
	// writes without a click.
	AutoConfirmMessageLimit = "message_limit"
	// AutoConfirmNotSingleObject: auto_single applies only to a write on
	// exactly one object that neither deletes nor acts broadly.
	AutoConfirmNotSingleObject = "not_single_object"
	// AutoConfirmObjectLimit: the object count is unknown or above
	// MaxAutoConfirmObjects.
	AutoConfirmObjectLimit = "object_limit"
	// AutoConfirmSensitiveAction requires an explicit confirmation for this write.
	AutoConfirmSensitiveAction = "sensitive_action"
	// AutoConfirmUnavailable: the trust state could not be read.
	AutoConfirmUnavailable = "unavailable"
)

const (
	// MaxAutoConfirmsPerMessage is the number of writes one user message may
	// run without a click; the next one asks.
	MaxAutoConfirmsPerMessage = 5
	// MaxAutoConfirmObjects is the largest object count a write may touch
	// without a click.
	MaxAutoConfirmObjects = 25
)

// singleObject reports whether the write may run under auto_single.
func (w WriteImpact) singleObject() bool {
	return !w.Destructive && !w.Broad && w.ObjectsKnown && w.Objects == 1
}

// AutoConfirmDecision is the outcome of WriteTrustTurn.Decide.
type AutoConfirmDecision struct {
	// Auto is true when the write may run without a click.
	Auto bool
	// Source is the confirmation source of an automatic confirmation.
	Source string
	// Reason says why the write asks; empty when Auto is true.
	Reason string
	// SessionGrantOffer is true when granting auto_single for this session
	// would let writes like this one run without a click.
	SessionGrantOffer bool
	// ModelIdentityHash is the identity hash of the turn's tool model, the
	// model a session grant would name. Empty when the turn has no trust
	// store or the identity could not be derived.
	ModelIdentityHash string
}

// ForeignTextClassifier is implemented by tool runtimes that can tell
// whether a tool result carries third-party text. A runtime without it
// counts every registry tool result as third-party text.
type ForeignTextClassifier interface {
	// cleared says that the result was stored as free of such text. It can
	// only narrow tools whose result decides.
	ResultHasForeignText(toolName string, args json.RawMessage, cleared bool) bool
}

// WriteTrustTurn holds the write-trust state of one turn (one user message).
// All stored state is read again for every decision; the turn itself only
// counts automatic confirmations and remembers third-party text it saw.
type WriteTrustTurn struct {
	store       TrustStore
	userID      string
	sessionID   string
	identity    ModelIdentity
	identityErr error

	mu             sync.Mutex
	autoCount      int
	foreignSeen    bool
	earlierUnknown bool
}

// NewWriteTrustTurn returns the trust state of a turn for the resolved tool
// model cfg. A nil store yields a turn that always asks.
func NewWriteTrustTurn(store TrustStore, userID, sessionID string, cfg LLMConfig) *WriteTrustTurn {
	identity, err := ModelIdentityFor(cfg)
	return &WriteTrustTurn{store: store, userID: userID, sessionID: sessionID, identity: identity, identityErr: err}
}

// MarkForeignContent records that third-party text reached the model. The
// turn asks from now on even when the stored mark cannot be written.
func (t *WriteTrustTurn) MarkForeignContent(ctx context.Context) {
	if t == nil {
		return
	}
	t.mu.Lock()
	already := t.foreignSeen
	t.foreignSeen = true
	t.mu.Unlock()
	if already || t.store == nil {
		return
	}
	if err := t.store.MarkForeignContentSeen(ctx, t.userID, t.sessionID); err != nil {
		slog.Warn("chat write trust: marking foreign content failed", "error", err)
	}
}

// EarlierTurnsUnknown records that the earlier turns could not be checked. This
// turn asks then; the next one checks again.
func (t *WriteTrustTurn) EarlierTurnsUnknown() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.earlierUnknown = true
}

func (t *WriteTrustTurn) earlierTurnsUnknown() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.earlierUnknown
}

// ForeignContentSeen reports whether this turn passed third-party text to
// the model.
func (t *WriteTrustTurn) ForeignContentSeen() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.foreignSeen
}

// Decide returns whether a prepared write may run without a click. It fails
// closed: any error reading the trust state asks. An automatic decision
// counts against MaxAutoConfirmsPerMessage.
func (t *WriteTrustTurn) Decide(ctx context.Context, choiceStep bool, impact WriteImpact) AutoConfirmDecision {
	if t == nil || t.store == nil || t.identityErr != nil {
		return AutoConfirmDecision{Reason: AutoConfirmUnavailable}
	}
	ask := func(reason string) AutoConfirmDecision {
		return AutoConfirmDecision{Reason: reason, ModelIdentityHash: t.identity.Hash}
	}
	if impact.RequireManualConfirm {
		return ask(AutoConfirmSensitiveAction)
	}
	session, err := t.store.SessionState(ctx, t.userID, t.sessionID)
	if err != nil || t.earlierTurnsUnknown() {
		return ask(AutoConfirmUnavailable)
	}
	modelLevel, err := t.store.ModelLevel(ctx, t.userID, t.identity.Hash)
	if err != nil {
		return ask(AutoConfirmUnavailable)
	}
	capLevel, err := t.store.MaxAutoConfirmLevel(ctx)
	if err != nil {
		return ask(AutoConfirmUnavailable)
	}
	foreign := t.ForeignContentSeen() || session.ForeignContentSeenAt != nil

	level, source, reason := EffectiveTrustLevel(modelLevel, session.AutoConfirmIdentity == t.identity.Hash, capLevel)
	if level == TrustAsk {
		d := ask(reason)
		d.SessionGrantOffer = impact.singleObject() && capLevel.rank() >= TrustAutoSingle.rank() && !foreign
		return d
	}
	// Third-party text blocks automation for the rest of the session, so it
	// is reported before the per-call reasons.
	if foreign {
		return ask(AutoConfirmForeignContent)
	}
	if choiceStep {
		return ask(AutoConfirmChoiceStep)
	}
	switch level {
	case TrustAutoSingle:
		if !impact.singleObject() {
			return ask(AutoConfirmNotSingleObject)
		}
	case TrustAutoAll:
		if !impact.ObjectsKnown || impact.Objects > MaxAutoConfirmObjects {
			return ask(AutoConfirmObjectLimit)
		}
	default:
		return ask(AutoConfirmUnavailable)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.autoCount >= MaxAutoConfirmsPerMessage {
		return ask(AutoConfirmMessageLimit)
	}
	t.autoCount++
	return AutoConfirmDecision{Auto: true, Source: source, ModelIdentityHash: t.identity.Hash}
}

// EffectiveTrustLevel combines a model's stored level, a session grant for
// that model and the instance cap. The session grant gives auto_single and
// never more, and only when the cap allows auto_single. It returns the
// effective level, the confirmation source an automatic confirmation would
// carry, and the reason when the level is ask.
func EffectiveTrustLevel(modelLevel TrustLevel, sessionGrant bool, capLevel TrustLevel) (TrustLevel, string, string) {
	modelEff := MinTrustLevel(modelLevel, capLevel)
	sessionEff := TrustAsk
	if sessionGrant {
		sessionEff = MinTrustLevel(TrustAutoSingle, capLevel)
	}
	switch {
	case modelEff != TrustAsk && modelEff.rank() >= sessionEff.rank():
		return modelEff, string(modelEff), ""
	case sessionEff != TrustAsk:
		return sessionEff, ConfirmSourceAutoSession, ""
	case modelLevel.rank() == TrustAsk.rank() && !sessionGrant:
		return TrustAsk, "", AutoConfirmModelNotTrusted
	default:
		return TrustAsk, "", AutoConfirmInstanceLimit
	}
}
