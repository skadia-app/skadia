package auth

import (
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"testing"
)

func TestPasswordRegistrationRequiresTrustedSnapshot(t *testing.T) {
	for _, cs := range []settings.CachedSetting{
		{}, {Value: "open", Source: "default", Unavailable: true},
		{Value: "open", Source: "db", Invalid: true}, {Value: "approval", Source: "env", Invalid: true},
		{Value: "unknown", Source: "db"},
	} {
		if _, active, err := passwordRegistrationPolicy(cs, false); err == nil || active {
			t.Fatalf("untrusted policy authorized registration: %+v", cs)
		}
		mode, active, err := passwordRegistrationPolicy(cs, true)
		if err != nil || !active || mode != "bootstrap" {
			t.Fatalf("bootstrap exception lost: %q, %v, %v", mode, active, err)
		}
	}
}

func TestPasswordRegistrationUsesOnePolicy(t *testing.T) {
	for _, source := range []string{"env", "db", "default"} {
		for _, value := range []string{"invite", "open", "approval"} {
			cs := settings.CachedSetting{Value: value, Source: source}
			mode, active, err := passwordRegistrationPolicy(cs, false)
			if err != nil || mode != value || active != (value == "open") {
				t.Fatalf("known policy changed: %q %v %v", mode, active, err)
			}
		}
	}
}
