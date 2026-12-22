package outbound_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// A service missing here could become the target of a request that a user
// configures.
func TestServiceNames_CoverCompose(t *testing.T) {
	compose, err := os.ReadFile("../../../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut("\n"+string(compose), "\nservices:\n")
	section, _, _ = strings.Cut(section, "\nnetworks:\n")
	services := regexp.MustCompile(`(?m)^  ([a-z][a-z0-9_-]*):$`).FindAllStringSubmatch(section, -1)
	if len(services) < 5 {
		t.Fatalf("read only %d services", len(services))
	}
	for _, service := range services {
		if !outbound.IsServiceName(service[1]) {
			t.Errorf("service %q is not in the list", service[1])
		}
	}
	for host, want := range map[string]string{
		"martin": "martin", "skadia-martin-1": "martin", "skadia-martin": "martin", "martin.dns.podman": "martin",
		"skadia-nats-box-12.dns.podman": "nats-box", "skadia-ollama-1": "ollama",
		"": "", "tiles.example.org": "", "skadia-nas": "", "skadia-tiles-server": "", "martin-1": "", "skadia-tiles-1.lan": "",
	} {
		if got := outbound.Service(host); got != want {
			t.Errorf("%q: service %q, want %q", host, got, want)
		}
	}
}

func TestIsLoopbackName(t *testing.T) {
	for _, name := range []string{"localhost", "db.localhost", "localhost.localdomain", "ip6-localhost", "ip6-loopback"} {
		if !outbound.IsLoopbackName(name) {
			t.Errorf("%s: not recognised", name)
		}
	}
	for _, name := range []string{"", "localhost.example.org", "mylocalhost", "postgres"} {
		if outbound.IsLoopbackName(name) {
			t.Errorf("%s: counts as the local machine", name)
		}
	}
}

func TestIsInternalName(t *testing.T) {
	for name, want := range map[string]bool{"localhost": true, "postgres": true, "tiles.example.org": false} {
		if got := outbound.IsInternalName(name); got != want {
			t.Errorf("%s: %t, want %t", name, got, want)
		}
	}
}
