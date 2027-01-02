package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// AccessRef names the access a request comes through, next to the account. The
// zero value names none, and nothing is allowed through it. There is no way
// back to the assistant from an access that is missing or unknown.
type AccessRef struct {
	kind accessKind
	id   string
}

type accessKind string

const (
	accessAssistant accessKind = "assistant"
	accessExternal  accessKind = "external"
)

// Assistant names the assistant the user talks to in the app.
func Assistant() AccessRef { return AccessRef{kind: accessAssistant} }

// ExternalAccess names the access of a program outside of Skadia by its ID.
func ExternalAccess(id string) AccessRef { return AccessRef{kind: accessExternal, id: id} }

// ExternalID is the stable session of an external access, independent of its key.
func (a AccessRef) ExternalID() string { return a.id }

// IsAssistant reports whether the request comes from the chat.
func (a AccessRef) IsAssistant() bool { return a.kind == accessAssistant }

// IsExternal reports whether the request comes from a program outside of Skadia.
func (a AccessRef) IsExternal() bool { return a.kind == accessExternal }

func (a AccessRef) String() string {
	if a.kind == accessExternal {
		return string(a.kind) + ":" + a.id
	}
	return string(a.kind)
}

// MarshalText writes the form in which a stored request keeps its access.
func (a AccessRef) MarshalText() ([]byte, error) { return []byte(a.String()), nil }

// UnmarshalText reads a stored access. What it does not know names no access.
func (a *AccessRef) UnmarshalText(text []byte) error {
	*a = AccessRef{}
	if id, ok := strings.CutPrefix(string(text), string(accessExternal)+":"); ok {
		*a = ExternalAccess(id)
	} else if string(text) == string(accessAssistant) {
		*a = Assistant()
	}
	return nil
}

// AccessSettings are the stored rights of one access to a user's data.
type AccessSettings struct {
	ReadScopes        []ReadScope
	WriteEnabled      bool
	AllowedWriteTools []string
	// WriteScopes are the areas a program outside of Skadia may change. The
	// assistant is granted single tools instead.
	WriteScopes []ReadScope
}

// DefaultAccessSettings apply to an access without stored rights: reading
// with the default scopes, no writing.
func DefaultAccessSettings() AccessSettings {
	var settings AccessSettings
	for _, scope := range readScopes {
		if scope.Default {
			settings.ReadScopes = append(settings.ReadScopes, scope.ID)
		}
	}
	return settings
}

// AccessLoader reads the stored rights of one access of a user. It must not
// cache: a right the user takes back ends with the next call, in every process.
type AccessLoader func(ctx context.Context, userID string, access AccessRef) (*AccessSettings, error)

// ErrNoAccess reports a request that names no access.
var ErrNoAccess = errors.New("the request names no access")

// Rights loads what the access may do now. An error says that there are no
// stored rights to go by: the assistant then keeps the public map data and
// service status, every other request gets nothing.
func (l AccessLoader) Rights(ctx context.Context, userID string, access AccessRef) (AccessRights, error) {
	settings, err := l.load(ctx, userID, access)
	if err == nil {
		return NewAccessRights(*settings), nil
	}
	slog.Warn("agent rights could not be loaded", "access", access.String(), "error", err)
	if access.IsAssistant() {
		return AccessRights{state: rightsPublicOnly}, err
	}
	return AccessRights{}, err
}

func (l AccessLoader) load(ctx context.Context, userID string, access AccessRef) (*AccessSettings, error) {
	if access == (AccessRef{}) {
		return nil, ErrNoAccess
	}
	if l == nil {
		return nil, errors.New("no access loader is configured")
	}
	settings, err := l(ctx, userID, access)
	if err == nil && settings == nil {
		err = errors.New("the access has no settings")
	}
	return settings, err
}

type rightsState int

const (
	// rightsNone allows nothing at all, public data included.
	rightsNone rightsState = iota
	// rightsPublicOnly is the assistant while its rights cannot be loaded.
	rightsPublicOnly
	rightsLoaded
)

