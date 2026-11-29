//go:build unix

package scanner

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// configureProcess cancels the complete utility process group, including wrapper scripts.
// WaitDelay also bounds pipe draining when a descendant retains stdout or stderr.
func configureProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.WaitDelay = 2 * time.Second
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
