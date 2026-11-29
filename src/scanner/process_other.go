//go:build !unix

package scanner

import (
	"os/exec"
	"time"
)

// configureProcess bounds inherited pipe draining on platforms without Unix process groups.
func configureProcess(command *exec.Cmd) { command.WaitDelay = 2 * time.Second }
