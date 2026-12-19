package garmin

import (
	"archive/zip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestFinishActivityZIPOpenClosesReaderOnError(t *testing.T) {
	reader, err := zip.OpenReader(writeActivityZIPOpenFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	wantErr := errors.New("synthetic open completion failure")
	got, err := finishActivityZIPOpen(reader, wantErr)
	if got != nil || err != wantErr {
		t.Fatalf("result = (%p, %v), want (nil, original error)", got, err)
	}
	// Close delegates to os.File; a second close must report it closed.
	if err := reader.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("reader was not closed on failure: second Close = %v", err)
	}
}

func TestFinishActivityZIPOpenPreservesNilReaderError(t *testing.T) {
	wantErr := errors.New("synthetic open failure")
	got, err := finishActivityZIPOpen(nil, wantErr)
	if got != nil || err != wantErr {
		t.Fatalf("result = (%p, %v), want (nil, original error)", got, err)
	}
}

func TestOpenActivityZIPHandsOffUsableReader(t *testing.T) {
	reader, err := openActivityZIP(writeActivityZIPOpenFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if reader == nil {
		t.Fatal("successful open returned no reader")
	}
	t.Cleanup(func() { _ = reader.Close() })
	if len(reader.File) != 1 || reader.File[0].Name != "track.txt" {
		t.Fatal("successful open did not preserve the synthetic member")
	}
	member, err := reader.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(member)
	closeErr := member.Close()
	if readErr != nil || closeErr != nil || string(data) != "synthetic activity" {
		t.Fatalf("member = %q, read error = %v, close error = %v", data, readErr, closeErr)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("caller could not close owned reader: %v", err)
	}
}

func writeActivityZIPOpenFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "activity.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	writer := zip.NewWriter(file)
	member, err := writer.Create("track.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(member, "synthetic activity"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}
