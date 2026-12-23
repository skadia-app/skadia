package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestAllowsModelOverrideRequiresMatchingAPIBaseHost(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &systemModel,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusPassed,
		EvalReport: map[string]any{
			"identity": map[string]any{
				"role":          LLMRoleToolAgent,
				"backend_type":  "llama_server",
				"api_base_host": "llm-a.example.test",
				"model_name":    systemModel,
				"suite_id":      LLMEvalSuiteID,
				"suite_hash":    LLMEvalSuiteHash,
			},
			"model_evals": []any{
				map[string]any{
					"role":          LLMRoleToolAgent,
					"backend_type":  "llama_server",
					"api_base_host": "llm-b.example.test",
					"model_name":    "user-model",
					"status":        LLMEvalStatusPassed,
					"suite_id":      LLMEvalSuiteID,
					"suite_hash":    LLMEvalSuiteHash,
				},
			}},
	}

	if cfg.AllowsModelOverride("user-model") {
		t.Fatal("AllowsModelOverride accepted eval record from a different api_base_host")
	}
}

func TestAllowsModelOverrideAcceptsPersistedEvalReportRecord(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &systemModel,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusPassed,
		EvalReport: map[string]any{
			"identity": map[string]any{
				"role":          LLMRoleToolAgent,
				"backend_type":  "llama_server",
				"api_base_host": "llm-a.example.test",
				"model_name":    systemModel,
				"suite_id":      LLMEvalSuiteID,
				"suite_hash":    LLMEvalSuiteHash,
			},
			"model_evals": []any{
				map[string]any{
					"status": LLMEvalStatusPassed,
					"identity": map[string]any{
						"role":          LLMRoleToolAgent,
						"backend_type":  "llama_server",
						"api_base_host": "llm-a.example.test",
						"model_name":    "user-model",
						"suite_id":      LLMEvalSuiteID,
						"suite_hash":    LLMEvalSuiteHash,
					},
				},
			}},
	}

	if !cfg.AllowsModelOverride("user-model") {
		t.Fatal("AllowsModelOverride rejected persisted eval report model_evals record")
	}
}

func TestEvalGatePassedRejectsStaleIdentity(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &systemModel,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusPassed,
		EvalReport: map[string]any{"identity": map[string]any{
			"role":          LLMRoleToolAgent,
			"backend_type":  "llama_server",
			"api_base_host": "old.example.test",
			"model_name":    systemModel,
			"suite_id":      LLMEvalSuiteID,
			"suite_hash":    LLMEvalSuiteHash,
		}},
	}

	if cfg.EvalGatePassed() {
		t.Fatal("EvalGatePassed accepted stale eval identity")
	}
}

func TestEvalGatePassedRejectsMissingSuiteIdentity(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &systemModel,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusPassed,
		EvalReport: map[string]any{"identity": map[string]any{
			"role":          LLMRoleToolAgent,
			"backend_type":  "llama_server",
			"api_base_host": "llm-a.example.test",
			"model_name":    systemModel,
		}},
	}

	if cfg.EvalGatePassed() {
		t.Fatal("EvalGatePassed accepted a report without the current suite identity")
	}
}

func TestEvalGatePassedIncludesConfiguredContextWindowInIdentity(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	contextWindow := 16000
	cfg := LLMSystemConfig{
		Role:          LLMRoleToolAgent,
		BackendType:   "llama_server",
		APIBase:       &apiBase,
		ModelName:     &systemModel,
		ContextWindow: &contextWindow,
		Enabled:       true,
		EvalStatus:    LLMEvalStatusPassed,
		EvalReport: map[string]any{"identity": map[string]any{
			"role":           LLMRoleToolAgent,
			"backend_type":   "llama_server",
			"api_base_host":  "llm-a.example.test",
			"model_name":     systemModel,
			"context_window": float64(8000),
			"suite_id":       LLMEvalSuiteID,
			"suite_hash":     LLMEvalSuiteHash,
		}},
	}

	if cfg.EvalGatePassed() {
		t.Fatal("EvalGatePassed accepted stale context_window identity")
	}

	cfg.EvalReport["identity"].(map[string]any)["context_window"] = float64(contextWindow)
	if !cfg.EvalGatePassed() {
		t.Fatal("EvalGatePassed rejected matching context_window identity")
	}
}

