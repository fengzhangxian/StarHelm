//go:build windows

package sysutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	hiddenDesktopName      = "StarHelmHeadless"
	desktopAllAccessRights = 0x01FF
)

var (
	user32DLL           = windows.NewLazySystemDLL("user32.dll")
	procCreateDesktopW  = user32DLL.NewProc("CreateDesktopW")
	hiddenDesktopOnce   sync.Once
	hiddenDesktopHandle uintptr
	hiddenDesktopReady  bool
)

func ensureHiddenDesktop() bool {
	hiddenDesktopOnce.Do(func() {
		if err := procCreateDesktopW.Find(); err != nil {
			return
		}
		namePtr, err := windows.UTF16PtrFromString(hiddenDesktopName)
		if err != nil {
			return
		}
		h, _, _ := procCreateDesktopW.Call(
			uintptr(unsafe.Pointer(namePtr)),
			0,
			0,
			0,
			uintptr(desktopAllAccessRights),
			0,
		)
		if h != 0 {
			hiddenDesktopHandle = h
			hiddenDesktopReady = true
		}
	})
	return hiddenDesktopReady
}

func buildUTF16EnvBlock(env []string) (*uint16, error) {
	if len(env) == 0 {
		return nil, nil
	}
	var block []uint16
	for _, entry := range env {
		if entry == "" || strings.IndexByte(entry, 0) >= 0 {
			continue
		}
		u, err := windows.UTF16FromString(entry)
		if err != nil {
			return nil, err
		}
		block = append(block, u...)
	}
	if len(block) == 0 {
		return nil, nil
	}
	block = append(block, 0)
	return &block[0], nil
}

func runHiddenProcessFallback(ctx context.Context, exe string, args []string, dir string, env []string, stdin string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	ConfigureCmdLifecycle(cmd)
	err := cmd.Run()
	return stdoutBuf.Bytes(), stderrBuf.Bytes(), err
}

