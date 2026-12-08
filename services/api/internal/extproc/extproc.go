// Package extproc starts external tools so that a cancelled context stops the
// whole tool, including every process it spawned.
//
// A plain exec.CommandContext kills only the direct child with SIGKILL the
// moment the context ends: the tool cannot close its database sessions or
// remove its temporary files, and grandchildren (helper processes, shells)
// keep running. Command puts the tool into its own process group, sends
// SIGTERM to that group when the context ends and SIGKILL to the group after
// WaitDelay.
package extproc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// WaitDelay is how long a tool gets after SIGTERM before its process group is
// killed.
const WaitDelay = 5 * time.Second

// waitDelay is WaitDelay; tests shorten it.
var waitDelay = WaitDelay

// Command returns an exec.Cmd bound to ctx whose process runs in its own
// process group. When ctx is done before the command exits, the group gets
// SIGTERM; WaitDelay later every remaining process of the group gets SIGKILL
// and Wait stops waiting for the I/O pipes.
//
// Callers set Stdout, Stderr, Dir and Env as with exec.CommandContext. They
// must not replace SysProcAttr, Cancel or WaitDelay.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	delay := waitDelay
	cmd.Cancel = func() error {
		pgid := cmd.Process.Pid
		err := syscall.Kill(-pgid, syscall.SIGTERM)
		// The group may outlive its leader (a grandchild that ignores
		// SIGTERM), so the final kill targets the group, not the process
		// that exec.Cmd knows about. A process group id is not reused while
		// any member of the group exists; when none is left the kill fails
		// with ESRCH and does nothing.
		time.AfterFunc(delay, func() {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		})
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = delay
	return cmd
}

// Cancelled reports whether err is the error of a command that ended because
// its context was done. It lets callers tell "stopped from outside" from a
// tool failure: the tool exits with a signal or a non-zero code in both cases.
func Cancelled(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() != nil
}
