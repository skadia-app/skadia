package agent

import (
	"net/http"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// NewLLMClient constructs an SSRF-protected ProviderClient matching cfg.BackendType.
func NewLLMClient(cfg LLMConfig) (llmwire.ProviderClient, error) {
	return newLLMClientWithHTTP(cfg, llmwire.NewSSRFProtectedHTTPClientWithPolicy(10*time.Minute, cfg.EndpointPolicy))
}

func newLLMClientWithHTTP(cfg LLMConfig, httpClient *http.Client) (llmwire.ProviderClient, error) {
	backendType := strings.TrimSpace(cfg.BackendType)
	if backendType == "" {
		backendType = model.LLMBackendOpenAI
	}
	return llmwire.NewProviderClient(
		backendType,
		cfg.BaseURL,
		cfg.APIKey,
		httpClient, llmwire.Policy{ReasoningEffort: cfg.ReasoningEffort},
	)
}