// AccessRights are the rights in effect for one call. The zero value grants
// nothing.
type AccessRights struct {
	state        rightsState
	read         map[ReadScope]bool
	writeEnabled bool
	writeTools   map[string]bool
	change       map[ReadScope]bool
}

// NewAccessRights returns the rights that follow from stored settings.
// Unknown scopes have no effect.
func NewAccessRights(settings AccessSettings) AccessRights {
	rights := AccessRights{
		state:        rightsLoaded,
		read:         map[ReadScope]bool{},
		writeEnabled: settings.WriteEnabled,
		writeTools:   map[string]bool{},
		change:       map[ReadScope]bool{},
	}
	for _, scope := range settings.WriteScopes {
		rights.change[scope] = true
	}
	for _, scope := range settings.ReadScopes {
		rights.read[scope] = true
	}
	for _, name := range settings.AllowedWriteTools {
		rights.writeTools[name] = true
	}
	return rights
}

// Unavailable reports that the rights could not be loaded, which is not the
// same as the user having switched something off.
func (r AccessRights) Unavailable() bool { return r.state != rightsLoaded }

// None reports that nothing is allowed, public data included.
func (r AccessRights) None() bool { return r.state == rightsNone }

// CanRead reports whether a scope is in effect. An option needs its area.
func (r AccessRights) CanRead(scope ReadScope) bool {
	if r.None() {
		return false
	}
	if scope == ScopePublic {
		return true
	}
	for _, info := range readScopes {
		if info.ID == scope {
			return r.read[scope] && (info.Parent == "" || r.CanRead(info.Parent))
		}
	}
	return false
}

// CanWrite reports whether the user enabled a write tool.
func (r AccessRights) CanWrite(tool string) bool {
	return r.writeEnabled && r.writeTools[tool]
}

// CanChange reports whether a program outside of Skadia may change an area. It
// has to be able to read it.
func (r AccessRights) CanChange(area ReadScope) bool {
	return !r.Unavailable() && r.change[area] && r.CanRead(area)
}

// Without returns the rights with one scope taken away.
func (r AccessRights) Without(scope ReadScope) AccessRights {
	read := make(map[ReadScope]bool, len(r.read))
	for id, granted := range r.read {
		read[id] = granted && id != scope
	}
	r.read = read
	return r
}

// DisabledAreas lists the data areas the user switched off, in display order.
// It is empty when the rights could not be loaded.
func (r AccessRights) DisabledAreas() []ReadScope {
	if r.Unavailable() {
		return nil
	}
	return r.areas(false)
}

// ReadableAreas lists the data areas in effect, in display order.
func (r AccessRights) ReadableAreas() []ReadScope { return r.areas(true) }

func (r AccessRights) areas(readable bool) []ReadScope {
	var out []ReadScope
	for _, info := range readScopes {
		if info.Kind == ScopeKindArea && r.CanRead(info.ID) == readable {
			out = append(out, info.ID)
		}
	}
	return out
}

// CanReadEveryArea reports whether no data area is closed.
func (r AccessRights) CanReadEveryArea() bool {
	return !r.Unavailable() && len(r.DisabledAreas()) == 0
}

type accessKey struct{}

// WithAccess tells the tool that runs in ctx through which access it was called.
func WithAccess(ctx context.Context, access AccessRef) context.Context {
	return context.WithValue(ctx, accessKey{}, access)
}

// AccessFrom returns the access of the running call, or the zero value.
func AccessFrom(ctx context.Context) AccessRef {
	access, _ := ctx.Value(accessKey{}).(AccessRef)
	return access
}

type accessRightsKey struct{}

// WithAccessRights hands the rights of a call to the tool that runs in ctx.
func WithAccessRights(ctx context.Context, rights AccessRights) context.Context {
	return context.WithValue(ctx, accessRightsKey{}, rights)
}

// AccessRightsFrom returns the rights of the running call. A context without
// rights grants nothing.
func AccessRightsFrom(ctx context.Context) AccessRights {
	rights, _ := ctx.Value(accessRightsKey{}).(AccessRights)
	return rights
}

// ReaderUnavailableError says that a call needs the read-only database access
// of the assistant and that this installation has none. Every path that reads
// through that access returns this one type, so the caller can report it the
// same way.
type ReaderUnavailableError struct{}

