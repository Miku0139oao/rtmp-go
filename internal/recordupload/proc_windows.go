//go:build windows

package recordupload

import "os/exec"

// configureCommand keeps the default exec.CommandContext cancellation on
// Windows (the direct rclone process is terminated when the context ends;
// WaitDelay bounds pipe draining).
func configureCommand(cmd *exec.Cmd) {}
