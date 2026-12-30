package importer

import (
	"context"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type importPublicationProbe struct {
	calls    []string
	uploaded []event.ActivityUploadedEvent
}

func (p *importPublicationProbe) PublishActivityUploaded(e event.ActivityUploadedEvent) error {
	p.calls = append(p.calls, "uploaded")
	p.uploaded = append(p.uploaded, e)
	return nil
}

func (p *importPublicationProbe) PublishAnalyticsInvalidate(_ string) error {
	p.calls = append(p.calls, "analytics")
	return nil
}

func TestPublishImportResultsNotificationAndSidecarOrder(t *testing.T) {
	for _, tc := range []struct {
		name             string
		rowsReady, child bool
		want             []string
	}{
		{name: "complete recording", rowsReady: true, want: []string{"uploaded", "analytics", "meta", "refresh"}},
		{name: "incomplete rows", want: []string{"analytics", "meta", "refresh"}},
		{name: "multisport child", rowsReady: true, child: true, want: []string{"uploaded", "analytics"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &importPublicationProbe{}
			activity := &model.Activity{SportType: "running", FileID: new("synthetic-file")}
			if tc.child {
				activity.ParentID = new("synthetic-parent")
			}
			s := &Service{
				ActivityUploadedPublisher: probe,
				AnalyticsInvalidator:      probe,
				metaCompanionWriter: func(_ context.Context, _, _, fileID string, _ *model.ActivityData, _ *model.Activity) {
					if fileID != "synthetic-file" {
						t.Errorf("unexpected sidecar file: %q", fileID)
					}
					probe.calls = append(probe.calls, "meta")
				},
				ActivityFileRefresher: func(_ context.Context, _, _, fileID string) {
					if fileID != "synthetic-file" {
						t.Errorf("unexpected refresh file: %q", fileID)
					}
					probe.calls = append(probe.calls, "refresh")
				},
			}
			data := &model.ActivityData{}
			s.publishImportResults(context.Background(), "synthetic-user", "synthetic-activity", "", data, data, activity, tc.rowsReady)
			if !slices.Equal(probe.calls, tc.want) {
				t.Fatalf("publication order: %v, want %v", probe.calls, tc.want)
			}
			if tc.rowsReady {
				want := event.ActivityUploadedEvent{ActivityID: "synthetic-activity", UserID: "synthetic-user", SportType: "running"}
				if len(probe.uploaded) != 1 || probe.uploaded[0] != want {
					t.Fatalf("published events: %+v, want %+v", probe.uploaded, want)
				}
			}
		})
	}
}
