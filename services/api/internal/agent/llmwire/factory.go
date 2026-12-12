package llmwire

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// NewProviderClient constructs the appropriate wire-protocol client for the
// configured backend_type.
func NewProviderClient(backendType, baseURL, apiKey string, httpClient *http.Client, policies ...Policy) (ProviderClient, error) {
	var policy Policy
	if len(policies) > 0 {
		policy = policies[0]
	}
	backendType = strings.TrimSpace(backendType)
	switch backendType {
	case model.LLMBackendOllama, model.LLMBackendLlamaServer, model.LLMBackendOpenAI:
		client := NewChatCompletionsClient(baseURL, apiKey, httpClient)
		client.BackendType = backendType
		client.Policy = policy
		return client, nil
	case model.LLMBackendAnthropic:
		client := NewAnthropicMessagesClient(baseURL, apiKey, httpClient)
		client.Policy = policy
		return client, nil
	default:
		return nil, fmt.Errorf("unsupported LLM backend_type %q", backendType)
	}
}
