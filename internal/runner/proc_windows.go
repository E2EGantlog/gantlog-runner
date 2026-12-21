//go:build windows

package runner

import (
	"os/exec"
	"strconv"
)

// group corta el árbol de procesos con taskkill al cancelar.
func group(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	}
}
