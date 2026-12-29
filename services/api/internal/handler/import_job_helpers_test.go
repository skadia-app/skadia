package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestIsUserTempImportDirStrictPrefix(t *testing.T) {
	const userA = "00000000-0000-0000-0000-000000000001"
	const userB = "00000000-0000-0000-0000-000000000002"

	tmpRoot := os.TempDir()
	if importutil.IsUserTempImportDir(tmpRoot, userA) {
		t.Fatalf("IsUserTempImportDir(%q) = true, must never match OS temp root itself", tmpRoot)
	}
	if importutil.IsUserTempImportDir(filepath.Join(tmpRoot, "other-dir"), userA) {
		t.Fatal("IsUserTempImportDir matched unrelated temp subdirectory")
	}

	dirA, err := importutil.CreateUserTempImportDir(userA)
	if err != nil {
		t.Fatalf("CreateUserTempImportDir: %v", err)
	}
	defer os.RemoveAll(dirA)

	if !importutil.IsUserTempImportDir(dirA, userA) {
		t.Fatalf("IsUserTempImportDir(%q, userA) = false, want true", dirA)
	}
	if importutil.IsUserTempImportDir(dirA, userB) {
		t.Fatalf("IsUserTempImportDir(%q, userB) = true, want false", dirA)
	}
	if importutil.IsUserTempImportDir(dirA, "") {
		t.Fatalf("IsUserTempImportDir(%q, empty) = true, want false", dirA)
	}
	if importutil.IsUserTempImportDir(filepath.Join(dirA, "nested"), userA) {
		t.Fatal("IsUserTempImportDir matched nested child instead of direct temp dir")
	}

	if _, _, err := importutil.ValidateImportSourcePathForUser(tmpRoot, userA, nil); err == nil {
		t.Fatalf("ValidateImportSourcePathForUser(%q) succeeded, must reject bare OS temp root", tmpRoot)
	}
	cleaned, isTemp, err := importutil.ValidateImportSourcePathForUser(dirA, userA, nil)
	if err != nil || !isTemp || cleaned == "" {
		t.Fatalf("ValidateImportSourcePathForUser(%q, userA) = (%q, %v, %v), want valid temp dir", dirA, cleaned, isTemp, err)
	}
	if _, _, err := importutil.ValidateImportSourcePathForUser(dirA, userB, nil); err == nil {
		t.Fatalf("ValidateImportSourcePathForUser(%q, userB) succeeded, want error", dirA)
	}
}

func TestMakeProgressCallbacksPreservesCurrentTotal(t *testing.T) {
	var updates []string
	cb := importJobCallbacks{
		updateCurrentModule: func(_ context.Context, _, module string) error {
			updates = append(updates, module)
			return nil
		},
		updateModuleProgress: func(_ context.Context, _ string, _, _ int) error {
			return nil
		},
	}

	onProgress, _ := makeProgressCallbacks(t.Context(), cb, "test import", "job-1")
	onProgress(3, 10, "activities: 3/10")
	onProgress(2, 5, "privacy_zones")
	onProgress(4, 8, "")
	onProgress(0, 0, "profile")
	onProgress(3, 5, "activities: Secret.fit")
	onProgress(4, 5, "/srv/imports/Example")
	onProgress(0, 0, "arbitrary text")

	want := []string{
		"activities: 3/10",
		"privacy_zones: 2/5",
		"4/8",
		"profile",
		"activities: 3/5",
		"4/5",
		"",
	}
	if len(updates) != len(want) {
		t.Fatalf("updates = %v, want %v", updates, want)
	}
	for i := range want {
		if updates[i] != want[i] {
			t.Errorf("updates[%d] = %q, want %q", i, updates[i], want[i])
		}
	}
}

type diagnosticModule struct {
	name     string
	priority int
	results  []string
	err      error
}

func (m diagnosticModule) Name() string                     { return m.name }
func (m diagnosticModule) Description() string              { return "" }
func (m diagnosticModule) Priority() int                    { return m.priority }
func (m diagnosticModule) Detect(string) (bool, int, error) { return true, 1, nil }
func (m diagnosticModule) Import(context.Context, importutil.ImportParams[string]) (*importutil.ImportResult, error) {
	return &importutil.ImportResult{Errors: m.results}, m.err
}