func TestEvalGatePassedKeepsLegacyReportsCompatibleWhenContextWindowUnset(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &systemModel,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusPassed,
		EvalReport: map[string]any{"identity": map[string]any{
			"role":          LLMRoleToolAgent,
			"backend_type":  "llama_server",
			"api_base_host": "llm-a.example.test",
			"model_name":    systemModel,
			"suite_id":      LLMEvalSuiteID,
			"suite_hash":    LLMEvalSuiteHash,
		}},
	}

	if !cfg.EvalGatePassed() {
		t.Fatal("EvalGatePassed rejected legacy identity without context_window")
	}
}

func TestEvalGatePassedWithDefaultFallbackKeepsLegacyReportsCompatibleWhenContextWindowUnset(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &systemModel,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusPassed,
		EvalReport: map[string]any{"identity": map[string]any{
			"role":          LLMRoleToolAgent,
			"backend_type":  "llama_server",
			"api_base_host": "llm-a.example.test",
			"model_name":    systemModel,
			"suite_id":      LLMEvalSuiteID,
			"suite_hash":    LLMEvalSuiteHash,
		}},
	}

	if !cfg.EvalGatePassedWithFallback(8000) {
		t.Fatal("EvalGatePassedWithFallback rejected legacy identity without explicit role context_window")
	}
}

func TestEvalGatePassedWithChangedFallbackRequiresContextWindowIdentity(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &systemModel,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusPassed,
		EvalReport: map[string]any{"identity": map[string]any{
			"role":          LLMRoleToolAgent,
			"backend_type":  "llama_server",
			"api_base_host": "llm-a.example.test",
			"model_name":    systemModel,
			"suite_id":      LLMEvalSuiteID,
			"suite_hash":    LLMEvalSuiteHash,
		}},
	}

	if cfg.EvalGatePassedWithFallback(16000) {
		t.Fatal("EvalGatePassedWithFallback accepted legacy identity after fallback context_window changed")
	}
}

func TestEvalGatePassedWithFallbackRequiresContextWindowIdentityWhenRoleContextSet(t *testing.T) {
	apiBase := "https://llm-a.example.test/v1"
	systemModel := "system-model"
	contextWindow := 16000
	cfg := LLMSystemConfig{
		Role:          LLMRoleToolAgent,
		BackendType:   "llama_server",
		APIBase:       &apiBase,
		ModelName:     &systemModel,
		ContextWindow: &contextWindow,
		Enabled:       true,
		EvalStatus:    LLMEvalStatusPassed,
		EvalReport: map[string]any{"identity": map[string]any{
			"role":          LLMRoleToolAgent,
			"backend_type":  "llama_server",
			"api_base_host": "llm-a.example.test",
			"model_name":    systemModel,
			"suite_id":      LLMEvalSuiteID,
			"suite_hash":    LLMEvalSuiteHash,
		}},
	}

	if cfg.EvalGatePassedWithFallback(16000) {
		t.Fatal("EvalGatePassedWithFallback accepted legacy identity with explicit role context_window")
	}

	cfg.EvalReport["identity"].(map[string]any)["context_window"] = float64(16000)
	if !cfg.EvalGatePassedWithFallback(16000) {
		t.Fatal("EvalGatePassedWithFallback rejected matching fallback context_window identity")
	}
}

func TestNormalizeLLMAPIBaseNormalizesOpenAICompatibleExecutionBase(t *testing.T) {
	got, err := NormalizeLLMAPIBase(LLMBackendOllama, "http://localhost:11434")
	if err != nil {
		t.Fatalf("NormalizeLLMAPIBase: %v", err)
	}
	if got != "http://host.containers.internal:11434/v1" {
		t.Fatalf("normalized Ollama base = %q, want host.containers.internal /v1 base", got)
	}

	got, err = NormalizeLLMAPIBase(LLMBackendLlamaServer, "http://notlocalhost.example:8080/v1")
	if err != nil {
		t.Fatalf("NormalizeLLMAPIBase non-localhost: %v", err)
	}
	if got != "http://notlocalhost.example:8080/v1" {
		t.Fatalf("normalized non-localhost base = %q, want unchanged hostname", got)
	}
}