// RunHiddenProcess executes a command inside an isolated invisible Win32 desktop ("StarHelmHeadless")
// with CREATE_NO_WINDOW and a per-call Job Object (KILL_ON_JOB_CLOSE). Because Win32 Desktop inheritance
// applies to the entire process tree at the kernel level, no child or grandchild process (e.g. powershell.exe,
// cmd.exe, rg.exe, git.exe, node.exe, conhost.exe spawned by AI CLIs during AI Split or Code Review) can
// ever flash a visible black console window or steal focus on the user's screen.
func RunHiddenProcess(ctx context.Context, exe string, args []string, dir string, env []string, stdin string) ([]byte, []byte, error) {
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if !ensureHiddenDesktop() {
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}

	resolvedExe := strings.TrimSpace(exe)
	if resolvedExe == "" {
		return nil, nil, errors.New("empty executable path")
	}
	if !strings.ContainsAny(resolvedExe, `\/`) {
		if found, err := exec.LookPath(resolvedExe); err == nil && found != "" {
			resolvedExe = found
		}
	}

	// For .cmd / .bat scripts, invoke via ComSpec (cmd.exe /c) so CreateProcessW launches cleanly on the hidden desktop.
	runExe := resolvedExe
	runArgs := args
	lowExt := strings.ToLower(filepath.Ext(resolvedExe))
	if lowExt == ".cmd" || lowExt == ".bat" {
		comspec := strings.TrimSpace(os.Getenv("ComSpec"))
		if comspec == "" {
			comspec = `C:\Windows\System32\cmd.exe`
		}
		runExe = comspec
		runArgs = append([]string{"/d", "/c", resolvedExe}, args...)
	}

	cmdLine := windows.ComposeCommandLine(append([]string{runExe}, runArgs...))
	cmdLinePtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}
	var dirPtr *uint16
	if strings.TrimSpace(dir) != "" {
		dirPtr, err = windows.UTF16PtrFromString(dir)
		if err != nil {
			return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
		}
	}
	envBlock, err := buildUTF16EnvBlock(env)
	if err != nil {
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}
	desktopPtr, err := windows.UTF16PtrFromString(hiddenDesktopName)
	if err != nil {
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}

	sa := &windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	var stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW windows.Handle
	closeAllPipes := func() {
		for _, h := range []windows.Handle{stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW} {
			if h != 0 && h != windows.InvalidHandle {
				_ = windows.CloseHandle(h)
			}
		}
	}
	if err := windows.CreatePipe(&stdinR, &stdinW, sa, 0); err != nil {
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}
	if err := windows.CreatePipe(&stdoutR, &stdoutW, sa, 0); err != nil {
		closeAllPipes()
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}
	if err := windows.CreatePipe(&stderrR, &stderrW, sa, 0); err != nil {
		closeAllPipes()
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}
	// Ensure parent-owned pipe endpoints are NOT inherited by the child process.
	_ = windows.SetHandleInformation(stdinW, windows.HANDLE_FLAG_INHERIT, 0)
	_ = windows.SetHandleInformation(stdoutR, windows.HANDLE_FLAG_INHERIT, 0)
	_ = windows.SetHandleInformation(stderrR, windows.HANDLE_FLAG_INHERIT, 0)

	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desktopPtr
	si.Flags = windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_HIDE
	si.StdInput = stdinR
	si.StdOutput = stdoutW
	si.StdErr = stderrW

	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED)
	if envBlock != nil {
		flags |= windows.CREATE_UNICODE_ENVIRONMENT
	}
	err = windows.CreateProcess(nil, cmdLinePtr, nil, nil, true, flags, envBlock, dirPtr, &si, &pi)
	// Close child ends in parent immediately regardless of CreateProcess result.
	_ = windows.CloseHandle(stdinR)
	_ = windows.CloseHandle(stdoutW)
	_ = windows.CloseHandle(stderrW)
	stdinR, stdoutW, stderrW = 0, 0, 0
	if err != nil {
		_ = windows.CloseHandle(stdinW)
		_ = windows.CloseHandle(stdoutR)
		_ = windows.CloseHandle(stderrR)
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}

	// Attach a per-call Job Object before resuming so closing/terminating cleans up EVERY descendant
	// (including detached language servers or PowerShell tool calls) with zero orphan leaks.
	var job windows.Handle
	if j, jErr := windows.CreateJobObject(nil, nil); jErr == nil && j != 0 {
		var jinfo windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		jinfo.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, sErr := windows.SetInformationJobObject(
			j,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&jinfo)),
			uint32(unsafe.Sizeof(jinfo)),
		); sErr == nil {
			if aErr := windows.AssignProcessToJobObject(j, pi.Process); aErr == nil {
				job = j
			} else {
				_ = windows.CloseHandle(j)
			}
		} else {
			_ = windows.CloseHandle(j)
		}
	}
	_, _ = windows.ResumeThread(pi.Thread)
	_ = windows.CloseHandle(pi.Thread)

	// Feed stdin asynchronously then close stdinW so child sees clean EOF.
	stdinFile := os.NewFile(uintptr(stdinW), "hidden-stdin")
	go func() {
		if stdin != "" {
			_, _ = io.WriteString(stdinFile, stdin)
		}
		_ = stdinFile.Close()
	}()

	stdoutFile := os.NewFile(uintptr(stdoutR), "hidden-stdout")
	stderrFile := os.NewFile(uintptr(stderrR), "hidden-stderr")
	var stdoutBuf, stderrBuf bytes.Buffer
	var readWG sync.WaitGroup
	readWG.Add(2)
	go func() {
		defer readWG.Done()
		_, _ = io.Copy(&stdoutBuf, stdoutFile)
		_ = stdoutFile.Close()
	}()
	go func() {
		defer readWG.Done()
		_, _ = io.Copy(&stderrBuf, stderrFile)
		_ = stderrFile.Close()
	}()

	waitDone := make(chan struct{})
	var exitCode uint32
	go func() {
		_, _ = windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		_ = windows.GetExitCodeProcess(pi.Process, &exitCode)
		close(waitDone)
	}()

	var runErr error
	select {
	case <-waitDone:
	case <-ctx.Done():
		runErr = ctx.Err()
		if job != 0 {
			_ = windows.TerminateJobObject(job, 1)
		}
		_ = windows.TerminateProcess(pi.Process, 1)
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
		}
	}

	// Terminate & close per-call job object to clean up any lingering grandchild helpers holding pipes open.
	if job != 0 {
		_ = windows.TerminateJobObject(job, 0)
		_ = windows.CloseHandle(job)
	}
	_ = windows.CloseHandle(pi.Process)

	// Drain remaining buffered stdout/stderr with bounded WaitDelay (2s) so we never hang on inherited pipe handles.
	drainDone := make(chan struct{})
	go func() {
		readWG.Wait()
		close(drainDone)
	}()
	select {
	case <-drainDone:
	case <-time.After(2 * time.Second):
		_ = stdoutFile.Close()
		_ = stderrFile.Close()
	}

	if runErr != nil {
		return stdoutBuf.Bytes(), stderrBuf.Bytes(), runErr
	}
	if exitCode != 0 {
		return stdoutBuf.Bytes(), stderrBuf.Bytes(), fmt.Errorf("exit status %d", exitCode)
	}
	return stdoutBuf.Bytes(), stderrBuf.Bytes(), nil
}

// Keep syscall referenced if needed by build tags.
var _ = syscall.Errno(0)
