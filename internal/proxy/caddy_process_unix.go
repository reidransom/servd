//go:build !windows

package proxy

import (
	"os"
	"os/exec"
	"syscall"
)

func prepareDetachedController(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func ownedControllerGroup() int {
	pid := os.Getpid()
	if processGroupID(pid) == pid {
		return pid
	}
	return 0
}
