package codegen

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckOutputGolden(t *testing.T) {
	for _, tc := range []struct{ name, got, want, diff string }{
		{"equal", "same\n", "same\n", ""},
		{"empty", "", "", ""},
		{"replace", "old\n", "new\n", "-old\n+new"},
		{"insert", "", "new\n", "+new"},
		{"delete", "old\n", "", "-old"},
		{"context", "a\nb\nc\nd\nold\ne\nf\ng\nh\n", "a\nb\nc\nd\nnew\ne\nf\ng\nh\n", " b\n c\n d\n-old\n+new\n e\n f\n g"},
		{"separated changes", "a\nx\nmid\ny\nz\n", "a\nX\nmid\nY\nz\n", " a\n-x\n-mid\n-y\n+X\n+mid\n+Y\n z"},
		{"trailing newline", "line", "line\n", " line"},
		{"empty newline", "", "\n", ""},
		{"blank lines", "x\n\n", "x\n", " x\n-"},
		{"crlf", "old\r\n", "new\r\n", "-old\r\n+new\r"},
		{"unicode", "Grün\n", "Blau\n", "-Grün\n+Blau"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "generated output.txt")
			if err := os.WriteFile(path, []byte(tc.got), 0o600); err != nil {
				t.Fatal(err)
			}
			err := CheckFile(path, []byte(tc.want), "generate-output")
			expected := ""
			if tc.got != tc.want {
				expected = fmt.Sprintf("%s is stale; run generate-output\n--- %s\n+++ expected\n@@", path, path)
				if tc.diff != "" {
					expected += "\n" + tc.diff
				}
			}
			actual := ""
			if err != nil {
				actual = err.Error()
			}
			if actual != expected {
				t.Fatalf("diagnostic mismatch:\ngot  %q\nwant %q", actual, expected)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.got {
				t.Fatal("check changed output")
			}
		})
	}
}

func TestCheckOutputReadError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.go")
	err := CheckFile(path, []byte("new\n"), "generate-output")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read error lost: %v", err)
	}
	if !strings.HasPrefix(err.Error(), "read generated file "+path+": ") {
		t.Fatalf("diagnostic = %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing output was created: %v", err)
	}
}

func TestCheckFilesPreservesFailureOrder(t *testing.T) {
	dir := t.TempDir()
	first, second, current := filepath.Join(dir, "z.go"), filepath.Join(dir, "a.ts"), filepath.Join(dir, "current.go")
	for _, path := range []string{first, second, current} {
		if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outputs := []Output{{first, []byte("new\n")}, {current, []byte("old\n")}, {second, []byte("next\n")}}
	want := "generated files are stale:\n\n" + first + " is stale; run generate-output\n--- " + first + "\n+++ expected\n@@\n-old\n+new\n\n" + second + " is stale; run generate-output\n--- " + second + "\n+++ expected\n@@\n-old\n+next"
	err := CheckFiles(outputs, "generate-output")
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if err := CheckFiles([]Output{{current, []byte("old\n")}}, "generate-output"); err != nil {
		t.Fatal(err)
	}
	if err := CheckFiles(nil, "generate-output"); err != nil {
		t.Fatal(err)
	}
}
