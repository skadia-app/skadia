package extproc

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func requireTool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not found in PATH; process-group test needs it", name)
	}
}

func waitGroupGone(t *testing.T, pgid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if !groupAlive(pgid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process group %d still has members %s after cancel", pgid, within)
}

func shortDelay(t *testing.T, d time.Duration) {
	t.Helper()
	old := waitDelay
	waitDelay = d
	t.Cleanup(func() { waitDelay = old })
}

func TestCommandRunsInOwnProcessGroup(t *testing.T) {
	requireTool(t, "sh")
	cmd := Command(context.Background(), "sh", "-c", "ps -o pgid= -p $$ 2>/dev/null || cat /proc/$$/stat")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	pid := cmd.Process.Pid
	text := strings.TrimSpace(out.String())
	// /proc/<pid>/stat: field 5 is the pgrp; ps prints it directly.
	if fields := strings.Fields(text); len(fields) > 4 {
		text = fields[4]
	}
	pgid, err := strconv.Atoi(text)
	if err != nil {
		t.Fatalf("parse pgid from %q: %v", out.String(), err)
	}
	if pgid != pid {
		t.Fatalf("pgid = %d, want the tool's own pid %d", pgid, pid)
	}
}

// A cancelled tool and the grandchild it started both receive SIGTERM.
func TestCancelTerminatesWholeGroup(t *testing.T) {
	requireTool(t, "sh")
	requireTool(t, "sleep")
	shortDelay(t, 2*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	cmd := Command(ctx, "sh", "-c", "sleep 60 & wait")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pgid := cmd.Process.Pid
	time.Sleep(200 * time.Millisecond) // let sh fork the sleep

	start := time.Now()
	cancel()
	err := cmd.Wait()
	if err == nil {
		t.Fatal("Wait returned nil for a cancelled tool")
	}
	if !Cancelled(ctx, err) {
		t.Fatalf("Cancelled(ctx, %v) = false", err)
	}
	waitGroupGone(t, pgid, 3*time.Second)
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("SIGTERM should end the group at once, took %s", elapsed)
	}
}

// A grandchild that ignores SIGTERM is killed after the wait delay, even when
// its parent already exited.
func TestCancelKillsGrandchildIgnoringTerm(t *testing.T) {
	requireTool(t, "sh")
	requireTool(t, "sleep")
	shortDelay(t, 500*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	// The inner shell ignores TERM and keeps a sleep running; the outer shell
	// exits on TERM right away.
	cmd := Command(ctx, "sh", "-c", `sh -c 'trap "" TERM; sleep 60; sleep 60' & wait`)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pgid := cmd.Process.Pid
	time.Sleep(300 * time.Millisecond)

	cancel()
	_ = cmd.Wait()
	waitGroupGone(t, pgid, 3*time.Second)
}

// A tool that ignores SIGTERM itself is killed after the wait delay.
func TestCancelKillsLeaderIgnoringTerm(t *testing.T) {
	requireTool(t, "sh")
	requireTool(t, "sleep")
	shortDelay(t, 500*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	cmd := Command(ctx, "sh", "-c", `trap "" TERM; sleep 60; sleep 60`)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pgid := cmd.Process.Pid
	time.Sleep(200 * time.Millisecond)

	start := time.Now()
	cancel()
	_ = cmd.Wait()
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Wait took %s, want about the wait delay", elapsed)
	}
	waitGroupGone(t, pgid, 3*time.Second)
}

func TestCompletedCommandIsNotCancelled(t *testing.T) {
	requireTool(t, "sh")
	ctx := context.Background()
	err := Command(ctx, "sh", "-c", "exit 3").Run()
	if err == nil {
		t.Fatal("want exit error")
	}
	if Cancelled(ctx, err) {
		t.Fatal("a failing tool with a live context is not cancelled")
	}
}

// Wait does not return while a cancelled tool's group still has members, and
// once it returned no group kill is pending: the group id may belong to
// another process afterwards.
func TestWaitReturnsAfterGroupIsGoneAndStopsKillTimer(t *testing.T) {
	requireTool(t, "sh")
	requireTool(t, "sleep")
	shortDelay(t, 500*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	// The outer shell exits on TERM at once; the inner one ignores TERM, so
	// only the group kill ends it.
	cmd := Command(ctx, "sh", "-c", `sh -c 'trap "" TERM; sleep 60' & wait`)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pgid := cmd.Process.Pid
	time.Sleep(300 * time.Millisecond)

	cancel()
	_ = cmd.Wait()
	if groupAlive(pgid) {
		t.Fatalf("Wait returned while group %d still has members", pgid)
	}
	cmd.mu.Lock()
	waited, timer := cmd.waited, cmd.timer
	cmd.mu.Unlock()
	if !waited || timer == nil {
		t.Fatalf("waited = %v, timer set = %v", waited, timer != nil)
	}
	if timer.Stop() {
		t.Fatal("group kill timer still pending after Wait returned")
	}
}

// A command that finishes without a cancel leaves no timer behind.
func TestCompletedCommandHasNoKillTimer(t *testing.T) {
	requireTool(t, "sh")
	cmd := Command(context.Background(), "sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if cmd.timer != nil {
		t.Fatal("timer set without a cancel")
	}
}

func TestOutputCapturesStdoutAndStderr(t *testing.T) {
	requireTool(t, "sh")
	out, err := Command(context.Background(), "sh", "-c", "echo hello").Output()
	if err != nil || strings.TrimSpace(string(out)) != "hello" {
		t.Fatalf("Output = %q, %v", out, err)
	}
	_, err = Command(context.Background(), "sh", "-c", "echo oops >&2; exit 2").Output()
	ee, ok := errors.AsType[*exec.ExitError](err)
	if !ok || strings.TrimSpace(string(ee.Stderr)) != "oops" {
		t.Fatalf("err = %v, want ExitError with stderr", err)
	}
}
