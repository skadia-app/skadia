package extproc

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
)

// A started tool gets the highest out-of-memory score, so that the kernel
// picks it before the API process.
func TestStartRaisesTheOOMScore(t *testing.T) {
	requireTool(t, "sleep")
	if _, err := os.Stat("/proc/self/oom_score_adj"); err != nil {
		t.Skip("no oom_score_adj on this system")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := Command(ctx, "sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	b, err := os.ReadFile(oomScorePath(cmd.Process.Pid))
	cancel()
	_ = cmd.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := strconv.Atoi(strings.TrimSpace(string(b))); n != OOMScoreAdj {
		t.Fatalf("oom_score_adj = %q, want %d", b, OOMScoreAdj)
	}
}

// A score that cannot be set leaves the tool running.
func TestStartToleratesAnOOMScoreFailure(t *testing.T) {
	requireTool(t, "true")
	dir := t.TempDir()
	old := oomScorePath
	t.Cleanup(func() { oomScorePath = old })
	for name, path := range map[string]string{
		"missing":   dir + "/gone/oom_score_adj",
		"directory": dir,
	} {
		oomScorePath = func(int) string { return path }
		if err := Command(context.Background(), "true").Run(); err != nil {
			t.Fatalf("%s: run: %v", name, err)
		}
	}
	oomScorePath = func(int) string { return dir }
	if err := raiseOOMScore(0); err == nil {
		t.Fatal("no error for a directory")
	}
}
