//go:build !windows

package probe

import (
	"os/exec"

	"starhelm/internal/sysutil"
)

func hideWindow(cmd *exec.Cmd) {
	sysutil.ConfigureCmdLifecycle(cmd)
}
