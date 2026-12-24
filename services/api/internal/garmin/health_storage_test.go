package garmin

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type recordingHealthStorage struct {
	shadowfs.ShadowFS
	entries []shadowfs.FileEntry
}

func (r *recordingHealthStorage) Put(_ context.Context, entry shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	r.entries = append(r.entries, entry)
	return shadowfs.FileRecord{}, nil
}

// An archived file belongs to the time of its data, else to the time it was
// created. Only a file without both gets the time of the import.
func TestStoreHealthFITNamesFileByItsOwnTime(t *testing.T) {
	created := time.Date(2026, 6, 14, 23, 30, 5, 0, time.UTC)
	measured := time.Date(2026, 6, 13, 1, 2, 3, 0, time.FixedZone("", 2*60*60))
	encode := func(created time.Time) []byte {
		raw, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.FileWorkout, created)})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for name, tc := range map[string]struct {
		data []byte
		at   time.Time
		want time.Time // zero: the import
	}{
		"time of the data":      {encode(created), measured, measured},
		"creation of the file":  {encode(created), time.Time{}, created},
		"no creation time":      {encode(time.Time{}), time.Time{}, time.Time{}},
		"implausible creation":  {encode(time.Date(1995, 1, 1, 0, 0, 0, 0, time.UTC)), time.Time{}, time.Time{}},
		"unreadable as a whole": {[]byte("not a FIT file"), time.Time{}, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			var storage recordingHealthStorage
			before := time.Now().UTC().Truncate(time.Second)
			if err := storeHealthFIT(t.Context(), &storage, tc.data, "user-1", "workout", tc.at); err != nil {
				t.Fatal(err)
			}
			entry := storage.entries[0]
			at, err := time.Parse("workout_20060102_150405.fit", entry.FileName)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want.IsZero() && (at.Before(before) || at.After(time.Now())) || !tc.want.IsZero() && !at.Equal(tc.want) {
				t.Errorf("name %s, want the time %v", entry.FileName, tc.want)
			}
			if day := entry.Tags["year"] + entry.Tags["month"] + entry.Tags["day"]; day != at.Format("20060102") {
				t.Errorf("folder of %s, name %s", day, entry.FileName)
			}
		})
	}
}
