package settings

import (
	"slices"
	"testing"
)

func TestAllKeysIncludesLibraryKeys(t *testing.T) {
	expected := []string{
		"library.user_can_edit_dir_name",
		"library.user_can_edit_schemas",
		"library.user_map_layer_limit",
		"library.user_map_layer_rate_limit_per_10min",
		"library.default_schema.activity",
		"library.default_schema.media",
		"library.default_schema.document",
		"library.default_schema.health",
		"library.default_schema.route",
	}
	for _, k := range expected {
		if _, ok := KeysByKey[k]; !ok {
			t.Errorf("expected key %q in KeysByKey, not found", k)
		}
	}
	// Verify Group grouping: 3 pre-existing (keep_versions, sync_enabled, sync_auto_import)
	// + 7 admin-model keys + 2 user-map-layer keys = 12 total.
	lib := KeysByGroup["library"]
	if len(lib) != 12 {
		t.Errorf("expected 12 library-group keys, got %d", len(lib))
	}
}

func TestLibraryBoolValidation(t *testing.T) {
	kd := KeysByKey["library.user_can_edit_dir_name"]
	if err := kd.Validate("true"); err != nil {
		t.Errorf("validate 'true' failed: %v", err)
	}
	if err := kd.Validate("false"); err != nil {
		t.Errorf("validate 'false' failed: %v", err)
	}
	if err := kd.Validate("yes"); err == nil {
		t.Error("expected validate 'yes' to fail")
	}
}

func TestTasksKeysValidation(t *testing.T) {
	for _, k := range []string{"tasks.timezone", "tasks.maintenance_window", "tasks.min_free_disk_gb", "tasks.database_on_data_volume", "tasks.geodata_max_runtime_hours"} {
		kd, ok := KeysByKey[k]
		if !ok {
			t.Fatalf("missing key %q", k)
		}
		if err := kd.Validate(kd.Default); err != nil {
			t.Errorf("default of %q invalid: %v", k, err)
		}
	}
	bad := map[string][]string{
		"tasks.timezone":                  {"", "Mars/Base", "Local"},
		"tasks.maintenance_window":        {`{"enabled":true,"start":"02:00","end":"02:00"}`, `{"enabled":true,"start":"2am","end":"06:00"}`, `nope`, `{"enabled":true,"start":"00:00","end":"06:00","x":1}`},
		"tasks.min_free_disk_gb":          {"-1", "x"},
		"tasks.database_on_data_volume":   {"yes"},
		"tasks.geodata_max_runtime_hours": {"-1", "721", "x"},
	}
	for k, vals := range bad {
		for _, v := range vals {
			if err := KeysByKey[k].Validate(v); err == nil {
				t.Errorf("%s accepted %q", k, v)
			}
		}
	}
	w, err := ParseMaintenanceWindow(`{"enabled":true,"start":"22:00","end":"04:00"}`)
	if err != nil || !w.Enabled || w.Start != "22:00" || w.End != "04:00" {
		t.Fatalf("parse window = %+v, %v", w, err)
	}
}

