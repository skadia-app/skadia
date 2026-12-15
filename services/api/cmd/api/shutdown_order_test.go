package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func recordShutdown(drained bool) (*[]string, servingShutdown) {
	var steps []string
	return &steps, servingShutdown{
		stopHTTP: func(context.Context) error {
			steps = append(steps, "http")
			return nil
		},
		beginClosing: func(context.Context) { steps = append(steps, "begin") },
		drainJobs: func(time.Duration) bool {
			steps = append(steps, "drain")
			return drained
		},
		cancelQueries: func() { steps = append(steps, "cancel-queries") },
		finishClosing: func(_ context.Context, d bool) {
			if d {
				steps = append(steps, "finish-drained")
			} else {
				steps = append(steps, "finish")
			}
		},
	}
}

// The HTTP listener closes before the engine starts closing, so no handler
// can start a job whose worker row is deleted afterwards.
func TestStopServing_ClosesHTTPBeforeTheEngine(t *testing.T) {
	steps, s := recordShutdown(true)
	if !stopServing(s) {
		t.Fatal("stopServing reported not drained")
	}
	if want := []string{"http", "begin", "drain", "finish-drained"}; !slices.Equal(*steps, want) {
		t.Fatalf("steps = %v, want %v", *steps, want)
	}
}

func TestStopServing_CancelsQueriesWhenNotDrained(t *testing.T) {
	steps, s := recordShutdown(false)
	if stopServing(s) {
		t.Fatal("stopServing reported drained")
	}
	if want := []string{"http", "begin", "drain", "cancel-queries", "finish"}; !slices.Equal(*steps, want) {
		t.Fatalf("steps = %v, want %v", *steps, want)
	}
}

// main stops the API listener only through stopServing.
func TestMainStopsServingThroughStopServing(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	text := string(source)
	if !strings.Contains(text, "stopServing(servingShutdown{") || !strings.Contains(text, "stopHTTP:     srv.Shutdown,") {
		t.Fatal("main does not stop the API listener through stopServing")
	}
	if strings.Contains(text, "srv.Shutdown(") {
		t.Fatal("main calls srv.Shutdown outside stopServing")
	}
}

// After the worker registration every startup failure goes through
// exitStartup, which removes the worker row before the process exits.
func TestMainDeregistersTheWorkerOnFailedStartup(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	text := string(source)
	start := strings.Index(text, "exitStartup := func(code int) {")
	if start < 0 {
		t.Fatal("main has no exitStartup after the worker registration")
	}
	if reg := strings.Index(text, "taskEngine.RegisterWorker(ctx)"); reg < 0 || reg > start {
		t.Fatal("exitStartup must follow the worker registration")
	}
	end := strings.Index(text[start:], "\n}\n")
	if end < 0 {
		t.Fatal("end of main not found")
	}
	body := text[start : start+end]
	if n := strings.Count(body, "os.Exit("); n != 1 {
		t.Fatalf("main calls os.Exit %d times after the registration, want only the one inside exitStartup", n)
	}
	if !strings.Contains(body, "taskEngine.Deregister(") {
		t.Fatal("exitStartup does not deregister the worker")
	}
	if strings.Contains(body, "exitIfMaintenanceMode(ctx, db.Pool, os.Exit)") {
		t.Fatal("the maintenance mode check after the registration exits without deregistering")
	}
}

// Helpers must report failures to the entry point so a registered worker
// can deregister before the process exits. Check callbacks as well as calls.
func TestHelpersLeaveProcessExitToMain(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if name == "main.go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for node := range ast.Preorder(file) {
			sel, ok := node.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Exit" {
				continue
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" {
				t.Errorf("%s: return the failure to main instead of using os.Exit", fset.Position(sel.Pos()))
			}
		}
	}
}
