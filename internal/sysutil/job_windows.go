//go:build windows

package sysutil

import (
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	killJobOnce   sync.Once
	killJobHandle windows.Handle
	killJobErr    error
)

func ensureKillOnExitJob() (windows.Handle, error) {
	killJobOnce.Do(func() {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			killJobErr = err
			return
		}
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, err = windows.SetInformationJobObject(
			job,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
		)
		if err != nil {
			_ = windows.CloseHandle(job)
			killJobErr = err
			return
		}
		killJobHandle = job
	})
	return killJobHandle, killJobErr
}

// AttachKillOnExit assigns a started child process (and automatically all of its future descendants,
// such as `dws.exe event _bus`) to a process-lifetime Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so no orphan daemons survive if StarHelm crashes or is force-stopped.
func AttachKillOnExit(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	job, err := ensureKillOnExitJob()
	if err != nil || job == 0 {
		return err
	}
	hProc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(hProc)
	return windows.AssignProcessToJobObject(job, hProc)
}
