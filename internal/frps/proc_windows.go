//go:build windows

package frps

import (
	"os/exec"
	"syscall"
)

// sysProcAttr Windows 下无需进程组。
func sysProcAttr() *syscall.SysProcAttr { return nil }

// terminateProcess Windows 没有 SIGTERM 语义，直接结束进程。
func terminateProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
