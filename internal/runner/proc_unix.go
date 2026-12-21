//go:build !windows

package runner

import (
	"os/exec"
	"syscall"
)

// group pone el proceso en su propio grupo para cortarlo entero (con sus hijos) al cancelar.
func group(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