func TestImportJobDiagnosticsRejectUntrustedModuleOutput(t *testing.T) {
	registry := importutil.NewRegistry[string]()
	registry.Register(diagnosticModule{name: "health", priority: 1, results: []string{
		"health sleep file 2 record 1 (sleep_start): invalid timestamp format",
		"health sleep file 2 record 1 (private): invalid timestamp format",
		"health sleep file 2 (json): file too large\n/private/name",
	}})
	registry.Register(diagnosticModule{name: "activities", priority: 2, results: []string{
		"activity row 4 (fit): storage quota exceeded",
		"activity row 5 (private): file not found",
		"private.fit",
		"unsupported format",
	}, err: importutil.FatalError(fmt.Errorf("private: %w", shadowfs.ErrStorageMaintenance))})
	registry.Register(diagnosticModule{name: "media", priority: 3})
	var starts, completed []string
	report, err := registry.RunModules(t.Context(), nil, importutil.ImportParams[string]{
		OnProgress:       func(_, _ int, module string) { starts = append(starts, module) },
		OnModuleComplete: func(_, _ int, module string) { completed = append(completed, module) },
	})
	if !errors.Is(err, importutil.ErrFatalImport) || !errors.Is(err, shadowfs.ErrStorageMaintenance) || strings.Contains(err.Error(), "private") {
		t.Fatalf("unclassified or unsafe fatal error: %v", err)
	}
	if !slices.Equal(starts, []string{"health", "activities"}) || !slices.Equal(completed, []string{"health"}) {
		t.Fatalf("started %v, completed %v", starts, completed)
	}
	want := []string{
		"health/health sleep file 2 record 1 (sleep_start): invalid timestamp format",
		"health: processing failed",
		"health: processing failed",
		"activities/activity row 4 (fit): storage quota exceeded",
		"activities: processing failed",
		"activities: processing failed",
		"activities: unsupported format",
		"activities: storage maintenance active",
	}
	if !slices.Equal(report.Errors, want) {
		t.Fatalf("diagnostics = %q, want %q", report.Errors, want)
	}
}

func TestImportJobCancellationDuringLastModule(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	registry := importutil.NewRegistry[string]()
	registry.Register(diagnosticModule{name: "health"})
	report, err := registry.RunModules(ctx, nil, importutil.ImportParams[string]{
		OnProgress:       func(_, _ int, _ string) { cancel() },
		OnModuleComplete: func(_, _ int, _ string) { t.Error("canceled module counted as completed") },
	})
	if !errors.Is(err, context.Canceled) || !slices.Equal(report.Errors, []string{"health: canceled"}) {
		t.Fatalf("errors = %v, %v, want canceled", report.Errors, err)
	}
}

func TestImportFileDiagnostics(t *testing.T) {
	for name, want := range map[string]string{"Example.MOV": "mov", "folder/example.fit.gz": "fit", "image.surname": "unknown"} {
		if got := importutil.FileFormatFromName(name); got != want {
			t.Errorf("%s format = %q, want %q", name, got, want)
		}
	}
	for msg, want := range map[string]string{"gpx has fewer than 2 track points": "missing track data", "unsupported format: private.file": "unsupported format", "private.file": "processing failed"} {
		if got := importutil.SafeErrorReason(errors.New(msg)); got != want {
			t.Errorf("%s reason = %q, want %q", msg, got, want)
		}
	}
}

func TestImportZipEntryBudgetRejectsTruncation(t *testing.T) {
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	file, err := writer.Create("example.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("[{}]")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(data.Bytes()), int64(data.Len()))
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := extractZipEntry(root, archive.File[0], 3); err == nil || importutil.SafeErrorReason(err) != "file too large" {
		t.Fatalf("entry exceeding extraction budget returned %v", err)
	}
	if _, err := root.Stat("example.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial entry should not be written: %v", err)
	}
	if n, err := extractZipEntry(root, archive.File[0], 4); err != nil || n != 4 {
		t.Fatalf("exact budget: wrote %d bytes, %v", n, err)
	}
}
