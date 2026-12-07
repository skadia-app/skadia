package llmwire

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// NewProviderClient constructs the appropriate wire-protocol client for the
// configured backend_type.
func NewProviderClient(backendType, baseURL, apiKey string, httpClient *http.Client) (ProviderClient, error) {
	backendType = strings.TrimSpace(backendType)
	switch backendType {
	case model.LLMBackendOllama, model.LLMBackendLlamaServer, model.LLMBackendOpenAI:
		client := NewChatCompletionsClient(baseURL, apiKey, httpClient)
		client.BackendType = backendType
		return client, nil
	case model.LLMBackendAnthropic:
		return NewAnthropicMessagesClient(baseURL, apiKey, httpClient), nil
	default:
		return nil, fmt.Errorf("unsupported LLM backend_type %q", backendType)
	}
}
