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

// EnsureHiddenDesktop creates (once) and returns the isolated invisible Win32 desktop name
// ("StarHelmHeadless") so any child process tree — including ConPTY terminals, dws daemons, and MCP
// servers — inherits kernel-level desktop isolation and can never flash visible black console windows.
func EnsureHiddenDesktop() (string, bool) {
	if ensureHiddenDesktop() {
		return hiddenDesktopName, true
	}
	return "", false
}

// HiddenDesktopHandle returns the Win32 HDESK handle for StarHelmHeadless (if created).
func HiddenDesktopHandle() (uintptr, bool) {
	if ensureHiddenDesktop() && hiddenDesktopHandle != 0 {
		return hiddenDesktopHandle, true
	}
	return 0, false
}

// RunHiddenCombinedOutput executes a command inside the invisible Win32 desktop ("StarHelmHeadless")
// and returns combined stdout+stderr output (matching exec.Cmd.CombinedOutput semantics).
func RunHiddenCombinedOutput(ctx context.Context, exe string, args []string, dir string, env []string) ([]byte, error) {
	stdout, stderr, err := RunHiddenProcess(ctx, exe, args, dir, env, "")
	if len(stderr) == 0 {
		return stdout, err
	}
	if len(stdout) == 0 {
		return stderr, err
	}
	combined := make([]byte, 0, len(stdout)+len(stderr)+1)
	combined = append(combined, stdout...)
	if stdout[len(stdout)-1] != '\n' {
		combined = append(combined, '\n')
	}
	combined = append(combined, stderr...)
	return combined, err
}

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

// withNoBgUpdaterEnv injects environment variables that disable detached CLI background auto-updaters
// (most critically `AGY_CLI_DISABLE_AUTO_UPDATE=true`, which stops `agy.exe` from spawning
// `agy.exe --bg-updater` with CREATE_NEW_CONSOLE that triggers Windows 11 Windows Terminal COM handoff
// and flashes visible 1112x605 black windows on WinSta0\Default).
func withNoBgUpdaterEnv(env []string) []string {
	var base []string
	if len(env) > 0 {
		base = append([]string(nil), env...)
	} else {
		base = os.Environ()
	}
	setDefault := func(key, val string) {
		prefix := strings.ToUpper(key) + "="
		for i, kv := range base {
			if strings.HasPrefix(strings.ToUpper(kv), prefix) {
				if strings.TrimSpace(kv[len(prefix):]) == "" {
					base[i] = key + "=" + val
				}
				return
			}
		}
		base = append(base, key+"="+val)
	}
	setDefault("AGY_CLI_DISABLE_AUTO_UPDATE", "true")
	setDefault("DISABLE_AUTOUPDATER", "1")
	setDefault("DISABLE_AUTO_UPDATE", "true")
	return base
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
	cmd.Env = withNoBgUpdaterEnv(env)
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

// HiddenStreamProcess represents a running child process launched on the isolated invisible
// Win32 desktop ("StarHelmHeadless") with streaming Stdin/Stdout/Stderr pipes and a per-process
// Job Object (KILL_ON_JOB_CLOSE) so no descendant can flash a visible console window or leak.
type HiddenStreamProcess struct {
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	Stderr io.ReadCloser

	pid      int
	mu       sync.Mutex
	proc     windows.Handle
	job      windows.Handle
	fallback *exec.Cmd
	waitDone chan struct{}
	exitCode uint32
	waitErr  error
	waitOnce sync.Once
	killed   bool
}

// PID returns the OS process ID of the launched child process (0 if unavailable).
func (p *HiddenStreamProcess) PID() int {
	if p == nil {
		return 0
	}
	return p.pid
}

// Kill immediately terminates the child process and its entire descendant tree.
func (p *HiddenStreamProcess) Kill() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	p.killed = true
	job := p.job
	proc := p.proc
	fb := p.fallback
	p.mu.Unlock()

	if job != 0 {
		_ = windows.TerminateJobObject(job, 1)
	}
	if proc != 0 {
		_ = windows.TerminateProcess(proc, 1)
	}
	if fb != nil && fb.Process != nil {
		_ = fb.Process.Kill()
	}
	return nil
}

// Wait blocks until the child process exits, cleans up any lingering grandchildren in the Job Object,
// closes native handles, and returns the exit error (if any). Safe to call multiple times.
func (p *HiddenStreamProcess) Wait() error {
	if p == nil {
		return nil
	}
	p.waitOnce.Do(func() {
		if p.fallback != nil {
			p.waitErr = p.fallback.Wait()
			return
		}
		<-p.waitDone
		p.mu.Lock()
		job := p.job
		p.job = 0
		proc := p.proc
		p.proc = 0
		p.mu.Unlock()
		if job != 0 {
			_ = windows.TerminateJobObject(job, 0)
			_ = windows.CloseHandle(job)
		}
		if proc != 0 {
			_ = windows.CloseHandle(proc)
		}
		if p.Stdin != nil {
			_ = p.Stdin.Close()
		}
		if p.Stdout != nil {
			_ = p.Stdout.Close()
		}
		if p.Stderr != nil {
			_ = p.Stderr.Close()
		}
	})
	return p.waitErr
}

