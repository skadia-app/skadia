package dbaccount

import (
	"context"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

const (
	a      = "00000000-0000-4000-9000-00000000000a"
	b      = "00000000-0000-4000-9000-00000000000b"
	digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestWorkOfOneAccountStaysThere(t *testing.T) {
	ctx := t.Context()
	own := WithLink(Authenticated(ctx, a, true, true), digest)
	if got := wanted(As(own, strings.ToUpper(a))); got.account != a || !got.admin || got.link != digest {
		t.Fatalf("same account: %+v", got)
	}
	crossed := As(own, b)
	for name, c := range map[string]context.Context{
		"direct": crossed, "again": As(crossed, a), "guest": AsGuest(crossed), "purpose": System(crossed, Jobs),
		"via guest": As(AsGuest(own), b), "via purpose": As(System(own, Admin), b),
	} {
		t.Run(name, func(t *testing.T) {
			if wanted(c).err != ErrCrossed {
				t.Error("account change accepted")
			}
		})
	}
	for name, c := range map[string]context.Context{
		"empty": As(ctx, ""), "malformed": As(ctx, "bad"), "wrapped": As(ctx, "x"+a+"x"), "nil": As(ctx, "00000000-0000-0000-0000-000000000000"),
		"link": WithLink(own, "plain"), "unknown": System(own, "unknown"), "admin": Authenticated(Authenticated(ctx, a, true, false), a, true, true),
		"admin via purpose": Authenticated(System(As(ctx, a), Jobs), a, true, true),
	} {
		t.Run(name, func(t *testing.T) {
			if wanted(c).err != ErrInvalid {
				t.Error("invalid identity accepted")
			}
		})
	}
	if i := wanted(As(WithLink(AsGuest(ctx), digest), b)); i.account != b || i.link != digest {
		t.Error("link lost")
	}
	for name, c := range map[string]context.Context{"non-admin": Authenticated(ctx, b, false, true), "restricted": Authenticated(ctx, b, true, false), "new guest": As(AsGuest(ctx), b), "new purpose": As(System(ctx, Admin), b)} {
		t.Run(name, func(t *testing.T) {
			if got := wanted(c); got != (identity{base: roleAccount, account: b, origin: b}) {
				t.Errorf("replacement: %+v", got)
			}
		})
	}
	guest := AsGuest(own)
	if id, ok := Viewer(guest); !ok || id != "" || wanted(guest).link != "" || wanted(guest).admin {
		t.Error("guest kept account privileges")
	}
	if _, ok := Viewer(System(own, Jobs)); ok {
		t.Error("purpose has a viewer")
	}
}

func TestAgentRestrictions(t *testing.T) {
	own := Authenticated(t.Context(), a, true, true)
	agent := AsAgent(own)
	read := AsReadOnly(agent)
	if i := wanted(agent); i.base != roleAgent || i.admin {
		t.Fatal("agent has ordinary account rights")
	}
	for name, c := range map[string]context.Context{"agent": AsAgent(read), "auth": Authenticated(read, a, true, false), "purpose": As(System(read, Common), a), "guest": As(AsGuest(read), a), "detached": context.WithoutCancel(read)} {
		t.Run(name, func(t *testing.T) {
			if i := wanted(c); i.base != roleReader || !i.agent || !i.readOnly || i.admin {
				t.Errorf("restriction lost: %+v", i)
			}
		})
	}
	if i := wanted(As(System(agent, Common), a)); i.base != roleAgent || i.admin {
		t.Error("purpose lost agent restriction")
	}
	for _, p := range []Purpose{SignIn, Jobs, Compare, Settings, Common, Admin, Maps, Rekey, Removal, Upkeep, Cleanup} {
		t.Run(string(p), func(t *testing.T) {
			i := wanted(System(own, p))
			if i.err != nil || i.purpose != p || i.base != roleSystem+string(p) || len(dbrole.ForDatabase(i.base, strings.Repeat("x", 46))) > 63 {
				t.Errorf("purpose %s: %+v", p, i)
			}
			allowed := p == Settings || p == Common
			if (wanted(System(read, p)).err == nil) != allowed || (wanted(System(agent, p)).err == nil) != allowed {
				t.Errorf("agent purpose %s", p)
			}
		})
	}
}

func TestAdminWorkNeedsTheAdministratorOfTheRequest(t *testing.T) {
	ctx := t.Context()
	own, manage := Authenticated(ctx, a, true, true), Administration(ctx, true, true)
	if i := wanted(manage); i != (identity{base: roleSystem + "admin", purpose: Admin, adminWork: true}) {
		t.Errorf("administration: %+v", i)
	}
	for name, c := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"administrator":                {own, true},
		"administration":               {manage, true},
		"restricted":                   {Authenticated(ctx, a, true, false), false},
		"restricted administration":    {Administration(ctx, true, false), false},
		"administration of an account": {Administration(ctx, false, true), false},
		"administration of an agent":   {Administration(AsAgent(own), true, true), false},
		"account of administration":    {As(manage, b), false},
		"other purpose":                {System(manage, Jobs), false},
		"admin purpose alone":          {System(own, Admin), false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := NewSwitch(Strict).AllowsAdminWork(c.ctx); got != c.want {
				t.Errorf("allowed %v, want %v", got, c.want)
			}
		})
	}
}
