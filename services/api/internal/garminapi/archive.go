package garminapi

import (
	"archive/zip"
	"bytes"
	"io"
	"path"
	"slices"
	"strings"
)

// maxArchiveEntries is far above the one file that Garmin packs.
const maxArchiveEntries = 100

// Recording is the file of an activity.
type Recording struct {
	Name string // without a folder
	Data []byte
}

// unpack returns the only recording in an archive. It reads at most limit
// bytes of it, whatever size the archive claims.
func unpack(archive []byte, limit int64) (Recording, error) {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return Recording{}, ErrDamagedArchive
	}
	if len(reader.File) > maxArchiveEntries {
		return Recording{}, ErrTooLarge
	}
	var found *zip.File
	for _, file := range reader.File {
		if !file.Mode().IsRegular() || !isRecording(file.Name) {
			continue
		}
		if found != nil {
			return Recording{}, ErrSeveralRecordings
		}
		found = file
	}
	if found == nil {
		return Recording{}, ErrNoRecording
	}
	content, err := found.Open()
	if err != nil {
		return Recording{}, ErrDamagedArchive
	}
	defer content.Close()
	data, err := io.ReadAll(io.LimitReader(content, limit+1))
	if int64(len(data)) > limit {
		return Recording{}, ErrTooLarge
	}
	if err != nil {
		return Recording{}, ErrDamagedArchive
	}
	return Recording{Name: path.Base(strings.ReplaceAll(found.Name, `\`, "/")), Data: data}, nil
}

func isRecording(name string) bool {
	return slices.Contains([]string{".fit", ".gpx", ".tcx"}, strings.ToLower(path.Ext(name)))
}
