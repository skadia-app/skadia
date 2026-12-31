package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// AccessSettings are the stored rights of one access to a user's data.
type AccessSettings struct {
	ReadScopes        []ReadScope
	WriteEnabled      bool
	AllowedWriteTools []string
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

// AccessLoader reads the stored rights of a user's access. It must not cache:
// a right the user takes back ends with the next call, in every process.
type AccessLoader func(ctx context.Context, userID string) (*AccessSettings, error)

// Rights loads what the access may do now. Without a readable answer nothing
// is granted.
func (l AccessLoader) Rights(ctx context.Context, userID string) AccessRights {
	if l == nil {
		return AccessRights{unavailable: true}
	}
	settings, err := l(ctx, userID)
	if err != nil || settings == nil {
		slog.Warn("assistant rights could not be loaded", "error", err)
		return AccessRights{unavailable: true}
	}
	return NewAccessRights(*settings)
}

// AccessRights are the rights in effect for one call. The zero value grants
// only ScopePublic.
type AccessRights struct {
	read         map[ReadScope]bool
	writeEnabled bool
	writeTools   map[string]bool
	unavailable  bool
}

// NewAccessRights returns the rights that follow from stored settings.
// Unknown scopes have no effect.
func NewAccessRights(settings AccessSettings) AccessRights {
	rights := AccessRights{
		read:         map[ReadScope]bool{},
		writeEnabled: settings.WriteEnabled,
		writeTools:   map[string]bool{},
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
func (r AccessRights) Unavailable() bool { return r.unavailable }

// CanRead reports whether a scope is in effect. An option needs its area.
func (r AccessRights) CanRead(scope ReadScope) bool {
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
	if r.unavailable {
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
	return !r.unavailable && len(r.DisabledAreas()) == 0
}

type accessRightsKey struct{}

// WithAccessRights hands the rights of a call to the tool that runs in ctx.
func WithAccessRights(ctx context.Context, rights AccessRights) context.Context {
	return context.WithValue(ctx, accessRightsKey{}, rights)
}

// AccessRightsFrom returns the rights of the running call. A context without
// rights grants only ScopePublic.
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

// readerUnavailableModelMessage tells the model about a ReaderUnavailableError
// in fixed words. It names no setting: the model can only pass on that the
// operator has to act and that another try changes nothing.
const readerUnavailableModelMessage = "Error: this tool cannot read the user's data, because the assistant's read access to the database is not set up in this installation. Trying again does not help; whoever runs the installation has to set it up."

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
}

func (e *AccessDeniedError) Error() string {
	switch {
	case e.Reason == ToolUnavailableRights:
		return fmt.Sprintf("the user's rights could not be loaded for tool: %s", e.Tool)
	case e.WriteDisabled:
		return fmt.Sprintf("write tool is not allowed: %s", e.Tool)
	case len(e.Areas) == 0:
		return fmt.Sprintf("no data area decides tool: %s", e.Tool)
	default:
		return fmt.Sprintf("tool %s needs switched-off data: %s", e.Tool, joinScopes(e.Areas))
	}
}

// modelMessage tells the model why the call was refused, in fixed words.
func (e *AccessDeniedError) modelMessage() string {
	switch {
	case e.Reason == ToolUnavailableRights:
		return "Error: the call was not run because the user's settings could not be loaded. This is a temporary problem; suggest to try again later."
	case len(e.Areas) > 0:
		return "Error: the call was not run because the user switched off what it needs: " + joinScopes(e.Areas) +
			". It can be switched on in the chat settings; do not claim that the data does not exist."
	default:
		return "Error: the call was not run because this change is disabled in the user's settings. It can be enabled in the chat settings."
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

// AssistantAccess loads the rights of the assistant the user talks to in the
// app. Without stored rights the defaults apply.
func AssistantAccess(db *database.DB) AccessLoader {
	return func(ctx context.Context, userID string) (*AccessSettings, error) {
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
			settings = AccessSettings{WriteEnabled: stored.WriteEnabled, AllowedWriteTools: stored.AllowedWriteTools}
			for _, scope := range stored.ReadScopes {
				settings.ReadScopes = append(settings.ReadScopes, ReadScope(scope))
			}
		}
		return &settings, nil
	}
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
