package offlinemap

import (
	"context"
	"testing"
)

func TestAvailable_LegacyWithoutDatabase(t *testing.T) {
	ctx := context.Background()
	if !Available(ctx, nil, writeLegacy(t, legacyArchive(t))) {
		t.Fatal("valid legacy archive not available")
	}
	if Available(ctx, nil, writeLegacy(t, nil)) {
		t.Fatal("available without overview or legacy archive")
	}
	if Available(ctx, nil, "") {
		t.Fatal("available without tiles directory")
	}
}
