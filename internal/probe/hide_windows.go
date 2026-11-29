//go:build windows

package probe

import (
	"context"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

func hideWindow(cmd *exec.Cmd) {
	// CREATE_NO_WINDOW (0x08000000) prevents flashing/allocating a console host from -H=windowsgui,
	// and Cancel+WaitDelay ensure timed-out .cmd wrappers (t3.cmd -> node.exe) never leave orphan children.
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			tCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			k := exec.CommandContext(tCtx, "taskkill", "/F", "/T", "/PID", fmt.Sprintf("%d", cmd.Process.Pid))
			k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
			return k.Run()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}
