package workshop

import (
	"encoding/json"
	"testing"
	"time"
)

func mergeTestOp(t *testing.T, seq int64, id string, at time.Time, kind string, target Target, e Effects) Operation {
	t.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return Operation{ID: id, RequestID: id, Sequence: seq, At: at, Kind: kind, Target: target, Data: data, Source: "manual", Version: 1}
}

func mergeTestIdentity(target Target, typeKey string) Effects {
	return Effects{Identity: &Identity{Name: target.ID, TypeKey: typeKey, Condition: "used",
		Definition: AssemblyDefinition{Target: target, TypeKey: typeKey}}}
}
