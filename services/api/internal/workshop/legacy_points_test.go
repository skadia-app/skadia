package workshop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every review point a takeover or the maintenance ledger can raise is
// described, so the client never has to guess its subject or next step.
func TestLegacyPointsAreDescribed(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	raised := regexp.MustCompile(`(?:[a-z.]*conflict\(.*, |rejectOverlaps\(.*, |LegacyConflict\{.*Code: )"([a-z_]+)"`)
	found := map[string]bool{LegacyInvalidTotal: true, LegacyPositionsUnresolved: true, LegacyUnfitPlace: true}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range raised.FindAllStringSubmatch(string(source), -1) {
			found[match[1]] = true
		}
	}
	for code := range found {
		if _, ok := legacyPoints[code]; !ok {
			t.Errorf("%s is not described", code)
		}
	}
	for code := range legacyPoints {
		if !found[code] {
			t.Errorf("%s is never raised", code)
		}
	}
}

// A point ends with the entry that settles it, and only with that one.
func TestLegacyPointsEndWithTheirAnswer(t *testing.T) {
	loose, moved := legacyItem("loose", "bike", ""), legacyItem("moved", "bike", "front")
	worn := legacyItem("worn", "bike", "")
	worn.RemovedAt = legacyAt(5)
	report, _ := legacyReport(t, LegacyEvidence{
		Items: []LegacyItem{legacyItem("bike", "", ""), loose, moved, worn},
		Locations: []LegacyLocation{
			{ID: "l1", PartID: "moved", GearID: "bike", Start: legacyAt(1), End: legacyAt(6)},
			{ID: "l2", PartID: "moved", GearID: "bike", Start: legacyAt(1), End: legacyAt(6)},
			{ID: "l3", PartID: "moved", GearID: "bike", Start: legacyAt(4)},
		},
	})
	data, err := json.Marshal(Effects{Legacy: &report.Takeover, Zone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	takeover := Operation{Kind: "takeover", ID: "initial", RequestID: "r0", Sequence: 1, Source: "legacy", At: report.At, Version: 1, Target: Target{"account", "owner"}, Data: data}
	entry := func(id, kind, part string, at time.Time, data string) Operation {
		return Operation{ID: id, Kind: kind, RequestID: id, Sequence: 2, Source: "manual", At: at, Version: 1, Target: Target{PartTarget, part}, Data: json.RawMessage(data)}
	}
	mount := func(part string, at time.Time) Operation {
		return entry("mount", "move", part, at, `{"moves":[{"partId":"`+part+`","gearId":"bike","slot":"rear"}]}`)
	}
	open := func(code, part string, later ...Operation) bool {
		t.Helper()
		p, err := Replay(append([]Operation{takeover}, later...))
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(p.Legacy.Conflicts, func(c LegacyConflict) bool { return c.Code == code && c.Target.ID == part })
		if i < 0 {
			t.Fatalf("%s of %s missing: %+v", code, part, p.Legacy.Conflicts)
		}
		return p.NewLegacyReview(UsageIndex{}, nil).Open(p.Legacy.Conflicts[i])
	}
	cancel := entry("undo", "cancel", "loose", legacyAt(12), `{}`)
	cancel.Sequence, cancel.Supersedes = 3, "mount"
	for _, c := range []struct {
		name, code, part string
		later            []Operation
		open             bool
	}{
		{"without an answer", "unconfirmed_mount", "loose", nil, true},
		{"mount recorded", "unconfirmed_mount", "loose", []Operation{mount("loose", legacyAt(12))}, false},
		{"mount of another part", "unconfirmed_mount", "loose", []Operation{mount("worn", legacyAt(12))}, true},
		{"mount cancelled", "unconfirmed_mount", "loose", []Operation{mount("loose", legacyAt(12)), cancel}, true},
		{"repeated evidence needs nothing", "duplicate_location", "moved", nil, false},
		{"status without an answer", "status_conflict", "worn", nil, true},
		{"status recorded", "status_conflict", "worn", []Operation{entry("s", "status", "worn", legacyAt(5), `{"state":"stored"}`)}, false},
	} {
		if got := open(c.code, c.part, c.later...); got != c.open {
			t.Errorf("%s: open %v", c.name, got)
		}
	}
}

func TestLegacyPointAboutGearOpensTheGear(t *testing.T) {
	gear := LegacyConflict{Target: Target{GearTarget, "bike"}, Code: "swap_conflict"}.Described()
	part := LegacyConflict{Target: Target{PartTarget, "tire"}, Code: "swap_conflict"}.Described()
	unknown := LegacyConflict{Target: Target{PartTarget, "tire"}, Code: "later_code"}.Described()
	if gear.Action != LegacyActionOpen || part.Action != LegacyActionMount || part.Subject != LegacyMountPoint ||
		unknown.Action != LegacyActionOpen || unknown.Subject != LegacyOtherPoint {
		t.Fatalf("%+v, %+v, %+v", gear, part, unknown)
	}
}
