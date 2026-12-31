// Package extproc starts external tools so that a cancelled context stops the
// whole tool, including every process it spawned.
//
// A plain exec.CommandContext kills only the direct child with SIGKILL the
// moment the context ends: the tool cannot close its database sessions or
// remove its temporary files, and grandchildren (helper processes, shells)
// keep running. Command puts the tool into its own process group, sends
// SIGTERM to that group when the context ends and SIGKILL to the group after
// WaitDelay.
//
// The tools are stopped through the context only. When the API process itself
// is killed (SIGKILL, out of memory), its tools keep running in their own
// process groups unless the runtime kills the whole control group with it: a
// container does, and so does a systemd service with KillMode=control-group.
// Deployments that run geodata jobs need one of the two; a parent-death signal
// is not used because the kernel sends it when the starting thread exits, not
// the process.
//
// Every tool gets the highest out-of-memory score (OOMScoreAdj): when the
// memory limit the tools share with the API process is exhausted, the kernel
// ends the tool instead of the API process. Geodata jobs run again; a photo or
// video is stored without the preview or fingerprint the tool would have made.
//
// environment decides what a tool inherits. A tool that opens the database is
// started with DatabaseCommand.
package extproc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// WaitDelay is how long a tool gets after SIGTERM before its process group is
// killed.
const WaitDelay = 5 * time.Second

// waitDelay is WaitDelay; tests shorten it.
var waitDelay = WaitDelay

// groupPollInterval is how often Wait checks whether a cancelled tool's group
// is empty.
const groupPollInterval = 20 * time.Millisecond

// Cmd is an exec.Cmd whose process runs in its own process group. Callers set
// Stdout, Stderr and Dir, append to Env (the last value of a name counts) and use StdoutPipe/StderrPipe and Start as with
// exec.Cmd; Run, Output, CombinedOutput and Wait are this type's own, so that
// the group kill never outlives the command. They must not replace
// SysProcAttr, Cancel or WaitDelay.
type Cmd struct {
	*exec.Cmd

	mu       sync.Mutex
	pgid     int
	cancelAt time.Time   // when SIGTERM went to the group; zero = not cancelled
	timer    *time.Timer // pending group SIGKILL while Wait has not returned
	waited   bool        // Wait returned; the timer must not kill any more
}

// Command returns a Cmd bound to ctx whose process runs in its own process
// group. When ctx is done before the command exits, the group gets SIGTERM;
// WaitDelay later every remaining process of the group gets SIGKILL and Wait
// stops waiting for the I/O pipes.
//
// Wait returns once the whole group is gone, at the latest WaitDelay after
// the cancel. The group kill is never sent after Wait returned: a process
// group id becomes free when the group's last process exits and may then
// belong to an unrelated process.
func Command(ctx context.Context, name string, args ...string) *Cmd {
	c := &Cmd{Cmd: exec.CommandContext(ctx, name, args...)}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	delay := waitDelay
	c.Cancel = func() error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.pgid = c.Process.Pid
		c.cancelAt = time.Now()
		err := syscall.Kill(-c.pgid, syscall.SIGTERM)
		// The group may outlive its leader (a grandchild that ignores
		// SIGTERM), so the final kill targets the group, not the process that
		// exec.Cmd knows about. Until Wait has reaped the leader its pid stays
		// taken, so the group id cannot be reused while the timer may fire.
		pgid := c.pgid
		c.timer = time.AfterFunc(delay, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if !c.waited {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		})
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	c.WaitDelay = delay
	c.Env = environment(false)
	return c
}

// DatabaseCommand is Command for a tool that opens the database itself. It
// also gets the libpq variables, and appName as the name of its sessions
// (PGAPPNAME). With the name of the pool (dbutil.ApplicationName) they count
// as sessions of this server's task worker; "" keeps an inherited name.
func DatabaseCommand(ctx context.Context, appName, name string, args ...string) *Cmd {
	c := Command(ctx, name, args...)
	c.Env = environment(true)
	if appName != "" {
		c.Env = append(c.Env, "PGAPPNAME="+appName)
	}
	return c
}

// OOMScoreAdj is the oom_score_adj every tool gets right after its start
// (the highest value): under memory pressure the kernel picks the tool
// before the API process. Raising the value needs no privilege; a process
// that has it already (inherited) keeps it.
const OOMScoreAdj = 1000

