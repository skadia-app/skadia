package fitimport

import (
	"bytes"
	"encoding/hex"
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
)

// generatedApplicationID identifies Skadia as developer application in a
// recording it wrote. A merged recording keeps the file identity of its
// recorder, so the file ID alone does not tell it from a device file.
var generatedApplicationID, _ = hex.DecodeString("74ec75e9a60049e6a9f5717cb4d6dd16")

// GeneratedApplicationID returns the application ID for a file writer.
func GeneratedApplicationID() []byte { return bytes.Clone(generatedApplicationID) }

// IsGeneratedApplication reports whether a developer application is Skadia.
func IsGeneratedApplication(id []byte) bool { return bytes.Equal(id, generatedApplicationID) }

// generated reports whether Skadia wrote the file.
func (m fitActivityMessages) generated() bool {
	if m.fileId != nil && m.fileId.Manufacturer == typedef.ManufacturerDevelopment && m.fileId.ProductName == "Skadia" {
		return true
	}
	for _, d := range m.devDataIds {
		if IsGeneratedApplication(d.ApplicationId) {
			return true
		}
	}
	return false
}

// FractionalRecordTime adds the fraction of a second a record carries beside
// its timestamp in whole seconds.
func FractionalRecordTime(record *mesgdef.Record) time.Time {
	if record.Time128 == basetype.Uint8Invalid || record.Time128 > 127 {
		return record.Timestamp
	}
	return record.Timestamp.Add(time.Duration(record.Time128) * time.Second / 128)
}
