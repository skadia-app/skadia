package tools

import (
	"context"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// grantedAccess is an access with the default rights and the named write
// tools enabled.
func grantedAccess(writes ...string) agent.AccessLoader {
	return accessWith(defaultSettings(writes...))
}

func defaultSettings(writes ...string) agent.AccessSettings {
	settings := agent.DefaultAccessSettings()
	settings.WriteEnabled = len(writes) > 0
	settings.AllowedWriteTools = writes
	return settings
}

func defaultRights(writes ...string) agent.AccessRights {
	return agent.NewAccessRights(defaultSettings(writes...))
}

// changing are the default rights of a program outside of Skadia that may also
// change areas.
func changing(areas ...agent.ReadScope) agent.AccessSettings {
	settings := defaultSettings()
	settings.WriteScopes = areas
	return settings
}

func accessWith(settings agent.AccessSettings) agent.AccessLoader {
	return func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) { return &settings, nil }
}

// reading gives a direct call of an executor the rights the gateway would
// put there: the default scopes and the extra ones.
func reading(ctx context.Context, extra ...agent.ReadScope) context.Context {
	settings := agent.DefaultAccessSettings()
	settings.ReadScopes = append(settings.ReadScopes, extra...)
	return agent.WithAccessRights(ctx, agent.NewAccessRights(settings))
}

func offers(catalog agent.ToolCatalog, name string) bool {
	return slices.ContainsFunc(catalog.Visible, func(info agent.ToolInfo) bool { return info.Name == name })
}

// registerWorking registers a tool together with the tools it depends on:
// without them it is never allowed.
func registerWorking(reg *Registry, tool *Tool) {
	reg.Register(tool)
	real := catalogTestRegistry()
	for _, name := range real.RequiresClosure(tool.Name) {
		if _, ok := reg.Get(name); !ok {
			dep, _ := real.Get(name)
			reg.Register(dep)
		}
	}
}
