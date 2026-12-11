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
	if got := BRouterModesOffered(true); !slices.Equal(got, []string{BRouterModeDownload, BRouterModeBuild}) {
		t.Fatalf("with build in the cluster = %v", got)
	}
	if got := BRouterModesOffered(false); !slices.Equal(got, []string{BRouterModeDownload}) {
		t.Fatalf("without build in the cluster = %v", got)
	}
	// The value check is the version's; the cluster's capability is checked
	// when build is stored.
	if err := CheckBRouterMode(BRouterModeBuild); err != nil {
		t.Fatalf("build: %v", err)
	}
	if err := CheckBRouterMode("x"); !errors.Is(err, ErrNotOffered) {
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
		{"stored", policySettings{DerivedRebuildKey: DerivedRebuildMonthly, BRouterModeKey: BRouterModeBuild}, all,
			Policy{DerivedRebuild: DerivedRebuildMonthly, BRouterMode: BRouterModeBuild}},
		{"stored with updates", policySettings{DerivedRebuildKey: DerivedRebuildWithUpdates, BRouterModeKey: BRouterModeDownload}, all,
			Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload}},
		// with_updates and build are not offered together: derived_rebuild
		// reads as manual, the segment mode stays.
		{"combination not offered", policySettings{DerivedRebuildKey: DerivedRebuildWithUpdates, BRouterModeKey: BRouterModeBuild}, all,
			Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild}},
		// A process without the capability reads the stored values as every
		// process does; only SegmentBuildUnavailable tells it apart.
		{"combination without capability", policySettings{DerivedRebuildKey: DerivedRebuildWithUpdates, BRouterModeKey: BRouterModeBuild}, none,
			Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild, SegmentBuildUnavailable: true}},
		{"build without capability", policySettings{DerivedRebuildKey: DerivedRebuildMonthly, BRouterModeKey: BRouterModeBuild}, none,
			Policy{DerivedRebuild: DerivedRebuildMonthly, BRouterMode: BRouterModeBuild, SegmentBuildUnavailable: true}},
		{"defaults without capability", nil, none,
			Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload, SegmentBuildUnavailable: true}},
		{"nil configured", policySettings{BRouterModeKey: BRouterModeBuild}, nil,
			Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild}},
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

func TestPolicy_Exclusions(t *testing.T) {
	pair := settings.GeodataPolicyPair{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeBuild}
	if got := PolicyExclusions(true); !slices.Equal(got, []settings.GeodataPolicyPair{pair}) {
		t.Fatalf("exclusions = %v", got)
	}
	// A combination with a value not offered on its own is not listed.
	if got := PolicyExclusions(false); got == nil || len(got) != 0 {
		t.Fatalf("exclusions without build capability = %#v, want empty", got)
	}
	if err := CheckPolicyCombination(DerivedRebuildWithUpdates, BRouterModeBuild); !errors.Is(err, ErrCombinationNotOffered) {
		t.Fatalf("with_updates + build: %v", err)
	}
	for _, ok := range [][2]string{
		{DerivedRebuildWithUpdates, BRouterModeDownload},
		{DerivedRebuildMonthly, BRouterModeBuild},
		{DerivedRebuildManual, BRouterModeBuild},
	} {
		if err := CheckPolicyCombination(ok[0], ok[1]); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
}