func TestNormalizeLLMAPIBaseRejectsLocalhostOnUnexpectedPort(t *testing.T) {
	if _, err := NormalizeLLMAPIBase(LLMBackendOllama, "http://localhost:5432/v1"); err == nil {
		t.Fatal("NormalizeLLMAPIBase accepted localhost on a non-LLM port")
	}
}

func TestNormalizeLLMAPIBaseRejectsUnsupportedDirectBackend(t *testing.T) {
	if _, err := NormalizeLLMAPIBase("bedrock", "https://bedrock.example.test/v1"); err == nil {
		t.Fatal("NormalizeLLMAPIBase accepted unknown direct backend")
	}
}

func TestNormalizeLLMAPIBaseAcceptsAnthropicAndModernProviderPaths(t *testing.T) {
	cases := []struct {
		backend string
		raw     string
		want    string
	}{
		{LLMBackendAnthropic, "https://api.anthropic.com", "https://api.anthropic.com/v1"},
		{LLMBackendAnthropic, "https://API.ANTHROPIC.COM:443/v1/", "https://api.anthropic.com/v1"},
		{LLMBackendOpenAI, "https://generativelanguage.googleapis.com/v1beta/openai/", "https://generativelanguage.googleapis.com/v1beta/openai"},
		{LLMBackendOpenAI, "https://openrouter.ai/api/v1", "https://openrouter.ai/api/v1"},
		{LLMBackendOpenAI, "https://api.groq.com/openai/v1/", "https://api.groq.com/openai/v1"},
		{LLMBackendOpenAI, "https://api.deepseek.com", "https://api.deepseek.com/v1"},
		{LLMBackendOpenAI, "https://llm.example.test/proxy/team/v1/", "https://llm.example.test/proxy/team/v1"},
	}
	for _, tc := range cases {
		got, err := NormalizeLLMAPIBase(tc.backend, tc.raw)
		if err != nil {
			t.Fatalf("NormalizeLLMAPIBase(%q, %q) error: %v", tc.backend, tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeLLMAPIBase(%q, %q) = %q, want %q", tc.backend, tc.raw, got, tc.want)
		}
	}
}

func TestNormalizeLLMAPIBaseRejectsUnsafePathsAndUserinfo(t *testing.T) {
	bad := []string{
		"https://user:pass@llm.example.test/v1",
		"https://api.openai.com/v1/../secret",
		"https://api.openai.com/v1/%2e%2e/secret",
		"https://api.openai.com/v1//chat",
		"https://api.openai.com/v1?key=abc",
		"https://api.openai.com/v1#frag",
		"https://api.openai.com/v1\\evil",
	}
	for _, raw := range bad {
		if _, err := NormalizeLLMAPIBase(LLMBackendOpenAI, raw); err == nil {
			t.Fatalf("NormalizeLLMAPIBase accepted unsafe URL %q", raw)
		}
	}
}

func TestNormalizeLLMAPIBaseBlocksIPv4MappedIPv6HexAndSpecialRanges(t *testing.T) {
	blocked := []string{
		"http://[::ffff:a9fe:a9fe]/v1",
		"http://[::ffff:7f00:1]/v1",
		"http://[::ffff:a00:1]/v1",
		"http://[::ffff:169.254.169.254]/v1",
		"http://[64:ff9b::a9fe:a9fe]/v1",
		"http://[2002:a9fe:a9fe::1]/v1",
		"http://169.254.169.254/v1",
		"http://100.64.0.1/v1",
		"http://198.18.0.1/v1",
		"http://192.0.0.1/v1",
		"http://240.0.0.1/v1",
		"http://litellm:4000/v1",
		"http://host.containers.internal:4000/v1",
		"http://postgres:5432/v1",
		"http://skadia-postgres-1:5432/v1",
		"http://nats-box:4222/v1",
		"http://proxy:80/v1",
		"http://tiles:3000/v1",
	}
	for _, raw := range blocked {
		if _, err := NormalizeLLMAPIBase(LLMBackendOpenAI, raw); err == nil {
			t.Fatalf("NormalizeLLMAPIBase accepted blocked SSRF target %q", raw)
		}
	}
}

func TestLLMEndpointPolicyAllowlistAndValidation(t *testing.T) {
	policy, err := ParseLLMEndpointAllowlist("host.containers.internal:8181,192.168.1.50:11434,10.0.10.0/24:8000,gpu-box.lan=10.0.20.0/24:8080,[fd00:10::/64]:9000")
	if err != nil {
		t.Fatalf("ParseLLMEndpointAllowlist: %v", err)
	}

	allowed := []struct {
		backend string
		raw     string
	}{
		{LLMBackendLlamaServer, "http://localhost:8181/v1"},
		{LLMBackendOpenAI, "http://host.containers.internal:8181/v1"},
		{LLMBackendOllama, "http://192.168.1.50:11434/v1"},
		{LLMBackendOpenAI, "http://10.0.10.42:8000/v1"},
		{LLMBackendAnthropic, "http://[fd00:10::5]:9000/v1"},
	}
	for _, tc := range allowed {
		if _, err := NormalizeLLMAPIBaseWithPolicy(tc.backend, tc.raw, policy); err != nil {
			t.Fatalf("expected %q to be allowed by policy, got %v", tc.raw, err)
		}
	}

	// Wrong port on allowlisted IP must still be blocked.
	if _, err := NormalizeLLMAPIBaseWithPolicy(LLMBackendOpenAI, "http://192.168.1.50:8080/v1", policy); err == nil {
		t.Fatal("expected non-allowlisted port on 192.168.1.50 to be blocked")
	}

	// Invalid allowlist entries must fail fast.
	invalidEntries := []string{
		"192.168.1.50",           // missing port
		"0.0.0.0/0:8000",         // /0 wildcard
		"169.254.0.0/16:80",      // link-local/metadata
		"169.254.169.254:80",     // metadata
		"127.0.0.0/8:8000",       // loopback
		"localhost:8000",         // loopback hostname
		"postgres:5432",          // internal Skadia service
		"skadia-postgres-1:5432", // compose container name
		"nats-box:4222",          // internal service
		"*.lan:8000",             // wildcard hostname
		"[fe80::/10]:8000",       // IPv6 link-local
		"[fd00::1%eth0]:8000",    // zone ID
		"192.168.1.50:99999",     // port out of range
	}
	for _, entry := range invalidEntries {
		if _, err := ParseLLMEndpointAllowlist(entry); err == nil {
			t.Fatalf("ParseLLMEndpointAllowlist(%q) succeeded, want error", entry)
		}
	}
}

func TestEvalIdentityIncludesAPIBasePath(t *testing.T) {
	baseA := "https://proxy.example.test/ollama/v1"
	baseB := "https://proxy.example.test/vllm/v1"
	modelName := "shared-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: LLMBackendOpenAI,
		APIBase:     &baseB,
		ModelName:   &modelName,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusPassed,
		EvalReport: map[string]any{
			"identity": map[string]any{
				"role":          LLMRoleToolAgent,
				"backend_type":  LLMBackendOpenAI,
				"api_base_host": "proxy.example.test",
				"api_base_path": "/ollama/v1",
				"model_name":    modelName,
				"suite_id":      LLMEvalSuiteID,
				"suite_hash":    LLMEvalSuiteHash,
			},
			"model_evals": []any{
				map[string]any{
					"status": LLMEvalStatusPassed,
					"identity": map[string]any{
						"role":          LLMRoleToolAgent,
						"backend_type":  LLMBackendOpenAI,
						"api_base_host": "proxy.example.test",
						"api_base_path": "/ollama/v1",
						"model_name":    "override-model",
						"suite_id":      LLMEvalSuiteID,
						"suite_hash":    LLMEvalSuiteHash,
					},
				},
			},
		},
	}

	if cfg.EvalGatePassed() {
		t.Fatal("EvalGatePassed accepted report from different api_base_path on same host")
	}
	if cfg.AllowsModelOverride("override-model") {
		t.Fatal("AllowsModelOverride accepted model_evals entry from different api_base_path on same host")
	}
	cfg.APIBase = &baseA
	if !cfg.EvalGatePassed() {
		t.Fatal("EvalGatePassed rejected matching api_base_path")
	}
	if !cfg.AllowsModelOverride("override-model") {
		t.Fatal("AllowsModelOverride rejected matching api_base_path")
	}
}