// oomScorePath returns the oom_score_adj file of pid; tests replace it.
var oomScorePath = func(pid int) string { return "/proc/" + strconv.Itoa(pid) + "/oom_score_adj" }

// oomWarnOnce limits the warning about an oom_score_adj that cannot be set
// to one per process; later failures are logged at debug level.
var oomWarnOnce sync.Once

// Start starts the command like exec.Cmd.Start and raises the tool's
// oom_score_adj to OOMScoreAdj. A failure to raise it is logged; the tool
// runs all the same.
func (c *Cmd) Start() error {
	if err := c.Cmd.Start(); err != nil {
		return err
	}
	if err := raiseOOMScore(c.Process.Pid); err != nil {
		logged := false
		oomWarnOnce.Do(func() {
			slog.Warn("extproc: raising the out-of-memory score of a tool failed; the kernel may pick the API process first",
				"tool", c.Path, "error", err)
			logged = true
		})
		if !logged {
			slog.Debug("extproc: raising the out-of-memory score of a tool failed", "tool", c.Path, "error", err)
		}
	}
	return nil
}

// raiseOOMScore sets the oom_score_adj of pid to OOMScoreAdj unless it is
// there already. The tool may have exited in between: a missing file is no
// error.
func raiseOOMScore(pid int) error {
	path := oomScorePath(pid)
	cur, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if n, err := strconv.Atoi(strings.TrimSpace(string(cur))); err == nil && n >= OOMScoreAdj {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.WriteString(strconv.Itoa(OOMScoreAdj)); err != nil {
		closeErr := f.Close()
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return errors.Join(fmt.Errorf("write %s: %w", path, err), closeErr)
	}
	return f.Close()
}

// Run starts the command and waits for it (see Wait).
func (c *Cmd) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

// Wait waits for the command to exit. After a cancel it also waits until the
// rest of the process group is gone; processes still left WaitDelay after the
// cancel get SIGKILL.
func (c *Cmd) Wait() error {
	err := c.Cmd.Wait()

	c.mu.Lock()
	c.waited = true
	if c.timer != nil {
		c.timer.Stop()
	}
	pgid, cancelAt := c.pgid, c.cancelAt
	c.mu.Unlock()

	if !cancelAt.IsZero() {
		reapGroup(pgid, cancelAt.Add(c.WaitDelay))
	}
	return err
}

// reapGroup waits until the process group pgid has no member left and kills
// what is left at deadline. The id could only be reused in the moment
// between the last check and the kill, instead of during the whole
// WaitDelay as with a timer that outlives Wait.
//
// After the kill it waits up to reapGrace more for the killed processes to be
// collected by their new parent; it sends nothing further.
func reapGroup(pgid int, deadline time.Time) {
	killed := false
	for groupAlive(pgid) {
		now := time.Now()
		if !killed && !now.Before(deadline) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			killed = true
		}
		if killed && now.After(deadline.Add(reapGrace)) {
			return
		}
		time.Sleep(groupPollInterval)
	}
}

// reapGrace bounds the wait for killed processes to disappear.
const reapGrace = 2 * time.Second

// groupAlive reports whether any process of the group pgid still exists.
func groupAlive(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Output runs the command and returns its standard output, like
// exec.Cmd.Output: an *exec.ExitError carries the standard error output when
// Stderr was not set.
func (c *Cmd) Output() ([]byte, error) {
	if c.Stdout != nil {
		return nil, errors.New("extproc: Stdout already set")
	}
	var stdout bytes.Buffer
	c.Stdout = &stdout
	var stderr *bytes.Buffer
	if c.Stderr == nil {
		stderr = &bytes.Buffer{}
		c.Stderr = stderr
	}
	err := c.Run()
	if err != nil && stderr != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			ee.Stderr = stderr.Bytes()
		}
	}
	return stdout.Bytes(), err
}

// CombinedOutput runs the command and returns its standard output and
// standard error combined.
func (c *Cmd) CombinedOutput() ([]byte, error) {
	if c.Stdout != nil {
		return nil, errors.New("extproc: Stdout already set")
	}
	if c.Stderr != nil {
		return nil, errors.New("extproc: Stderr already set")
	}
	var b bytes.Buffer
	c.Stdout = &b
	c.Stderr = &b
	err := c.Run()
	return b.Bytes(), err
}

// Cancelled reports whether err is the error of a command that ended because
// its context was done. It lets callers tell "stopped from outside" from a
// tool failure: the tool exits with a signal or a non-zero code in both cases.
func Cancelled(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() != nil
}
