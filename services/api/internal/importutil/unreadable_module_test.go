package importutil

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type detectFake struct {
	found       bool
	detectErr   error
	importFails bool
}

func (detectFake) Name() string        { return "gear" }
func (detectFake) Description() string { return "gear" }
func (detectFake) Priority() int       { return 1 }

func (f detectFake) Detect(struct{}) (bool, int, error) { return f.found, 0, f.detectErr }

func (f detectFake) Import(context.Context, ImportParams[struct{}]) (*ImportResult, error) {
	result := &ImportResult{}
	if f.importFails {
		result.Fail(FailedFileUnreadable, "bikes.csv", "gear file 1 (csv): invalid format")
	}
	return result, nil
}

// A part that cannot be read must not look like a part that is not there.
func TestUnreadableModuleIsOfferedAndReported(t *testing.T) {
	broken := errors.New("invalid format")
	for _, tt := range []struct {
		name     string
		module   detectFake
		detected string
		failed   int
	}{
		{"absent", detectFake{}, `[{"name":"gear","description":"gear","available":false,"item_count":0}]`, 0},
		{"unreadable", detectFake{detectErr: broken}, `[{"name":"gear","description":"gear","available":true,"item_count":0,"unreadable":true}]`, 1},
		{"reported by the import", detectFake{found: true, detectErr: broken, importFails: true}, `[{"name":"gear","description":"gear","available":true,"item_count":0,"unreadable":true}]`, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			registry := NewRegistry[struct{}]()
			registry.Register(tt.module)
			if got, err := json.Marshal(registry.Detect(struct{}{})); err != nil || string(got) != tt.detected {
				t.Errorf("detected %s, %v, want %s", got, err, tt.detected)
			}
			report, err := registry.RunModules(t.Context(), nil, ImportParams[struct{}]{})
			if err != nil {
				t.Fatal(err)
			}
			failed := 0
			for _, kind := range report.Kinds {
				failed += kind.Failed
			}
			if failed != tt.failed || len(report.Errors) != tt.failed {
				t.Errorf("report %+v, want %d failure", report, tt.failed)
			}
		})
	}
}