func TestAllowsModelOverrideAllowsActiveUntestedSystemModelWhenEnabled(t *testing.T) {
	base := "https://api.anthropic.com/v1"
	modelName := "claude-model"
	cfg := LLMSystemConfig{
		Role:        LLMRoleToolAgent,
		BackendType: LLMBackendAnthropic,
		APIBase:     &base,
		ModelName:   &modelName,
		Enabled:     true,
		EvalStatus:  LLMEvalStatusUntested,
		EvalReport:  map[string]any{},
	}
	if !cfg.AllowsModelOverride(modelName) {
		t.Fatal("AllowsModelOverride rejected active enabled system model when untested")
	}
	if cfg.AllowsModelOverride("other-model") {
		t.Fatal("AllowsModelOverride accepted unevaluated alternate model")
	}
}

func TestLLMEndpointPolicyEvaluateDial_HostPinnedCIDR_OwnIP_PodmanLinkLocal(t *testing.T) {
	policy, err := ParseLLMEndpointAllowlist("gpu.lan=192.168.1.0/24:8000,gpu6.lan=[fd00:1::/64]:8000,100.64.0.0/10:8000")
	if err != nil {
		t.Fatalf("ParseLLMEndpointAllowlist: %v", err)
	}
	policy.ownIPs = map[netip.Addr]struct{}{
		netip.MustParseAddr("192.168.1.99"): {},
		netip.MustParseAddr("10.89.0.15"):   {},
	}

	ctx := context.Background()

	// Pinned IPv4 CIDR allows inside, rejects outside & own container IP.
	if ip, err := policy.EvaluateDial(ctx, "gpu.lan", "8000", func(context.Context, string) ([]string, error) {
		return []string{"192.168.1.50"}, nil
	}); err != nil || ip != "192.168.1.50" {
		t.Fatalf("gpu.lan inside CIDR = (%q, %v), want 192.168.1.50", ip, err)
	}
	if _, err := policy.EvaluateDial(ctx, "gpu.lan", "8000", func(context.Context, string) ([]string, error) {
		return []string{"192.168.2.50"}, nil
	}); !errors.Is(err, ErrLLMEndpointBlocked) {
		t.Fatalf("gpu.lan outside CIDR err = %v, want ErrLLMEndpointBlocked", err)
	}
	if _, err := policy.EvaluateDial(ctx, "gpu.lan", "8000", func(context.Context, string) ([]string, error) {
		return []string{"192.168.1.99"}, nil
	}); !errors.Is(err, ErrLLMEndpointBlocked) {
		t.Fatalf("gpu.lan resolving to own container IP err = %v, want ErrLLMEndpointBlocked", err)
	}

	// Pinned IPv6 CIDR (host=[ipv6/n]:port) parses & enforces CIDR.
	if ip, err := policy.EvaluateDial(ctx, "gpu6.lan", "8000", func(context.Context, string) ([]string, error) {
		return []string{"fd00:1::42"}, nil
	}); err != nil || ip != "fd00:1::42" {
		t.Fatalf("gpu6.lan inside IPv6 CIDR = (%q, %v), want fd00:1::42", ip, err)
	}

	// Rootless Podman host.containers.internal resolves to 169.254.1.2 (allowed),
	// while metadata 169.254.169.254, loopback 127.0.0.1, and own IP are blocked.
	if ip, err := policy.EvaluateDial(ctx, "host.containers.internal", "8000", func(context.Context, string) ([]string, error) {
		return []string{"169.254.1.2"}, nil
	}); err != nil || ip != "169.254.1.2" {
		t.Fatalf("host.containers.internal 169.254.1.2 = (%q, %v), want allowed", ip, err)
	}
	for _, bad := range []string{"169.254.169.254", "127.0.0.1", "10.89.0.15", "100.100.100.200", "::ffff:0:169.254.169.254"} {
		if _, err := policy.EvaluateDial(ctx, "host.containers.internal", "8000", func(context.Context, string) ([]string, error) {
			return []string{bad}, nil
		}); !errors.Is(err, ErrLLMEndpointBlocked) {
			t.Fatalf("host.containers.internal -> %s err = %v, want ErrLLMEndpointBlocked", bad, err)
		}
	}

	// Cloud metadata 100.100.100.200 is hard-blocked even when 100.64.0.0/10 is allowlisted.
	if policy.AllowsIPPort(netip.MustParseAddr("100.100.100.200"), 8000) {
		t.Fatal("AllowsIPPort permitted hard-blocked metadata IP 100.100.100.200")
	}
	// Embedded loopback inside NAT64 must be rejected under allowlist host too.
	if _, err := policy.EvaluateDial(ctx, "gpu.lan", "8000", func(context.Context, string) ([]string, error) {
		return []string{"64:ff9b::127.0.0.1"}, nil
	}); !errors.Is(err, ErrLLMEndpointBlocked) {
		t.Fatalf("NAT64 loopback err = %v, want ErrLLMEndpointBlocked", err)
	}
}

