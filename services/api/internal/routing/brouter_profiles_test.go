package routing

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestInstalledBRouterProfiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"trekking.brf", "custom-trail.brf", "all.brf", "running.brf", "bad name.brf", "lookups.dat"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "folder.brf"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := InstalledBRouterProfiles(dir)
	if err != nil || !slices.Equal(got, []string{"custom-trail", "trekking"}) {
		t.Fatalf("installed = %v, %v", got, err)
	}
	if got, err := InstalledBRouterProfiles(filepath.Join(dir, "absent")); err == nil {
		t.Fatalf("a missing directory reads as an installation: %v", got)
	}
	if got, err := InstalledBRouterProfiles(t.TempDir()); err != nil || len(got) != 0 {
		t.Fatalf("empty directory = %v, %v", got, err)
	}
}

func TestCanonicalBRouterProfile(t *testing.T) {
	for name, want := range map[string]string{"gravel": "gravel", "cycling-road": "fastbike", "shortest": "shortest", "custom-trail": ""} {
		if got, ok := CanonicalBRouterProfile(name); got != want || ok != (want != "") {
			t.Errorf("CanonicalBRouterProfile(%q) = %q, %v", name, got, ok)
		}
	}
}
