package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
)

func TestToolDefinitionsFilterMissingCapabilities(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "core_read",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Core read",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Permission:  PermissionRead,
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			return map[string]string{"status": "ok"}, nil
		},
	})
	reg.Register(&Tool{
		Name:                 "search_photos_by_content",
		Group:                GroupDocumentsPhotos,
		Rights:               rightsIn(agent.ScopePhotos),
		ForeignText:          ForeignTextExternal,
		Description:          "Photo embeddings",
		InputSchema:          json.RawMessage(`{"type":"object"}`),
		Permission:           PermissionRead,
		RequiredCapabilities: []string{capabilities.KeyPhotoEmbeddings},
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			return map[string]string{"status": "ok"}, nil
		},
	})

	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess("create_routing_profile_variant"), CapabilityProvider: coreCapabilitiesForTest}))
	catalog := runtime.ToolCatalog(t.Context(), agent.ToolCatalogRequest{})

	if offers(catalog, "search_photos_by_content") {
		t.Fatalf("missing-capability tool is offered")
	}
	if !offers(catalog, "core_read") {
		t.Fatalf("core tool is not offered")
	}
}

func TestToolRuntimeRejectsMissingCapabilityExecution(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:                 "search_photos_by_content",
		Group:                GroupDocumentsPhotos,
		Rights:               rightsIn(agent.ScopePhotos),
		ForeignText:          ForeignTextExternal,
		Description:          "Photo embeddings",
		InputSchema:          json.RawMessage(`{"type":"object"}`),
		Permission:           PermissionRead,
		RequiredCapabilities: []string{capabilities.KeyPhotoEmbeddings},
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			return map[string]string{"status": "ok"}, nil
		},
	})
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess("create_routing_profile_variant"), CapabilityProvider: coreCapabilitiesForTest}))

	_, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
		UserID:     "user-1",
		SessionID:  "session-1",
		ToolCallID: "call-1",
		ToolName:   "search_photos_by_content",
		Args:       json.RawMessage(`{}`),
	}, nil)
	var featureErr FeatureUnavailableError
	if !errors.As(err, &featureErr) {
		t.Fatalf("Execute err = %v, want FeatureUnavailableError", err)
	}
	if featureErr.Capability != capabilities.KeyPhotoEmbeddings || featureErr.Reason != capabilities.ReasonCoreProfile {
		t.Fatalf("FeatureUnavailableError = %#v", featureErr)
	}
}

func TestRoutePreviewToolsRequireRoutingAndBRouterCapabilities(t *testing.T) {
	reg := NewRegistry()
	RegisterRouteTools(reg)
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess("create_routing_profile_variant"), CapabilityProvider: routingUnavailableCapabilitiesForTest}))

	catalog := runtime.ToolCatalog(t.Context(), agent.ToolCatalogRequest{})
	for _, name := range []string{"plan_route", "plan_route_between"} {
		if offers(catalog, name) {
			t.Fatalf("%s is offered without available routing/BRouter", name)
		}
		_, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{
			UserID:     "user-1",
			SessionID:  "session-1",
			ToolCallID: "call-" + name,
			ToolName:   name,
			Args:       json.RawMessage(`{}`),
		}, nil)
		var featureErr FeatureUnavailableError
		if !errors.As(err, &featureErr) {
			t.Fatalf("Execute(%s) err = %v, want FeatureUnavailableError", name, err)
		}
		if featureErr.Capability != capabilities.KeyRouting && featureErr.Capability != capabilities.KeyBRouter {
			t.Fatalf("Execute(%s) unavailable capability = %q, want routing or brouter", name, featureErr.Capability)
		}
	}
}

func TestRoutePreviewToolsAllowBadRouterOnlyRouting(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess("create_routing_profile_variant"), CapabilityProvider: badRouterOnlyCapabilitiesForTest}))

	catalog := runtime.ToolCatalog(t.Context(), agent.ToolCatalogRequest{})
	for _, name := range []string{"list_routing_profiles", "plan_route", "plan_route_between"} {
		if !offers(catalog, name) {
			t.Fatalf("%s missing for BadRouter-only routing", name)
		}
	}
}

func TestRoutingProfileVariantWriteToolRequiresRoutingCapability(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess("create_routing_profile_variant"), CapabilityProvider: routingUnavailableCapabilitiesForTest}))

	catalog := runtime.ToolCatalog(t.Context(), agent.ToolCatalogRequest{})
	if got := catalog.Unavailable["create_routing_profile_variant"]; got != agent.ToolUnavailableCapabilityUnavailable {
		t.Fatalf("create_routing_profile_variant without routing capability: reason %q", got)
	}
}

func coreCapabilitiesForTest(context.Context) capabilities.Capabilities {
	return capabilities.BuildFromRuntime(capabilities.DetectInput{
		DeploymentProfile: "core",
		StorageMode:       "local",
		StorageBackend:    "local",
	}, capabilities.RuntimeProbeState{BRouter: true})
}

func routingUnavailableCapabilitiesForTest(context.Context) capabilities.Capabilities {
	return capabilities.BuildFromRuntime(capabilities.DetectInput{
		DeploymentProfile: "core",
		StorageMode:       "local",
		StorageBackend:    "local",
	}, capabilities.RuntimeProbeState{})
}

func badRouterOnlyCapabilitiesForTest(context.Context) capabilities.Capabilities {
	return capabilities.BuildFromRuntime(capabilities.DetectInput{
		DeploymentProfile: "full",
		StorageMode:       "local",
		StorageBackend:    "local",
	}, capabilities.RuntimeProbeState{
		BadRouterTiles:    true,
		BadRouterProfiles: true,
	})
}