func TestNormalizeAndValidateLLMAPIBase_DefaultPortRoundTripForceQueryAndDNSFailure(t *testing.T) {
	policy, err := ParseLLMEndpointAllowlist("host.containers.internal:80")
	if err != nil {
		t.Fatalf("ParseLLMEndpointAllowlist: %v", err)
	}
	normalized, err := NormalizeLLMAPIBaseWithPolicy(LLMBackendOpenAI, "http://host.containers.internal:80/v1", policy)
	if err != nil {
		t.Fatalf("initial normalize failed: %v", err)
	}
	// Re-normalizing the persisted canonical URL (without :80) must still succeed.
	if _, err := NormalizeLLMAPIBaseWithPolicy(LLMBackendOpenAI, normalized, policy); err != nil {
		t.Fatalf("re-normalize of canonical URL %q failed: %v", normalized, err)
	}
	// Without allowlist, default port 80 on ollama/host.containers.internal stays blocked.
	if _, err := NormalizeLLMAPIBaseWithPolicy(LLMBackendOpenAI, "http://host.containers.internal/v1", nil); err == nil {
		t.Fatal("expected host.containers.internal without allowlist to be blocked")
	}
	// Empty trailing query '?' (ForceQuery) must be rejected.
	if _, err := NormalizeLLMAPIBaseWithPolicy(LLMBackendOpenAI, "https://api.openai.com/v1?", nil); err == nil {
		t.Fatal("expected trailing ? (ForceQuery) to be rejected")
	}
	// Save-time DNS failure must return an error.
	failingPolicy := (&LLMEndpointPolicy{}).WithLookupHost(func(context.Context, string) ([]string, error) {
		return nil, errors.New("no such host")
	})
	if _, err := ValidateLLMAPIBaseWithPolicy(context.Background(), LLMBackendOpenAI, "https://nonexistent.example.invalid/v1", failingPolicy); err == nil || !strings.Contains(err.Error(), "cannot resolve api_base host") {
		t.Fatalf("ValidateLLMAPIBaseWithPolicy DNS error = %v, want cannot resolve api_base host", err)
	}
}

