package handler

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	pdfcpuapi "github.com/pdfcpu/pdfcpu/pkg/api"
)

const pdfTextExtractTimeout = 30 * time.Second

// extractPDFText uses pdfcpu to extract content streams from PDF data.
// Returns concatenated text content, or empty string on failure.
func extractPDFText(ctx context.Context, pdfData []byte) string {
	if ctx == nil {
		ctx = context.Background()
	}
	extractCtx, cancel := context.WithTimeout(ctx, pdfTextExtractTimeout)
	defer cancel()
	if extractCtx.Err() != nil {
		return ""
	}

	tmpDir, err := os.MkdirTemp("", "pdfcpu-extract-*")
	if err != nil {
		slog.Warn("pdfcpu: failed to create temp dir", "error", err)
		return ""
	}
	defer os.RemoveAll(tmpDir)

	// Write PDF to temp file
	tmpFile, err := os.CreateTemp(tmpDir, "doc-*.pdf")
	if err != nil {
		slog.Warn("pdfcpu: failed to create temp file", "error", err)
		return ""
	}
	if _, err := tmpFile.Write(pdfData); err != nil {
		tmpFile.Close()
		return ""
	}
	if err := tmpFile.Close(); err != nil {
		slog.Warn("pdfcpu: failed to close temp file", "error", err)
		return ""
	}

	// The API container runs with HOME=/nonexistent. pdfcpu exits the process
	// if it cannot initialize its config dir, so use the built-in defaults.
	conf, err := pdfcpuapi.LoadConfiguration(pdfcpuapi.ConfigurationOptions{Mode: pdfcpuapi.ConfigurationModeStateless})
	if err != nil {
		slog.Warn("pdfcpu: failed to load configuration", "error", err)
		return ""
	}
	outDir, err := os.MkdirTemp("", "pdfcpu-out-*")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(outDir)

	if err := pdfcpuapi.ExtractContentFile(extractCtx, tmpFile.Name(), outDir, nil, conf); err != nil {
		slog.Debug("pdfcpu: content extraction failed", "error", err)
		return ""
	}

	// Read all extracted content files
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) == 0 {
		return ""
	}

	var parts []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		content, err := os.ReadFile(filepath.Join(outDir, e.Name()))
		if err != nil {
			continue
		}
		parts = append(parts, string(content))
	}

	text := strings.Join(parts, "\n")
	if len(text) < 100 {
		return "" // not enough text to be useful
	}
	return text
}
