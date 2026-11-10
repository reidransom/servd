//go:build windows

package proxy

import (
	"os"
	"os/exec"
	"syscall"
)

func prepareDetachedController(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func ownedControllerGroup() int { return os.Getpid() }