func TestApprovedOverrideModelsWithFallbackFiltersDedupsAndSorts(t *testing.T) {
	apiBase := "https://llm.example.test/v1"
	defaultModel := "primary-model"
	cw := 32000
	cfg := LLMSystemConfig{
		Role:          LLMRoleToolAgent,
		BackendType:   LLMBackendOpenAI,
		APIBase:       &apiBase,
		ModelName:     &defaultModel,
		ContextWindow: &cw,
		Enabled:       true,
		EvalReport: map[string]any{
			"model_evals": []any{
				map[string]any{
					"status": LLMEvalStatusPassed,
					"identity": map[string]any{
						"role": LLMRoleToolAgent, "backend_type": LLMBackendOpenAI,
						"api_base_host": "llm.example.test", "api_base_path": "/v1",
						"model_name": "zeta-model", "context_window": float64(32000),
						"suite_id": LLMEvalSuiteID, "suite_hash": LLMEvalSuiteHash,
					},
				},
				map[string]any{
					"status": LLMEvalStatusPassed,
					"identity": map[string]any{
						"role": LLMRoleToolAgent, "backend_type": LLMBackendOpenAI,
						"api_base_host": "llm.example.test", "api_base_path": "/v1",
						"model_name": "alpha-model", "context_window": float64(32000),
						"suite_id": LLMEvalSuiteID, "suite_hash": LLMEvalSuiteHash,
					},
				},
				// Duplicate of alpha-model -> deduped
				map[string]any{
					"status": LLMEvalStatusPassed,
					"identity": map[string]any{
						"role": LLMRoleToolAgent, "backend_type": LLMBackendOpenAI,
						"api_base_host": "llm.example.test", "api_base_path": "/v1",
						"model_name": "alpha-model", "context_window": float64(32000),
						"suite_id": LLMEvalSuiteID, "suite_hash": LLMEvalSuiteHash,
					},
				},
				// Matches default model -> excluded
				map[string]any{
					"status": LLMEvalStatusPassed,
					"identity": map[string]any{
						"role": LLMRoleToolAgent, "backend_type": LLMBackendOpenAI,
						"api_base_host": "llm.example.test", "api_base_path": "/v1",
						"model_name": defaultModel, "context_window": float64(32000),
						"suite_id": LLMEvalSuiteID, "suite_hash": LLMEvalSuiteHash,
					},
				},
				// Failed -> excluded
				map[string]any{
					"status": LLMEvalStatusFailed,
					"identity": map[string]any{
						"role": LLMRoleToolAgent, "backend_type": LLMBackendOpenAI,
						"api_base_host": "llm.example.test", "api_base_path": "/v1",
						"model_name": "failed-model", "context_window": float64(32000),
						"suite_id": LLMEvalSuiteID, "suite_hash": LLMEvalSuiteHash,
					},
				},
				// Stale suite hash -> excluded
				map[string]any{
					"status": LLMEvalStatusPassed,
					"identity": map[string]any{
						"role": LLMRoleToolAgent, "backend_type": LLMBackendOpenAI,
						"api_base_host": "llm.example.test", "api_base_path": "/v1",
						"model_name": "stale-suite-model", "context_window": float64(32000),
						"suite_id": LLMEvalSuiteID, "suite_hash": "old-hash",
					},
				},
				// Wrong context window -> excluded
				map[string]any{
					"status": LLMEvalStatusPassed,
					"identity": map[string]any{
						"role": LLMRoleToolAgent, "backend_type": LLMBackendOpenAI,
						"api_base_host": "llm.example.test", "api_base_path": "/v1",
						"model_name": "wrong-cw-model", "context_window": float64(8000),
						"suite_id": LLMEvalSuiteID, "suite_hash": LLMEvalSuiteHash,
					},
				},
			},
		},
	}

	got := cfg.ApprovedOverrideModelsWithFallback(8000)
	if len(got) != 2 || got[0] != "alpha-model" || got[1] != "zeta-model" {
		t.Fatalf("ApprovedOverrideModelsWithFallback = %#v, want [alpha-model zeta-model]", got)
	}
}

