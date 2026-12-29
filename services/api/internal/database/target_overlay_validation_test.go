package database

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestTargetOverlaySupportedValues(t *testing.T) {
	tests := []struct {
		name     string
		validate func(string) error
		values   []string
	}{
		{"subject", validateOverlaySubjectKind, []string{"course", "route_publication", "place", "region", "collection"}},
		{"observation", validateObservationType, []string{"matched_traversal", "visit", "dwell", "check_in", "completion"}},
		{"report", validateReportType, []string{"condition", "issue", "warning", "trail_work", "closure", "metadata"}},
		{"status", validateReportStatus, []string{"open", "resolved", "rejected", "superseded", "informational", "redacted"}},
		{"content", validateUserContentKind, []string{"comment", "rating", "save", "completion", "check_in"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, value := range tt.values {
				t.Run(value, func(t *testing.T) {
					for _, input := range []string{value, " \t" + value + "\n"} {
						if err := tt.validate(input); err != nil {
							t.Fatalf("validate(%q): %v", input, err)
						}
					}
				})
			}
		})
	}
}

func TestTargetOverlayRatingPayload(t *testing.T) {
	for _, payload := range []string{
		`{"rating":1}`,
		`{"rating":5}`,
		`{"rating":3.5}`,
		`{"rating":4,"comment":"dry surface"}`,
	} {
		t.Run(payload, func(t *testing.T) {
			if err := validateRatingPayload(json.RawMessage(payload)); err != nil {
				t.Fatalf("validateRatingPayload(%s): %v", payload, err)
			}
		})
	}
}

func TestTargetOverlayInputValues(t *testing.T) {
	t.Run("report", func(t *testing.T) {
		if err := validateCreateTargetReportInput(model.CreateTargetReportInput{
			SubjectKind: " place ", SubjectID: "fixture-place", ReportType: " condition ",
			Description: "Dry surface",
		}); err != nil {
			t.Fatalf("validateCreateTargetReportInput: %v", err)
		}
	})
	t.Run("observation", func(t *testing.T) {
		if err := validateCreateTargetObservationInput(model.CreateTargetActivityObservationInput{
			SubjectKind: " region ", SubjectID: "fixture-region", ObservationType: " visit ",
			SourceType: "manual", SourceID: "fixture-source", SourceOccurrenceKey: "fixture-occurrence",
		}); err != nil {
			t.Fatalf("validateCreateTargetObservationInput: %v", err)
		}
	})
	t.Run("rating", func(t *testing.T) {
		if err := validateCreateTargetUserContentInput(model.CreateTargetUserContentInput{
			SubjectKind: " course ", SubjectID: "fixture-course", ContentKind: " rating ",
			Payload: json.RawMessage(`{"rating":2.5}`),
		}); err != nil {
			t.Fatalf("validateCreateTargetUserContentInput: %v", err)
		}
	})
	t.Run("comment", func(t *testing.T) {
		if err := validateCreateTargetUserContentInput(model.CreateTargetUserContentInput{
			SubjectKind: "place", SubjectID: "fixture-place", ContentKind: "comment",
			Payload: json.RawMessage(`{"text":"Dry surface"}`),
		}); err != nil {
			t.Fatalf("validateCreateTargetUserContentInput: %v", err)
		}
	})
}

func TestTargetOverlayRawJSONDefault(t *testing.T) {
	tests := []struct {
		name     string
		raw      json.RawMessage
		fallback string
		want     string
	}{
		{"nil object", nil, `{}`, `{}`},
		{"empty array", json.RawMessage{}, `[]`, `[]`},
		{"null object", json.RawMessage(`null`), `{}`, `{}`},
		{"object", json.RawMessage(`{"rating":4}`), `{}`, `{"rating":4}`},
		{"array", json.RawMessage(`["image"]`), `[]`, `["image"]`},
		{"whitespace preserved", json.RawMessage(" \n{}\t"), `[]`, " \n{}\t"},
		{"padded null preserved", json.RawMessage(" null "), `{}`, " null "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rawOrDefault(tt.raw, tt.fallback); string(got) != tt.want {
				t.Fatalf("rawOrDefault() = %q, want %q", got, tt.want)
			}
		})
	}
}
