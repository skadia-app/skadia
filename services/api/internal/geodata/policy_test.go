package geodata

import (
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

type policySettings map[string]string

func (p policySettings) Get(key string) settings.CachedSetting {
	return settings.CachedSetting{Value: p[key]}
}

func TestPolicy_ValuesMatchTheSettings(t *testing.T) {
	// The segment mode values of the versions are the setting's values.
	if BRouterModeDownload != settings.BRouterModeDownload || BRouterModeBuild != settings.BRouterModeBuild {
		t.Fatal("segment mode values differ from the settings package")
	}
	for _, key := range []string{DerivedRebuildKey, BRouterModeKey} {
		if _, ok := settings.KeysByKey[key]; !ok {
			t.Errorf("%s not registered", key)
		}
	}
}

func TestPolicy_Offered(t *testing.T) {
	all := func(string) bool { return true }
	none := func(c string) bool { return c != capabilities.KeyBRouterSegmentBuild }
	if got := BRouterModesOffered(all); !slices.Equal(got, []string{BRouterModeDownload, BRouterModeBuild}) {
		t.Fatalf("with build capability = %v", got)
	}
	if got := BRouterModesOffered(none); !slices.Equal(got, []string{BRouterModeDownload}) {
		t.Fatalf("without build capability = %v", got)
	}
	if got := BRouterModesOffered(nil); len(got) != 2 {
		t.Fatalf("nil configured = %v", got)
	}
	if err := CheckBRouterMode(BRouterModeBuild, none); !errors.Is(err, ErrNotOffered) {
		t.Fatalf("build without capability: %v", err)
	}
	if err := CheckBRouterMode("x", all); !errors.Is(err, ErrNotOffered) {
		t.Fatalf("unknown mode: %v", err)
	}
	if err := CheckDerivedRebuild(DerivedRebuildWithUpdates); err != nil {
		t.Fatal(err)
	}
	if err := CheckDerivedRebuild("weekly"); !errors.Is(err, ErrNotOffered) {
		t.Fatalf("unknown policy: %v", err)
	}
	got := DerivedRebuildOffered()
	got[0] = "changed"
	if settings.OfferedDerivedRebuild[0] != DerivedRebuildManual {
		t.Fatal("DerivedRebuildOffered returns the package slice")
	}

	// A value this version no longer offers is refused.
	saved := settings.OfferedDerivedRebuild
	t.Cleanup(func() { settings.OfferedDerivedRebuild = saved })
	settings.OfferedDerivedRebuild = []string{DerivedRebuildManual, DerivedRebuildMonthly}
	if err := CheckDerivedRebuild(DerivedRebuildWithUpdates); !errors.Is(err, ErrNotOffered) {
		t.Fatalf("with_updates not offered: %v", err)
	}
}

func TestReadPolicy(t *testing.T) {
	all := func(string) bool { return true }
	none := func(c string) bool { return c != capabilities.KeyBRouterSegmentBuild }
	def := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload}
	for _, tc := range []struct {
		name       string
		src        policySettings
		configured func(string) bool
		want       Policy
	}{
		{"nil source", nil, all, def},
		{"empty values", policySettings{}, all, def},
		{"stored", policySettings{DerivedRebuildKey: DerivedRebuildWithUpdates, BRouterModeKey: BRouterModeBuild}, all,
			Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeBuild}},
		{"build without capability", policySettings{DerivedRebuildKey: DerivedRebuildMonthly, BRouterModeKey: BRouterModeBuild}, none,
			Policy{DerivedRebuild: DerivedRebuildMonthly, BRouterMode: BRouterModeDownload}},
		{"unknown values", policySettings{DerivedRebuildKey: "weekly", BRouterModeKey: "local"}, all, def},
	} {
		var got Policy
		if tc.src == nil {
			got = ReadPolicy(nil, tc.configured)
		} else {
			got = PolicyReader(tc.src, tc.configured)()
		}
		if got != tc.want {
			t.Errorf("%s: policy = %+v, want %+v", tc.name, got, tc.want)
		}
	}
	p := Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeBuild}
	if !p.WithUpdates() || p.Monthly() || !p.BuildsSegments() || p.VersionEnv(VersionEnv{Mode: "x"}).Mode != BRouterModeBuild {
		t.Fatalf("helpers of %+v", p)
	}
	if (Policy{}).VersionEnv(VersionEnv{Mode: BRouterModeBuild}).Mode != BRouterModeDownload {
		t.Fatal("zero policy keeps build mode")
	}
}