func (ReaderUnavailableError) Error() string {
	return "reader_unavailable: this tool reads through the read-only database access of the assistant, which this installation has not set up (READONLY_DATABASE_URL)"
}

// readerUnavailableMessage tells the model about a ReaderUnavailableError in
// fixed words. It names no setting: the model can only pass on that the
// operator has to act and that another try changes nothing.
func readerUnavailableMessage(access AccessRef) string {
	reader := "Skadia's read access"
	if access.IsAssistant() {
		reader = "the assistant's read access"
	}
	return "Error: this tool cannot read the user's data, because " + reader + " to the database is not set up in this installation. Trying again does not help; whoever runs the installation has to set it up."
}

// FreeQueriesUnavailableError says that the database role of the free queries
// is not set up completely, so they stay off. All other tools work.
type FreeQueriesUnavailableError struct{}

func (FreeQueriesUnavailableError) Error() string {
	return "free_queries_unavailable: the database role of the free queries is not set up completely; the program does this when it starts, if its database login is a superuser"
}

// freeQueriesUnavailableModelMessage tells the model about a
// FreeQueriesUnavailableError in fixed words.
const freeQueriesUnavailableModelMessage = "Error: free database queries are not set up in this installation. Trying again does not help; whoever runs the installation finds the reason in the log of the last start. The other tools still work, so answer with them where possible."

// AccessDeniedError is the refusal of a call the rights do not allow.
type AccessDeniedError struct {
	Tool string
	// Reason is ToolUnavailableDisabledByUser or ToolUnavailableRights.
	Reason string
	// Areas are the scopes the call needs and may not read.
	Areas []ReadScope
	// WriteDisabled says that the user did not enable this write tool, or
	// one it depends on.
	WriteDisabled bool
	// ChangeArea is the area a program outside of Skadia would have to be
	// allowed to change. Without one the change does not exist for it.
	ChangeArea ReadScope
}

func (e *AccessDeniedError) Error() string {
	switch {
	case e.Reason == ToolUnavailableRights:
		return fmt.Sprintf("the user's rights could not be loaded for tool: %s", e.Tool)
	case e.ChangeArea != "":
		return fmt.Sprintf("tool %s changes an area that is closed to it: %s", e.Tool, e.ChangeArea)
	case e.WriteDisabled:
		return fmt.Sprintf("write tool is not allowed: %s", e.Tool)
	case len(e.Areas) == 0:
		return fmt.Sprintf("no data area decides tool: %s", e.Tool)
	default:
		return fmt.Sprintf("tool %s needs switched-off data: %s", e.Tool, joinScopes(e.Areas))
	}
}

// explain says in fixed words why the call was refused. What the user can do
// about it depends on the access: each one is set up in its own place.
func (e *AccessDeniedError) explain(access AccessRef) (ToolReason, string) {
	assistant := access.IsAssistant()
	switch {
	case e.Reason == ToolUnavailableRights && assistant:
		return ReasonRightsUnavailable, "Error: the call was not run because the user's settings could not be loaded. This is a temporary problem; suggest to try again later."
	case e.Reason == ToolUnavailableRights:
		return ReasonRightsUnavailable, "Error: the call was not run because the rights of this access could not be loaded. If trying again later does not help, the user can check in Skadia whether the access still exists."
	case e.ChangeArea != "" && !assistant:
		text := "Error: nothing was changed, because this access may not change this area: " + string(e.ChangeArea) + "."
		if len(e.Areas) > 0 {
			text += " It also needs to read: " + joinScopes(e.Areas) + "."
		}
		return ReasonAreaDisabled, text + " The user can allow it in Skadia in the settings of this access."
	case e.WriteDisabled && !assistant:
		// First, so that nobody opens an area for a change that stays closed.
		return ReasonToolUnavailable, "Error: the call was not run because this access cannot make this change. Trying again does not help."
	case len(e.Areas) > 0 && assistant:
		return ReasonAreaDisabled, "Error: the call was not run because the user switched off what it needs: " + joinScopes(e.Areas) +
			". It can be switched on in the chat settings; do not claim that the data does not exist."
	case len(e.Areas) > 0:
		return ReasonAreaDisabled, "Error: the call was not run because this access may not read what it needs: " + joinScopes(e.Areas) +
			". The user can allow it in Skadia in the settings of this access; do not claim that the data does not exist."
	case assistant:
		return ReasonAreaDisabled, "Error: the call was not run because this change is disabled in the user's settings. It can be enabled in the chat settings."
	default:
		return ReasonToolUnavailable, "Error: the call was not run because this access cannot use the tool. Trying again does not help."
	}
}

