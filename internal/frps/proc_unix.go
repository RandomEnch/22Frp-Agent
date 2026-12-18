//go:build !windows

package frps

import (
	"os/exec"
	"syscall"
)

// sysProcAttr 让 frps 独立成一个进程组，便于整组回收。
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// terminateProcess 先 SIGTERM 进程组，由 WaitDelay 兜底 SIGKILL。
func terminateProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	return nil
}
