package dataimport

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Value decisions may reference a group source activity and a rule device.
// When those targets are not part of the import, the reference becomes NULL
// and the decision itself is kept; a known target is remapped.
func TestPrepareRowValueDecisionOptionalRefs(t *testing.T) {
	srcUser, dstUser := uuid.NewString(), uuid.NewString()
	idMap := NewIDMap(srcUser, dstUser)

	oldActivity, newActivity := uuid.NewString(), uuid.NewString()
	oldSibling, newSibling := uuid.NewString(), uuid.NewString()
	oldDevice, newDevice := uuid.NewString(), uuid.NewString()
	idMap.Set(oldActivity, newActivity)
	idMap.Set(oldSibling, newSibling)
	idMap.Set(oldDevice, newDevice)

	spec := findSpec("activity_value_decisions", allTables())
	e := &Engine{}

	t.Run("known targets are remapped", func(t *testing.T) {
		row := map[string]any{
			"activity_id":        oldActivity,
			"user_id":            srcUser,
			"metric":             "distance",
			"source_activity_id": oldSibling,
			"rule_device_id":     oldDevice,
		}
		out := e.prepareRow(spec, row, idMap.Clone(), dstUser, nil, &[]deferredFK{}, nil)
		if out["source_activity_id"] != newSibling {
			t.Errorf("source_activity_id = %v, want %s", out["source_activity_id"], newSibling)
		}
		if out["rule_device_id"] != newDevice {
			t.Errorf("rule_device_id = %v, want %s", out["rule_device_id"], newDevice)
		}
		if out["activity_id"] != newActivity || out["user_id"] != dstUser {
			t.Errorf("activity_id/user_id = %v/%v, want %s/%s", out["activity_id"], out["user_id"], newActivity, dstUser)
		}
	})

	t.Run("missing targets become NULL", func(t *testing.T) {
		rowMap := idMap.Clone()
		row := map[string]any{
			"activity_id":        oldActivity,
			"user_id":            srcUser,
			"metric":             "elevation",
			"source_activity_id": uuid.NewString(),
			"rule_device_id":     uuid.NewString(),
		}
		out := e.prepareRow(spec, row, rowMap, dstUser, nil, &[]deferredFK{}, nil)
		if out["source_activity_id"] != nil {
			t.Errorf("source_activity_id = %v, want nil", out["source_activity_id"])
		}
		if out["rule_device_id"] != nil {
			t.Errorf("rule_device_id = %v, want nil", out["rule_device_id"])
		}
		if out["activity_id"] != newActivity {
			t.Errorf("activity_id = %v, want %s", out["activity_id"], newActivity)
		}
		if len(rowMap.NewIDSet()) != len(idMap.NewIDSet()) {
			t.Error("missing references generated new ID mappings")
		}
		if missingRequiredRef(spec.Name, out) {
			t.Error("a decision without its optional references must not be skipped")
		}
	})
}

// A device rule whose device is not part of the import is skipped with a
// warning instead of failing on an invented device ID.
func TestDeviceValueRuleWithoutDeviceIsSkipped(t *testing.T) {
	srcUser, dstUser := uuid.NewString(), uuid.NewString()
	idMap := NewIDMap(srcUser, dstUser)
	oldDevice, newDevice := uuid.NewString(), uuid.NewString()
	idMap.Set(oldDevice, newDevice)

	spec := findSpec("device_value_rules", allTables())
	e := &Engine{}

	known := e.prepareRow(spec, map[string]any{
		"user_id": srcUser, "device_id": oldDevice, "metric": "distance", "policy": "strict",
	}, idMap.Clone(), dstUser, nil, &[]deferredFK{}, nil)
	if known["device_id"] != newDevice {
		t.Errorf("device_id = %v, want %s", known["device_id"], newDevice)
	}
	if missingRequiredRef(spec.Name, known) {
		t.Error("rule with an imported device reported as missing its device")
	}

	missing := e.prepareRow(spec, map[string]any{
		"user_id": srcUser, "device_id": uuid.NewString(), "metric": "distance", "policy": "strict",
	}, idMap.Clone(), dstUser, nil, &[]deferredFK{}, nil)
	if missing["device_id"] != nil {
		t.Fatalf("device_id = %v, want nil", missing["device_id"])
	}
	// The skip happens before any database access, so no transaction is needed.
	res, err := e.insertRow(context.Background(), nil, spec, missing, idMap, "", dstUser, nil, nil, nil)
	if err != nil || res != skippedWithWarning {
		t.Errorf("insertRow = (%v, %v), want (skippedWithWarning, nil)", res, err)
	}
}

func TestActivityTagRemovalsMissingRequiredRefIsSkipped(t *testing.T) {
	srcUser, dstUser := uuid.NewString(), uuid.NewString()
	idMap := NewIDMap(srcUser, dstUser)
	oldAct, newAct := uuid.NewString(), uuid.NewString()
	oldTag, newTag := uuid.NewString(), uuid.NewString()
	idMap.Set(oldAct, newAct)
	idMap.Set(oldTag, newTag)

	spec := findSpec("activity_tag_removals", allTables())
	if spec.Name != "activity_tag_removals" || spec.Phase != 6 || spec.Conflict != cmInsert || !spec.IgnoreConflicts {
		t.Fatalf("unexpected activity_tag_removals spec: %+v", spec)
	}
	e := &Engine{}

	known := e.prepareRow(spec, map[string]any{
		"activity_id": oldAct,
		"tag_id":      oldTag,
	}, idMap.Clone(), dstUser, nil, &[]deferredFK{}, nil)
	if known["activity_id"] != newAct || known["tag_id"] != newTag {
		t.Fatalf("known remapped = (%v, %v), want (%s, %s)", known["activity_id"], known["tag_id"], newAct, newTag)
	}
	if missingRequiredRef(spec.Name, known) {
		t.Fatal("row with known activity_id and tag_id reported missing required ref")
	}

	for _, tc := range []struct {
		name string
		row  map[string]any
	}{
		{"unknown activity_id", map[string]any{"activity_id": uuid.NewString(), "tag_id": oldTag}},
		{"unknown tag_id", map[string]any{"activity_id": oldAct, "tag_id": uuid.NewString()}},
		{"blank tag_id", map[string]any{"activity_id": oldAct, "tag_id": "   "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := e.prepareRow(spec, tc.row, idMap.Clone(), dstUser, nil, &[]deferredFK{}, nil)
			if !missingRequiredRef(spec.Name, out) {
				t.Fatalf("%s: expected missingRequiredRef=true, row=%+v", tc.name, out)
			}
			res, err := e.insertRow(context.Background(), nil, spec, out, idMap, "", dstUser, nil, nil, nil)
			if err != nil || res != skippedWithWarning {
				t.Fatalf("%s: insertRow = (%v, %v), want (skippedWithWarning, nil)", tc.name, res, err)
			}
		})
	}
}
