//go:build !windows

package nginx

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// setProcessGroup makes nginx its own process group, so the workers -- its
// children, in the same group -- can be killed together with it.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// terminateCommand is cmd.Cancel: nginx's fast shutdown.
func terminateCommand(cmd *exec.Cmd) error {
	return cmd.Process.Signal(syscall.SIGTERM)
}

// killGroup sends SIGKILL to a whole process group. A group that is
// already gone is not an error.
func killGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

// reloadSignal tells the master to re-read its configuration. Going through
// os.Process, not kill(2) on the pid: it refuses once Wait has reaped the
// process, and on Linux it signals through the pidfd, so a reused pid is
// never hit.
func reloadSignal(cmd *exec.Cmd) error {
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			return ErrNotRunning
		}
		return err
	}
	return nil
}

// killedBySigkill reports whether Wait's error says the process died from
// SIGKILL -- what WaitDelay sends when a stop is taking too long.
func killedBySigkill(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}
