package agent

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func newLLMHTTPClient(cfg LLMConfig) *http.Client {
	return llmwire.NewSSRFProtectedHTTPClientWithPolicy(10*time.Minute, cfg.EndpointPolicy)
}

// newTurnStream reuses one client for all model requests in a turn.
func newTurnStream(cfg LLMConfig) (ChatStreamFunc, func()) {
	httpClient := newLLMHTTPClient(cfg)
	client, err := newLLMClientWithHTTP(cfg, httpClient)
	return func(ctx context.Context, _ LLMConfig, params llmwire.ChatRequest) ChatStream {
		if err != nil {
			return &errorChatStream{err: err}
		}
		return client.Stream(ctx, params)
	}, httpClient.CloseIdleConnections
}

// NewLLMClient constructs an SSRF-protected ProviderClient matching cfg.BackendType.
func NewLLMClient(cfg LLMConfig) (llmwire.ProviderClient, error) {
	return newLLMClientWithHTTP(cfg, newLLMHTTPClient(cfg))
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
		httpClient, cfg.InferencePolicy(),
	)
}
