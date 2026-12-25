//go:build !windows

package recordupload

import (
	"os/exec"
	"syscall"
)

// configureCommand puts rclone in its own process group and terminates the
// whole group on context cancellation, so a backend helper cannot survive
// rtmp-relay shutdown as an orphan.
func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}
