package agent

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A receipt becomes a document and workshop entries, so it takes both rights.
func TestUploadFormats(t *testing.T) {
	for _, c := range []struct {
		read, change []ReadScope
		want         string
	}{
		{[]ReadScope{"gear", "documents"}, []ReadScope{"gear"}, "pdf"},
		{[]ReadScope{"gear"}, []ReadScope{"gear"}, ""},
		{[]ReadScope{"gear", "documents"}, nil, ""},
		{[]ReadScope{"documents", "activities"}, []ReadScope{"activities"}, "fit gpx tcx"},
		{[]ReadScope{"routes", "gear", "documents"}, []ReadScope{"routes", "gear"}, "gpx pdf"},
	} {
		limits := UploadFormats(NewAccessRights(AccessSettings{ReadScopes: c.read, WriteScopes: c.change}))
		if got := strings.Join(slices.Sorted(maps.Keys(limits)), " "); got != c.want {
			t.Errorf("read %q, change %q: %q, want %q", c.read, c.change, got, c.want)
		}
		if size := limits["pdf"]; size != 0 && size != model.MaxGearDocumentBytes {
			t.Errorf("PDF up to %d bytes", size)
		}
	}
}