func joinScopes(scopes []ReadScope) string {
	names := make([]string, len(scopes))
	for i, scope := range scopes {
		names[i] = string(scope)
	}
	return strings.Join(names, ", ")
}

type accessTxKey struct{}

// ReadAccessIn lets the rights of a call be read within tx. It is for the
// last check of a write that already holds a connection: waiting for a second
// one of the same pool could block forever.
func ReadAccessIn(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, accessTxKey{}, tx)
}

// StoredAccess loads the rights from the database. The defaults apply only to
// the assistant without stored rights. Every other access is looked up by
// account, ID and kind, so the ID of the assistant is not found here.
func StoredAccess(db *database.DB) AccessLoader {
	return func(ctx context.Context, userID string, access AccessRef) (*AccessSettings, error) {
		switch access.kind {
		case accessAssistant:
			return assistantSettings(ctx, db, userID)
		case accessExternal:
			return externalSettings(ctx, db, userID, access.id)
		}
		return nil, ErrNoAccess
	}
}

func assistantSettings(ctx context.Context, db *database.DB, userID string) (*AccessSettings, error) {
	var stored *database.AgentAccess
	var err error
	if tx, ok := ctx.Value(accessTxKey{}).(pgx.Tx); ok {
		stored, err = database.AssistantAccessTx(ctx, tx, userID)
	} else {
		stored, err = db.GetAssistantAccess(ctx, userID)
	}
	if err != nil {
		return nil, err
	}
	settings := DefaultAccessSettings()
	if stored != nil {
		settings = AccessSettings{ReadScopes: storedScopes(stored.ReadScopes), WriteEnabled: stored.WriteEnabled, AllowedWriteTools: stored.AllowedWriteTools}
	}
	return &settings, nil
}

// externalSettings never grants the write tools of the assistant: an external
// access has areas it may change instead.
func externalSettings(ctx context.Context, db *database.DB, userID, id string) (*AccessSettings, error) {
	if uuid.Validate(id) != nil {
		return nil, database.ErrAccessNotFound
	}
	var stored *database.ExternalAccess
	var err error
	if tx, ok := ctx.Value(accessTxKey{}).(pgx.Tx); ok {
		stored, err = database.ExternalAccessTx(ctx, tx, userID, id)
	} else {
		stored, err = db.GetExternalAccess(ctx, userID, id)
	}
	if err != nil {
		return nil, err
	}
	settings := externalAccessSettings(stored)
	return &settings, nil
}

func externalAccessSettings(stored *database.ExternalAccess) AccessSettings {
	return AccessSettings{ReadScopes: storedScopes(stored.ReadScopes), WriteScopes: storedScopes(stored.WriteScopes)}
}

func storedScopes(names []string) []ReadScope {
	scopes := make([]ReadScope, len(names))
	for i, name := range names {
		scopes[i] = ReadScope(name)
	}
	return scopes
}

// ExternalWriteInfo describes a change a program outside of Skadia can make.
type ExternalWriteInfo struct {
	Name string
	// Area is the one the user lets the program change.
	Area ReadScope
	// RequiresAreas are all areas that must be readable, in display order.
	RequiresAreas        []ReadScope
	Approval             string
	RequiredCapabilities []string
}

// WriteToolInfo describes a write tool for the settings of an access.
type WriteToolInfo struct {
	Name string
	// Area is the group in the settings.
	Area ReadScope
	// RequiresAreas are all areas that must be readable for the tool to
	// work, in display order.
	RequiresAreas        []ReadScope
	Destructive          bool
	RequiresAdmin        bool
	RequiredCapabilities []string
}
