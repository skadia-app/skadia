package garmin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// fitTimestamp reads the timestamp field (253), zero if missing or implausible.
func fitTimestamp(msg *proto.Message) time.Time {
	v := msg.FieldValueByNum(253)
	if v.Type() == proto.TypeUint32 && v.Valid(basetype.Uint32) {
		if ts := datetime.ToTime(v.Uint32()); !ts.Before(minSaneTimestamp) {
			return ts
		}
	}
	return time.Time{}
}

// firstFITTimestamp returns the first timestamp of a file, the zero time if it
// has none.
func firstFITTimestamp(messages []proto.Message) time.Time {
	for i := range messages {
		if ts := fitTimestamp(&messages[i]); !ts.IsZero() {
			return ts
		}
	}
	return time.Time{}
}

var errNoArchive = errors.New("file access failed")

// notArchivedError marks a file whose original could not be stored.
type notArchivedError struct{ cause error }

func (e notArchivedError) Error() string { return "archive original: " + e.cause.Error() }
func (e notArchivedError) Unwrap() error { return e.cause }

// storeHealthFIT archives a FIT file that is not an activity, once per user and
// content. Its name and folder follow ts, the time of its data. If that is the
// zero time, the creation time in the file counts. After an error the file must
// not be reported as imported: a caller may delete its source once it is.
func storeHealthFIT(ctx context.Context, fs shadowfs.ShadowFS, data []byte, userID, fileType string, ts time.Time) error {
	if fs == nil {
		return notArchivedError{errNoArchive}
	}
	if ts.IsZero() {
		if id, err := peekFITFileID(bytes.NewReader(data)); err == nil {
			ts = plausibleCreation(id)
		}
	}
	if ts.IsZero() {
		ts = time.Now()
	}
	ts = ts.UTC()
	_, err := fs.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "health",
		ContentType: "application/vnd.ant.fit",
		FileName:    fileType + "_" + ts.Format("20060102_150405") + ".fit",
		SizeBytes:   int64(len(data)),
		FileHash:    sha256hex(data),
		Tags: map[string]string{
			"type":  fileType,
			"year":  ts.Format("2006"),
			"month": ts.Format("01"),
			"day":   ts.Format("02"),
		},
		OncePerContent: true,
	}, bytes.NewReader(data))
	if err != nil {
		slog.Warn("storeHealthFIT: ShadowFS.Put failed", "type", fileType, "reason", importutil.LogReason(err))
		return notArchivedError{err}
	}
	return nil
}

func sha256hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}
