//go:build windows

package nginx

import (
	"errors"
	"os/exec"
)

// Windows ships no nginx and cannot signal a process the unix way. The
// panel still builds, and reports nginx as unavailable when it is absent.

func setProcessGroup(cmd *exec.Cmd) {}

func terminateCommand(cmd *exec.Cmd) error { return cmd.Process.Kill() }

func killGroup(pgid int) {}

func reloadSignal(cmd *exec.Cmd) error {
	return errors.New("nginx reload is not supported on windows")
}

func killedBySigkill(err error) bool { return false }
