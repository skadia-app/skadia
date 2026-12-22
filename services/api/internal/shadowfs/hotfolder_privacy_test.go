package shadowfs

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestHotfolderDiagnostics(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	w := Watcher{callback: func(s string) error { return errors.New("detail " + s) }}
	w.processFile("/SyntheticFolder/PrivateName.gpx")
	if strings.Contains(buf.String(), "PrivateName") || !strings.Contains(buf.String(), "processing failed") {
		t.Errorf("unsafe or absent category: %s", buf.String())
	}
}
