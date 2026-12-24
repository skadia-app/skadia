package model

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

// The form in which an address is compared is part of the stored format. These
// values were stored with the key 01…01 and must stay readable, however the
// address is written.
func TestStoredKeys_AddressForm(t *testing.T) {
	secrets, err := secretstore.NewRing(secretstore.Keys{Current: strings.Repeat("01", 32)})
	if err != nil {
		t.Fatal(err)
	}
	for stored, addresses := range map[string][]string{
		"v2:f4ad1fad3fe44e84:FsVvck78MVXLpoK1Ge14MGtxVr0JCsGIU8nBwsC0fB2E0g==": {"https://llm.example.org/v1", " HTTPS://LLM.Example.org:443/v1/ ", "https://llm.example.org"},
		"v2:f4ad1fad3fe44e84:LbGoO5ZMe5Y+pgqhJXsXfdRJcNVNXTbTAgX+bpeMQz0RaQ==": {"http://localhost:11434/v1", "http://127.0.0.1:11434", "http://[::1]:11434/v1/", "http://host.containers.internal:11434/v1"},
	} {
		for _, address := range addresses {
			got, err := OpenLLMKey(secrets, LLMSystemConfig{Role: LLMRoleToolAgent, BackendType: LLMBackendOpenAI, APIBase: &address}, stored)
			if err != nil || got != "secret" {
				t.Errorf("%s: got %q, %v", address, got, err)
			}
		}
	}

	const layerKey = "v2:f4ad1fad3fe44e84:cbI4wFCTusQMua9GEt+3qHFT7WINahrlueI3J/NVvSKE8Q=="
	for _, address := range []string{
		"https://{switch:a,b}.example.org/{z}/{x}/{y}.png?key={secret}", "https://{switch:a,b}.EXAMPLE.org:443/other/{z}/{x}/{y}?key={secret}",
	} {
		layer := MapLayerFields{URLTemplate: &address}
		secret := MapLayerSecret{Encrypted: new(layerKey), Origins: layer.origins()}
		if got, err := secret.Open(secrets, OwnMapLayer, testUser); err != nil || got != "secret" {
			t.Errorf("%s for %q: got %q, %v", address, secret.Origins, got, err)
		}
	}
}