func startHiddenProcessFallback(ctx context.Context, exe string, args []string, dir string, env []string) (*HiddenStreamProcess, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = withNoBgUpdaterEnv(env)
	ConfigureCmdLifecycle(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	return &HiddenStreamProcess{
		Stdin:    stdin,
		Stdout:   stdout,
		Stderr:   stderr,
		pid:      pid,
		fallback: cmd,
	}, nil
}

func prepareHiddenCmdLine(exe string, args []string) (string, error) {
	resolvedExe := strings.TrimSpace(exe)
	if resolvedExe == "" {
		return "", errors.New("empty executable path")
	}
	if !strings.ContainsAny(resolvedExe, `\/`) {
		if found, err := exec.LookPath(resolvedExe); err == nil && found != "" {
			resolvedExe = found
		}
	}

	// For .cmd / .bat scripts, invoke via ComSpec (cmd.exe /d /s /c "...") so CreateProcessW launches cleanly
	// on the hidden desktop even when both script path and arguments contain spaces.
	lowExt := strings.ToLower(filepath.Ext(resolvedExe))
	if lowExt == ".cmd" || lowExt == ".bat" {
		comspec := strings.TrimSpace(os.Getenv("ComSpec"))
		if comspec == "" {
			comspec = `C:\Windows\System32\cmd.exe`
		}
		inner := windows.ComposeCommandLine(append([]string{resolvedExe}, args...))
		return windows.EscapeArg(comspec) + ` /d /s /c "` + inner + `"`, nil
	}
	return windows.ComposeCommandLine(append([]string{resolvedExe}, args...)), nil
}

// StartHiddenProcess launches a streaming child process inside the isolated invisible Win32 desktop
// ("StarHelmHeadless") with CREATE_NO_WINDOW and a per-process Job Object (KILL_ON_JOB_CLOSE).
// Callers own Stdin/Stdout/Stderr and must call Wait() (and Kill() on cancellation if needed).
func StartHiddenProcess(ctx context.Context, exe string, args []string, dir string, env []string) (*HiddenStreamProcess, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !ensureHiddenDesktop() {
		return startHiddenProcessFallback(ctx, exe, args, dir, env)
	}

	cmdLine, err := prepareHiddenCmdLine(exe, args)
	if err != nil {
		return nil, err
	}
	cmdLinePtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return startHiddenProcessFallback(ctx, exe, args, dir, env)
	}
	var dirPtr *uint16
	if strings.TrimSpace(dir) != "" {
		dirPtr, err = windows.UTF16PtrFromString(dir)
		if err != nil {
			return startHiddenProcessFallback(ctx, exe, args, dir, env)
		}
	}
	envBlock, err := buildUTF16EnvBlock(withNoBgUpdaterEnv(env))
	if err != nil {
		return startHiddenProcessFallback(ctx, exe, args, dir, env)
	}
	desktopPtr, err := windows.UTF16PtrFromString(hiddenDesktopName)
	if err != nil {
		return startHiddenProcessFallback(ctx, exe, args, dir, env)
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
		return startHiddenProcessFallback(ctx, exe, args, dir, env)
	}
	if err := windows.CreatePipe(&stdoutR, &stdoutW, sa, 0); err != nil {
		closeAllPipes()
		return startHiddenProcessFallback(ctx, exe, args, dir, env)
	}
	if err := windows.CreatePipe(&stderrR, &stderrW, sa, 0); err != nil {
		closeAllPipes()
		return startHiddenProcessFallback(ctx, exe, args, dir, env)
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
		return startHiddenProcessFallback(ctx, exe, args, dir, env)
	}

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

	hp := &HiddenStreamProcess{
		Stdin:    os.NewFile(uintptr(stdinW), "hidden-stdin"),
		Stdout:   os.NewFile(uintptr(stdoutR), "hidden-stdout"),
		Stderr:   os.NewFile(uintptr(stderrR), "hidden-stderr"),
		pid:      int(pi.ProcessId),
		proc:     pi.Process,
		job:      job,
		waitDone: make(chan struct{}),
	}

	// Watch process exit; once the primary process finishes, terminate any lingering job descendants
	// so inherited stdout/stderr pipe handles close promptly instead of hanging readers.
	go func() {
		_, _ = windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		var code uint32
		_ = windows.GetExitCodeProcess(pi.Process, &code)
		hp.mu.Lock()
		hp.exitCode = code
		ctxErr := ctx.Err()
		j := hp.job
		hp.mu.Unlock()
		if j != 0 {
			_ = windows.TerminateJobObject(j, 0)
		}
		if ctxErr != nil {
			hp.waitErr = ctxErr
		} else if code != 0 {
			hp.waitErr = fmt.Errorf("exit status %d", code)
		}
		close(hp.waitDone)
	}()

	// Propagate context cancellation immediately to the whole Job Object.
	go func() {
		select {
		case <-hp.waitDone:
		case <-ctx.Done():
			_ = hp.Kill()
		}
	}()

	return hp, nil
}

// RunHiddenProcess executes a command inside an isolated invisible Win32 desktop ("StarHelmHeadless")
// with CREATE_NO_WINDOW and a per-call Job Object (KILL_ON_JOB_CLOSE). Because Win32 Desktop inheritance
// applies to the entire process tree at the kernel level, no child or grandchild process (e.g. powershell.exe,
// cmd.exe, rg.exe, git.exe, node.exe, conhost.exe spawned by AI CLIs during AI Split, Code Review, or Dispatch)
// can ever flash a visible black console window or steal focus on the user's screen.
func RunHiddenProcess(ctx context.Context, exe string, args []string, dir string, env []string, stdin string) ([]byte, []byte, error) {
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if !ensureHiddenDesktop() {
		return runHiddenProcessFallback(ctx, exe, args, dir, env, stdin)
	}

	cmdLine, err := prepareHiddenCmdLine(exe, args)
	if err != nil {
		return nil, nil, err
	}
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
	envBlock, err := buildUTF16EnvBlock(withNoBgUpdaterEnv(env))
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