func TestLLMSettingsRevisionAndEffortJSON(t *testing.T) {
	const revision int64 = 9007199254740993
	b, err := json.Marshal(LLMSystemConfig{Revision: revision})
	if err != nil || !strings.Contains(string(b), `"revision":"9007199254740993"`) || strings.Contains(string(b), "reasoning_effort") {
		t.Fatalf("unexpected config JSON %s (%v)", b, err)
	}
	var update LLMSystemConfigUpdate
	if err := json.Unmarshal([]byte(`{"revision":"9007199254740993","reasoning_effort":"low"}`), &update); err != nil || update.Revision == nil || *update.Revision != revision || !update.ReasoningEffort.Set || update.ReasoningEffort.Value == nil || *update.ReasoningEffort.Value != "low" {
		t.Fatalf("explicit update = %+v (%v)", update, err)
	}
	if err := json.Unmarshal([]byte(`{"reasoning_effort":null}`), &update); err != nil || !update.ReasoningEffort.Set || update.ReasoningEffort.Value != nil || update.Revision != nil {
		t.Fatalf("reset = %+v (%v)", update, err)
	}
	if err := json.Unmarshal([]byte(`{}`), &update); err != nil || update.ReasoningEffort.Set {
		t.Fatalf("omitted = %+v (%v)", update, err)
	}
	for _, invalid := range []string{`{"revision":-1}`, `{"revision":0}`, `{"revision":"-1"}`, `{"revision":null}`, `{"revision":"9223372036854775808"}`, `{"reasoning_effort":1}`} {
		if err := json.Unmarshal([]byte(invalid), &update); err == nil {
			t.Errorf("accepted invalid update %s", invalid)
		}
	}
	for _, backend := range ValidLLMBackendTypes {
		for _, effort := range []string{"low", "medium", "high", "", "HIGH", " high", "other"} {
			want := backend != LLMBackendDisabled && backend != LLMBackendAnthropic && (effort == "low" || effort == "medium" || effort == "high")
			if IsValidLLMReasoningEffort(backend, effort) != want {
				t.Errorf("backend %q effort %q: want valid=%v", backend, effort, want)
			}
		}
	}
}

