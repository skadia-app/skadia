package routing

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestDefaultPredicates(t *testing.T) {
	empty := ""

	tests := []struct {
		profile string
		want    []sport.Predicate
	}{
		{
			profile: "mtb",
			want:    []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}},
		},
		{
			profile: "gravel",
			want:    []sport.Predicate{{Sport: "cycling", SubType: new("gravel_cycling")}},
		},
		{
			profile: "road",
			want: []sport.Predicate{
				{Sport: "cycling", SubType: &empty},
				{Sport: "cycling", SubType: new("road")},
				{Sport: "cycling", SubType: new("gravel_cycling")},
			},
		},
		{
			profile: "trekking",
			want: []sport.Predicate{
				{Sport: "cycling", SubType: &empty},
				{Sport: "cycling", SubType: new("road")},
				{Sport: "cycling", SubType: new("mixed_surface")},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.profile, func(t *testing.T) {
			got := DefaultPredicates(tt.profile)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("DefaultPredicates(%q) = %#v, want %#v", tt.profile, got, tt.want)
			}
		})
	}
}

func TestLoadProfilesFromDirFillsAndValidatesPredicates(t *testing.T) {
	root := findProjectRoot()
	if root == "" {
		t.Fatal("could not find project root")
	}
	profiles, err := LoadProfilesFromDir(filepath.Join(root, "config", "badrouter"))
	if err != nil {
		t.Fatalf("LoadProfilesFromDir() error = %v", err)
	}

	mtb := profiles["mtb"]
	if !reflect.DeepEqual(mtb.Predicates, []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}}) {
		t.Fatalf("mtb predicates = %#v", mtb.Predicates)
	}
	if !reflect.DeepEqual(mtb.SportTypes, []string{"cycling"}) {
		t.Fatalf("mtb sport types = %#v, want canonical [cycling]", mtb.SportTypes)
	}
}

// Installations can have profile files from before the setting for ferries.
func TestLoadBuiltinProfiles_FerriesAreOnUnlessSwitchedOff(t *testing.T) {
	old := loadedBuiltins.Load()
	t.Cleanup(func() { loadedBuiltins.Store(old) })
	current, err := BuiltinProfile("hiking")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		inFile *bool
		want   bool
	}{{nil, true}, {new(true), true}, {new(false), false}} {
		current.AllowFerries = tc.inFile
		data, err := json.Marshal(current)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "hiking.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadBuiltinProfiles(dir); err != nil {
			t.Fatal(err)
		}
		loaded, err := BuiltinProfile("hiking")
		if err != nil {
			t.Fatal(err)
		}
		open := !builtCosts(t, ProfileConfig{Profile: "hiking"}).EdgeCost(graph.EncodeOSMTags(testFerry), 0).Blocked()
		if loaded.AllowFerries == nil || *loaded.AllowFerries != tc.want || open != tc.want {
			t.Errorf("file %s: setting %v, ferries open %v, want %v", data, loaded.AllowFerries, open, tc.want)
		}
	}
}

func TestBuiltinProfileFilesDoNotStoreGenericSubtypeSentinel(t *testing.T) {
	root := findProjectRoot()
	if root == "" {
		t.Fatal("could not find project root")
	}
	matches, err := filepath.Glob(filepath.Join(root, "config", "badrouter", "*.json"))
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	for _, path := range matches {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			var cfg ProfileConfig
			if err := json.Unmarshal(data, &cfg); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			for i, pred := range cfg.Predicates {
				if pred.SubType != nil && *pred.SubType == "generic" {
					t.Fatalf("predicate %d stores sub_type generic; use omitted sub_type for broad match or empty string for exact no-subtype", i)
				}
			}
		})
	}
}

func TestValidateProfileConfigRejectsInvalidPredicates(t *testing.T) {
	err := ValidateProfileConfig(ProfileConfig{
		Profile:    "mtb",
		Predicates: []sport.Predicate{{Sport: "cycling", SubType: new("does_not_exist")}},
	})
	if err == nil {
		t.Fatal("ValidateProfileConfig() expected invalid predicate error")
	}
}
