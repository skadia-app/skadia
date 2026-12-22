package main

import (
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigureLogging_CutsQuotedResponses(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	logger, writer, flags, stdout := slog.Default(), log.Writer(), log.Flags(), os.Stdout
	t.Cleanup(func() {
		slog.SetDefault(logger)
		log.SetOutput(writer)
		log.SetFlags(flags)
		os.Stdout = stdout
	})
	os.Stdout = file
	t.Setenv("LOG_LEVEL", "info")
	configureLogging()
	log.Print("before")
	log.Printf("Unsolicited response received on idle HTTP channel starting with %q; err=<nil>", "token=secret")
	raw, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, `"msg":"before"`) || !strings.Contains(got, "Unsolicited response") || strings.Contains(got, "secret") {
		t.Errorf("log: %s", got)
	}
}