func TestLLMOverrideUsesLastMatchingResultAndConfiguredEffort(t *testing.T) {
	base, primary, effort := "https://llm.example/v1", "primary", "high"
	cfg := LLMSystemConfig{Role: LLMRoleVision, BackendType: LLMBackendOpenAI, APIBase: &base, ModelName: &primary, Enabled: true, EvalStatus: LLMEvalStatusPassed}
	identity := func(name string) map[string]any {
		return map[string]any{"role": cfg.Role, "backend_type": cfg.BackendType, "api_base_host": "llm.example", "model_name": name, "suite_id": LLMEvalSuiteID, "suite_hash": LLMEvalSuiteHash}
	}
	legacy := identity("alt")
	legacy["status"] = LLMEvalStatusPassed
	newer := identity("alt")
	newer["context_window"] = 8000
	newer["reasoning_effort"] = nil
	failed := map[string]any{"status": LLMEvalStatusFailed, "identity": newer}
	different := identity("alt")
	different["reasoning_effort"] = effort
	highPass := map[string]any{"status": LLMEvalStatusPassed, "identity": different}
	primaryID := identity(primary)
	cfg.EvalReport = map[string]any{"identity": primaryID, "model_evals": []any{legacy, failed, highPass}}
	check := func(want bool) {
		t.Helper()
		got := cfg.ApprovedOverrideModelsWithFallback(8000)
		if cfg.AllowsModelOverrideWithFallback("alt", 8000) != want || (len(got) == 1 && got[0] == "alt") != want {
			t.Fatalf("approved overrides %v, want alt allowed=%v", got, want)
		}
	}
	check(false)
	cfg.MarkCurrentModelEvals(8000)
	if legacy["is_current"] != false || failed["is_current"] != true || highPass["is_current"] != false {
		t.Fatalf("wrong current failure: %v", cfg.EvalReport)
	}
	if !cfg.SameModelEval(legacy, failed) || cfg.SameModelEval(highPass, failed) || !cfg.EvalGatePassedWithFallback(8000) {
		t.Fatal("implicit default did not preserve legacy compatibility or ignored effort")
	}
	cfg.ReasoningEffort = &effort
	check(true)
	cfg.MarkCurrentModelEvals(8000)
	if failed["is_current"] != false || highPass["is_current"] != true {
		t.Fatalf("wrong current effort: %v", cfg.EvalReport)
	}
	if cfg.EvalGatePassedWithFallback(8000) {
		t.Fatal("primary approval survived effort change")
	}
	primaryID["reasoning_effort"] = effort
	if !cfg.EvalGatePassedWithFallback(8000) {
		t.Fatal("primary approval rejected matching effort")
	}
	window := 8000
	cfg.ContextWindow = &window
	check(false)
	if cfg.SameModelEval(legacy, failed) {
		t.Fatal("explicit role context treated as implicit")
	}
	cfg.ContextWindow = nil
	newer["context_window"] = 16000
	if cfg.SameModelEval(legacy, failed) {
		t.Fatal("non-default context replaced legacy report")
	}
	cfg.ReasoningEffort = nil
	check(true)
}
