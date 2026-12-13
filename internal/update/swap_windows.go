//go:build windows

package update

import (
	"os/exec"
	"syscall"
)

const (
	detachedProcess       = 0x00000008
	createNewProcessGroup = 0x00000200
)

// startDetached launches exe with args as an independent process: no
// inherited stdio, its own process group, and no handle kept afterwards. It
// only ever starts the path it is given.
func startDetached(exe string, args []string) error {
	// The new process has to outlive this one, so nothing may cancel it.
	cmd := exec.Command(exe, args...) //nolint:noctx
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess | createNewProcessGroup}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
