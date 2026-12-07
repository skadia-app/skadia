package editor

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func auditTrim(start, end string) AuditEdit {
	raw, _ := json.Marshal(map[string]string{"trim_start": start, "trim_end": end})
	return AuditEdit{Type: AuditEditTrim, Data: raw}
}

func auditSplit(at string, part int) AuditEdit {
	raw, _ := json.Marshal(map[string]any{"split_at": at, "part": part})
	return AuditEdit{Type: AuditEditSplit, Data: raw}
}

func TestResolveWindow(t *testing.T) {
	ts := func(s string) *time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return &v
	}
	tests := []struct {
		name     string
		edits    []AuditEdit
		wantOK   bool
		from, to *time.Time
	}{
		{name: "no edits"},
		{name: "fusion only", edits: []AuditEdit{{Type: "fusion_merge", Data: []byte(`{}`)}}},
		{
			name:   "trim",
			edits:  []AuditEdit{auditTrim("2021-06-13T07:05:00Z", "2021-06-13T07:15:00Z")},
			wantOK: true, from: ts("2021-06-13T07:05:00Z"), to: ts("2021-06-13T07:15:00Z"),
		},
		{
			name: "later trim replaces earlier",
			edits: []AuditEdit{
				auditTrim("2021-06-13T07:05:00Z", "2021-06-13T07:15:00Z"),
				auditTrim("2021-06-13T07:02:00Z", "2021-06-13T07:10:00Z"),
			},
			wantOK: true, from: ts("2021-06-13T07:02:00Z"), to: ts("2021-06-13T07:10:00Z"),
		},
		{
			name:   "split part 1 ends at split",
			edits:  []AuditEdit{auditSplit("2021-06-13T07:20:00.500Z", 1)},
			wantOK: true, to: ts("2021-06-13T07:20:00.500Z"),
		},
		{
			name:   "split part 2 starts at split",
			edits:  []AuditEdit{auditSplit("2021-06-13T07:20:00Z", 2)},
			wantOK: true, from: ts("2021-06-13T07:20:00Z"),
		},
		{
			name: "split after trim keeps trim start",
			edits: []AuditEdit{
				auditTrim("2021-06-13T07:05:00Z", "2021-06-13T07:25:00Z"),
				auditSplit("2021-06-13T07:15:00Z", 1),
			},
			wantOK: true, from: ts("2021-06-13T07:05:00Z"), to: ts("2021-06-13T07:15:00Z"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, ok, err := ResolveWindow(tt.edits)
			if err != nil {
				t.Fatalf("ResolveWindow: %v", err)
			}
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !sameBound(w.From, tt.from) || !sameBound(w.To, tt.to) {
				t.Errorf("window = [%v, %v], want [%v, %v]", w.From, w.To, tt.from, tt.to)
			}
		})
	}
}

func TestResolveWindowRejectsInvalidEdits(t *testing.T) {
	for name, edits := range map[string][]AuditEdit{
		"bad trim time":  {auditTrim("yesterday", "2021-06-13T07:15:00Z")},
		"missing bound":  {{Type: AuditEditTrim, Data: []byte(`{"trim_start":"2021-06-13T07:05:00Z"}`)}},
		"bad split part": {auditSplit("2021-06-13T07:20:00Z", 3)},
		"inverted": {
			auditTrim("2021-06-13T07:05:00Z", "2021-06-13T07:15:00Z"),
			auditSplit("2021-06-13T07:02:00Z", 1),
		},
	} {
		if _, _, err := ResolveWindow(edits); !errors.Is(err, ErrInvalidEditWindow) {
			t.Errorf("%s: err = %v, want ErrInvalidEditWindow", name, err)
		}
	}
}

func sameBound(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}
