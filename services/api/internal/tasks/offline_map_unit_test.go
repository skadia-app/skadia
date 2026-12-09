package tasks

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestOfflineMapVolumeIsPartOfTheDefault(t *testing.T) {
	if !slices.Contains(AllVolumes, VolumeOfflineMap) {
		t.Fatalf("AllVolumes = %v lacks %q", AllVolumes, VolumeOfflineMap)
	}
	v, err := ParseVolumes("")
	if err != nil || !slices.Contains(v, VolumeOfflineMap) {
		t.Fatalf("default volumes = %v, %v", v, err)
	}
	v, err = ParseVolumes("Offline_Map, osm")
	if err != nil || !slices.Equal(v, []string{VolumeOfflineMap, VolumeOSM}) {
		t.Fatalf("explicit volumes = %v, %v", v, err)
	}
}

func TestOfflineMapResourceClassIsAccepted(t *testing.T) {
	c := NewCatalog()
	c.Register(Definition{
		Key: "offline.map", Run: func(context.Context, RunContext) error { return nil }, MaxRuntime: time.Hour,
		Resource: ResourceOfflineMap, NeedsVolumes: []string{VolumeOfflineMap},
	})
	if d, ok := c.Lookup("offline.map"); !ok || d.Resource != ResourceOfflineMap {
		t.Fatalf("definition = %+v", d)
	}
}

func TestWindowAppliesToGeodataAndOfflineMap(t *testing.T) {
	for class, want := range map[string]bool{
		ResourceNone: false, ResourceUserBulk: false, ResourceGeodata: true, ResourceOfflineMap: true,
	} {
		if got := windowApplies(class); got != want {
			t.Errorf("windowApplies(%q) = %v, want %v", class, got, want)
		}
	}
}
