package osm

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

type importResult struct {
	err           error
	startFailed   bool
	limitFailed   bool
	memoryFailure bool
	lastLines     []string
}

func (r importResult) tail() string { return strings.Join(r.lastLines, "\n") }

func (r importResult) retryable() bool {
	if r.err == nil || r.startFailed {
		return false
	}
	if r.memoryFailure {
		return true
	}
	exit, ok := errors.AsType[*exec.ExitError](r.err)
	if !ok {
		return false
	}
	// prlimit exits with 1 on a limit error and 126 or 127 when it
	// cannot execute the requested command.
	if r.limitFailed && exit.ExitCode() == 1 {
		return true
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && (status.Signal() == syscall.SIGABRT || status.Signal() == syscall.SIGKILL)
}

// The tool prefixes its own diagnostics with ERROR too. Only exclude
// identifiable server errors, including errors received during COPY.
func databaseDiagnostic(line string) bool {
	return strings.Contains(line, "database error:") ||
		strings.Contains(line, "postgresql:") || strings.Contains(line, "server error:") ||
		strings.Contains(line, "error: error:") || strings.Contains(line, "error: fatal:") ||
		(strings.Contains(line, "copy") && strings.Contains(line, ": error:"))
}

var serverContinuation = regexp.MustCompile(`^(?:[ \t]|detail:|hint:|context:|statement:|query:|where:|line [0-9]+:|fatal:  |panic:  )`)

func memoryDiagnostic(line string) bool {
	return strings.Contains(line, "bad_alloc") || strings.Contains(line, "cannot allocate memory") ||
		strings.Contains(line, "not enough memory") || strings.Contains(line, "out of memory")
}

// Keep scanning after oversized lines. The overlap covers a diagnostic
// split between two bounded fragments of the same line.
func (r *importResult) readOutput(output io.Reader, report func(int64)) {
	reader := bufio.NewReaderSize(output, 64<<10)
	var overlap string
	var server bool
	for {
		data, more, err := reader.ReadLine()
		if err != nil {
			if err != io.EOF {
				slog.Warn("osm2pgsql: reading output failed", "error", err)
			}
			return
		}
		line := string(data)
		slog.Info("osm2pgsql", "line", line)
		r.lastLines = append(r.lastLines, line)
		if len(r.lastLines) > 5 {
			r.lastLines = r.lastLines[1:]
		}
		text := overlap + strings.ToLower(line)
		if overlap == "" {
			server = server && serverContinuation.MatchString(text)
		}
		server = server || databaseDiagnostic(text)
		if !server && memoryDiagnostic(text) {
			r.memoryFailure = true
		}
		if strings.HasPrefix(text, "prlimit:") {
			r.limitFailed = true
		}
		importProgress(line, report)
		overlap = ""
		if more {
			overlap = text[max(0, len(text)-32):]
		}
	}
}

func (r importResult) reportFailure(regionID, schema string, reporter ProgressReporter) {
	if r.startFailed {
		slog.Error("osm import: osm2pgsql start failed", "error", r.err)
		reportPipelineFailure(reporter, "osm.import.osm2pgsql_start_failed", map[string]any{
			"region_id": regionID, "error": r.err.Error(),
		}, "osm2pgsql konnte nicht gestartet werden: "+r.err.Error())
		return
	}
	detail := r.tail()
	slog.Error("osm import: osm2pgsql failed", "error", r.err, "last_output", detail)
	reportPipelineFailure(reporter, "osm.import.osm2pgsql_failed", map[string]any{
		"region_id": regionID, "error": r.err.Error(), "last_output": detail, "staging_schema": schema,
	}, fmt.Sprintf("osm2pgsql fehlgeschlagen: %s\n%s", r.err.Error(), detail))
}

func importProgress(line string, report func(int64)) {
	for _, pattern := range []*regexp.Regexp{osmProgressNodeRe, osmProgressWayRe} {
		if m := pattern.FindStringSubmatch(line); len(m) > 1 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				report(int64(n) * 1000)
			}
		}
	}
}