func TestGeodataMaxBBoxValidation(t *testing.T) {
	kd, ok := KeysByKey["geodata.max_bbox_sq_deg"]
	if !ok || kd.Group != "geodata" {
		t.Fatalf("geodata.max_bbox_sq_deg missing or in the wrong group: %+v", kd)
	}
	if n, err := ParseGeodataMaxBBoxSqDeg(kd.Default); err != nil || n != 25 {
		t.Fatalf("default = %v, %v", n, err)
	}
	for _, v := range []string{"0.0025", "1", "12.5", "100", "400"} {
		if err := kd.Validate(v); err != nil {
			t.Errorf("rejected %q: %v", v, err)
		}
	}
	for _, v := range []string{"", "x", "0", "-1", "0.001", "400.5", "61200", "NaN", "Inf", "1e9"} {
		if err := kd.Validate(v); err == nil {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestGeodataDefaultsValidation(t *testing.T) {
	kd, ok := KeysByKey["geodata.defaults"]
	if !ok || kd.Group != "geodata" {
		t.Fatalf("geodata.defaults missing or in the wrong group: %+v", kd)
	}
	if err := kd.Validate(kd.Default); err != nil {
		t.Fatalf("default invalid: %v", err)
	}
	// Every feature except offline_map: new areas get no offline map unless
	// an admin changes the server standard.
	d, err := ParseGeodataDefaults(kd.Default)
	wantFeatures := slices.DeleteFunc(slices.Clone(GeodataFeatureKeys), func(f string) bool { return f == "offline_map" })
	if err != nil || !d.AutoUpdate || !slices.Equal(d.Features, wantFeatures) {
		t.Fatalf("parse default = %+v, %v; want features %v", d, err, wantFeatures)
	}
	if err := kd.Validate(`{"features":["offline_map"],"auto_update":true}`); err != nil {
		t.Fatalf("map only rejected: %v", err)
	}
	if err := kd.Validate(`{"features":["routing_brouter"],"auto_update":false}`); err != nil {
		t.Fatalf("subset rejected: %v", err)
	}
	for _, v := range []string{
		``,
		`nope`,
		`{"features":["osm_data"]}`,
		`{"features":[],"auto_update":true}`,
		`{"auto_update":true}`,
		`{"features":["maps"],"auto_update":true}`,
		`{"features":["osm_data","osm_data"],"auto_update":true}`,
		`{"features":["osm_data"],"auto_update":true,"x":1}`,
	} {
		if err := kd.Validate(v); err == nil {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestGeodataDerivedSettingsValidation(t *testing.T) {
	for _, tc := range []struct {
		key     string
		def     string
		offered *[]string
		bad     []string
	}{
		{GeodataDerivedRebuildKey, DerivedRebuildManual, &OfferedDerivedRebuild, []string{"", "weekly", "Manual", " manual"}},
		{GeodataBRouterModeKey, BRouterModeDownload, &OfferedBRouterModes, []string{"", "local", "Build", "download "}},
	} {
		kd, ok := KeysByKey[tc.key]
		if !ok || kd.Group != "geodata" || kd.Default != tc.def {
			t.Fatalf("%s missing, in the wrong group or with the wrong default: %+v", tc.key, kd)
		}
		for _, v := range *tc.offered {
			if err := kd.Validate(v); err != nil {
				t.Errorf("%s: offered %q refused: %v", tc.key, v, err)
			}
		}
		for _, v := range tc.bad {
			if err := kd.Validate(v); err == nil {
				t.Errorf("%s: accepted %q", tc.key, v)
			}
		}
		// A value this version no longer offers is refused.
		saved := *tc.offered
		*tc.offered = []string{tc.def}
		for _, v := range saved {
			if err := kd.Validate(v); (err == nil) != (v == tc.def) {
				t.Errorf("%s: restricted offer, %q: err = %v", tc.key, v, err)
			}
		}
		*tc.offered = saved
	}
}

func TestGeodataOfflineSettings(t *testing.T) {
	days, ok := KeysByKey[GeodataOfflineRefreshDaysKey]
	if !ok || days.Group != "geodata" || days.Default != "30" || days.Encrypted || days.EnvVar != "" {
		t.Fatalf("%s = %+v", GeodataOfflineRefreshDaysKey, days)
	}
	budget, ok := KeysByKey[GeodataOfflineMoveBudgetGBKey]
	if !ok || budget.Group != "geodata" || budget.Default != "20" || budget.Encrypted || budget.EnvVar != "" {
		t.Fatalf("%s = %+v", GeodataOfflineMoveBudgetGBKey, budget)
	}
	for _, tc := range []struct {
		kd   KeyDef
		v    string
		want bool
	}{
		{days, "30", true}, {days, "7", true}, {days, "365", true},
		{days, "6", false}, {days, "366", false}, {days, "0", false}, {days, "", false}, {days, "30.5", false}, {days, "x", false},
		{budget, "20", true}, {budget, "0", true}, {budget, "100000", true},
		{budget, "-1", false}, {budget, "100001", false}, {budget, "", false}, {budget, "1.5", false},
	} {
		if err := tc.kd.Validate(tc.v); (err == nil) != tc.want {
			t.Errorf("%s %q: err %v, want ok %v", tc.kd.Key, tc.v, err, tc.want)
		}
	}
	if n, err := ParseGeodataOfflineRefreshDays(" 45 "); err != nil || n != 45 {
		t.Errorf("refresh days = %d, %v", n, err)
	}
	if n, err := ParseGeodataOfflineMoveBudgetGB("0"); err != nil || n != 0 {
		t.Errorf("move budget = %d, %v", n, err)
	}
}

func TestGeodataRequestsEnabledValidation(t *testing.T) {
	kd, ok := KeysByKey[GeodataRequestsEnabledKey]
	if !ok || kd.Group != "geodata" || kd.Default != "false" {
		t.Fatalf("%s missing, in the wrong group or not off by default: %+v", GeodataRequestsEnabledKey, kd)
	}
	for _, v := range []string{"true", "false"} {
		if err := kd.Validate(v); err != nil {
			t.Errorf("%q rejected: %v", v, err)
		}
	}
	for _, v := range []string{"", "1", "yes", "TRUE"} {
		if err := kd.Validate(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}
