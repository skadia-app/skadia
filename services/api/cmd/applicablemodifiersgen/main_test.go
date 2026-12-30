package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckFileReportsDiffForStaleGeneratedOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "generated.go")
	if err := os.WriteFile(path, []byte("package old\n"), 0o644); err != nil {
		t.Fatalf("write stale file: %v", err)
	}
	err := checkFile(path, []byte("package new\n"))
	want := path + " is stale; run applicablemodifiersgen to regenerate\n--- " + path + "\n+++ expected\n@@\n-package old\n+package new"
	if err == nil || err.Error() != want {
		t.Fatalf("checkFile error = %v, want %q", err, want)
	}
}

func TestCheckFilePassesForCurrentOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "generated.go")
	content := []byte("package current\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := checkFile(path, content); err != nil {
		t.Fatalf("unexpected error for current output: %v", err)
	}
}
