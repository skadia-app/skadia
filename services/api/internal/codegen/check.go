// Package codegen checks generated files without rewriting them.
package codegen

import (
	"bytes"
	"fmt"
	"os"
	"strings"
)

// CheckFile compares exact bytes and includes the caller's regeneration hint on drift.
func CheckFile(path string, want []byte, regenerate string) error {
	got, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read generated file %s: %w", path, err)
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s is stale; run %s\n%s", path, regenerate, unifiedDiff(path, got, want))
	}
	return nil
}

func unifiedDiff(path string, got, want []byte) string {
	gotLines := splitLines(got)
	wantLines := splitLines(want)

	prefix := 0
	for prefix < len(gotLines) && prefix < len(wantLines) && gotLines[prefix] == wantLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(gotLines)-prefix &&
		suffix < len(wantLines)-prefix &&
		gotLines[len(gotLines)-1-suffix] == wantLines[len(wantLines)-1-suffix] {
		suffix++
	}

	gotChangeEnd := len(gotLines) - suffix
	wantChangeEnd := len(wantLines) - suffix
	contextStart := max(0, prefix-3)
	contextEnd := min(len(wantLines), wantChangeEnd+3)

	var diff strings.Builder
	fmt.Fprintf(&diff, "--- %s\n+++ expected\n@@\n", path)
	for _, line := range gotLines[contextStart:prefix] {
		fmt.Fprintf(&diff, " %s\n", line)
	}
	for _, line := range gotLines[prefix:gotChangeEnd] {
		fmt.Fprintf(&diff, "-%s\n", line)
	}
	for _, line := range wantLines[prefix:wantChangeEnd] {
		fmt.Fprintf(&diff, "+%s\n", line)
	}
	for _, line := range wantLines[wantChangeEnd:contextEnd] {
		fmt.Fprintf(&diff, " %s\n", line)
	}
	return strings.TrimRight(diff.String(), "\n")
}

func splitLines(data []byte) []string {
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// Output pairs a generated path with its expected bytes.
type Output struct {
	Path string
	Want []byte
}

// CheckFiles reports every failure in output order.
func CheckFiles(outputs []Output, regenerate string) error {
	var failures []string
	for _, output := range outputs {
		if err := CheckFile(output.Path, output.Want, regenerate); err != nil {
			failures = append(failures, err.Error())
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("generated files are stale:\n\n%s", strings.Join(failures, "\n\n"))
	}
	return nil
}
