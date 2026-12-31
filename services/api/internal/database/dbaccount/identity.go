// Package dbaccount binds database sessions to the identity of the calling context.
package dbaccount

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// ErrCrossed is returned for a context that was bound to one account and is
// then bound to another. A function that binds itself to the account it is given
// would otherwise hand the caller the rights of that account.
var ErrCrossed = errors.New("work of one account cannot become work of another account")

// Purpose names work that is not done for one account. Each purpose has a
// database role of its own that reaches only the tables of its list.
type Purpose string

const (
	SignIn   Purpose = "signin"   // finds an account by what somebody presents
	Jobs     Purpose = "jobs"     // the queue: what is to be done, by whom, how far it is
	Compare  Purpose = "compare"  // results from the rows of several accounts
	Settings Purpose = "settings" // settings of the instance, only read
	Common   Purpose = "common"   // caches of the instance without a word about an account
	Admin    Purpose = "admin"    // administration of the instance and its accounts
	Maps     Purpose = "maps"     // the map data of the instance
	Rekey    Purpose = "rekey"    // stored secrets under a new key
	Removal  Purpose = "removal"  // what an account that is deleted has left with others
	Upkeep   Purpose = "upkeep"   // which objects of which accounts a run over the instance has to look at, only read
	Cleanup  Purpose = "cleanup"  // what has expired: tokens, limits, addresses in old records
)

// A role base leaves room for the database suffix (up to 47 bytes).
const (
	roleAccount = "skadia_account"
	roleReader  = "skadia_tool_ro"
	roleAgent   = "skadia_tool_rw"
	roleSystem  = "sk_task_"
)

type identityKey struct{}

// Restrictions survive a change of purpose. Account privileges and links do not.
type identity struct {
	base, account, link, origin string
	purpose                     Purpose
	admin, agent, readOnly      bool
	adminWork                   bool // the admin purpose of a request that RequireAdmin let through
	err                         error
}

var (
	ErrInvalid = errors.New("invalid database identity")
	linkHash   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func wanted(ctx context.Context) identity {
	i, _ := ctx.Value(identityKey{}).(identity)
	return i
}

func (i identity) replace(ctx context.Context) context.Context {
	if wanted(ctx).err != nil {
		return ctx
	}
	if i.err != nil {
		i = identity{err: i.err}
	}
	return context.WithValue(ctx, identityKey{}, i)
}

// As binds work to an account. Repeating the same binding preserves the
// request's existing rights. A rejected change stays rejected.
func As(ctx context.Context, userID string) context.Context {
	i := wanted(ctx)
	id, err := uuid.Parse(userID)
	switch {
	case err != nil || id == uuid.Nil || !strings.EqualFold(userID, id.String()):
		i.err = ErrInvalid
	case i.origin != "" && i.origin != id.String():
		i.err = ErrCrossed
	case i.account == "":
		i = identity{account: id.String(), origin: id.String(), link: i.link, agent: i.agent, readOnly: i.readOnly}
		i.setAccountRole()
	}
	return i.replace(ctx)
}

// Authenticated records the two independent decisions needed for admin access.
func Authenticated(ctx context.Context, userID string, isAdmin, allowed bool) context.Context {
	i := wanted(As(ctx, userID))
	old := wanted(ctx)
	if i.err == nil && isAdmin && allowed && old.origin != "" && !old.admin {
		i.err = ErrInvalid
	}
	i.admin = isAdmin && allowed && !i.agent && !i.readOnly
	return i.replace(ctx)
}

func (i *identity) setAccountRole() {
	switch {
	case i.readOnly:
		i.base = roleReader
	case i.agent:
		i.base = roleAgent
	default:
		i.base = roleAccount
	}
}

func (i identity) system() bool { return i.purpose != "" }

func AsGuest(ctx context.Context) context.Context {
	old := wanted(ctx)
	i := identity{origin: old.origin, agent: old.agent, readOnly: old.readOnly}
	i.setAccountRole()
	return i.replace(ctx)
}

// WithLink attaches only the digest of the presented link.
func WithLink(ctx context.Context, tokenHash string) context.Context {
	i := wanted(ctx)
	if i.base == "" || i.system() || !linkHash.MatchString(tokenHash) {
		i.err = ErrInvalid
	}
	i.link = tokenHash
	return i.replace(ctx)
}

func AsReadOnly(ctx context.Context) context.Context { return restrict(ctx, true) }
func AsAgent(ctx context.Context) context.Context    { return restrict(ctx, false) }

func restrict(ctx context.Context, read bool) context.Context {
	i := wanted(ctx)
	if i.base == "" || i.system() {
		i.err = ErrInvalid
	}
	i.readOnly = i.readOnly || read
	i.agent = i.agent || !read
	i.admin = false
	i.setAccountRole()
	return i.replace(ctx)
}

// System replaces the current rights with those of one named purpose.
func System(ctx context.Context, p Purpose) context.Context {
	old := wanted(ctx)
	i := identity{purpose: p, base: roleSystem + string(p), origin: old.origin, agent: old.agent, readOnly: old.readOnly}
	switch p {
	case Settings, Common:
	case SignIn, Jobs, Compare, Admin, Maps, Rekey, Removal, Upkeep, Cleanup:
		if old.readOnly || old.agent {
			i.err = ErrInvalid
		}
	default:
		i.err = ErrInvalid
	}
	return i.replace(ctx)
}

// Administration is the admin purpose for the request of an administrator.
// Like Authenticated it takes both decisions of the route, so that the request
// may still start admin work.
func Administration(ctx context.Context, isAdmin, allowed bool) context.Context {
	i := wanted(System(ctx, Admin))
	i.adminWork = isAdmin && allowed && !i.agent && !i.readOnly
	return i.replace(ctx)
}

// Viewer returns the account that asks, or an empty string for a guest.
// It is false for work that has no viewer.
func Viewer(ctx context.Context) (string, bool) {
	i := wanted(ctx)
	return i.account, i.base != "" && !i.login() && !i.system()
}

// AllowsAdminWork checks the route's authorization before a worker can take
// over a selection. Restricted accounts cannot inherit this permission.
func (s *Switch) AllowsAdminWork(ctx context.Context) bool {
	i := wanted(ctx)
	return !s.Enabled() || i.admin || i.adminWork
}
