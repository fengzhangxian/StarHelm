//go:build windows

package pty

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"starhelm/internal/sysutil"
)

var (
	kernel32                              = syscall.NewLazyDLL("kernel32.dll")
	procCreatePseudoConsole               = kernel32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole               = kernel32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole                = kernel32.NewProc("ClosePseudoConsole")
	procInitializeProcThreadAttributeList = kernel32.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttribute         = kernel32.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadAttributeList     = kernel32.NewProc("DeleteProcThreadAttributeList")
	user32                                = syscall.NewLazyDLL("user32.dll")
	procGetThreadDesktop                  = user32.NewProc("GetThreadDesktop")
	procSetThreadDesktop                  = user32.NewProc("SetThreadDesktop")
	procGetCurrentThreadId                = kernel32.NewProc("GetCurrentThreadId")
)

const (
	attrPseudoConsole          = 0x00020016
	extendedStartupInfoPresent = 0x00080000
	createUnicodeEnvironment   = 0x00000400
)

type startupInfoEx struct {
	syscall.StartupInfo
	attributes uintptr
}

type winPTY struct {
	mu        sync.Mutex
	console   uintptr
	in        *os.File
	out       *os.File
	process   syscall.Handle
	job       windows.Handle
	pid       int
	waitOnce  sync.Once
	waitDone  chan struct{}
	exitCode  int
	waitErr   error
	closed    bool
	closeOnce sync.Once
}

func startPlatform(o Options) (Process, error) {
	if err := procCreatePseudoConsole.Find(); err != nil {
		return nil, errors.New("pty: Windows ConPTY requires Windows 10 1809 or later")
	}
	var inR, inW, outR, outW syscall.Handle
	if err := syscall.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, fmt.Errorf("pty: create input pipe: %w", err)
	}
	if err := syscall.CreatePipe(&outR, &outW, nil, 0); err != nil {
		_ = syscall.CloseHandle(inR)
		_ = syscall.CloseHandle(inW)
		return nil, fmt.Errorf("pty: create output pipe: %w", err)
	}

	// Temporarily bind this OS thread to StarHelmHeadless while calling CreatePseudoConsole so even
	// Windows' internal conhost.exe backing the ConPTY starts inside the invisible desktop (zero flash).
	var console uintptr
	var hr uintptr
	func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		var origDesk uintptr
		switched := false
		if hDesk, ok := sysutil.HiddenDesktopHandle(); ok && procGetThreadDesktop.Find() == nil && procSetThreadDesktop.Find() == nil && procGetCurrentThreadId.Find() == nil {
			tid, _, _ := procGetCurrentThreadId.Call()
			if tid != 0 {
				origDesk, _, _ = procGetThreadDesktop.Call(tid)
				if origDesk != 0 && origDesk != hDesk {
					if r, _, _ := procSetThreadDesktop.Call(hDesk); r != 0 {
						switched = true
					}
				}
			}
		}
		if switched {
			defer func() { _, _, _ = procSetThreadDesktop.Call(origDesk) }()
		}
		hr, _, _ = procCreatePseudoConsole.Call(
			packCoord(o.Cols, o.Rows),
			uintptr(inR),
			uintptr(outW),
			0,
			uintptr(unsafe.Pointer(&console)),
		)
	}()
	_ = syscall.CloseHandle(inR)
	_ = syscall.CloseHandle(outW)
	if hr != 0 {
		_ = syscall.CloseHandle(inW)
		_ = syscall.CloseHandle(outR)
		return nil, fmt.Errorf("pty: CreatePseudoConsole failed: %w", syscall.Errno(hr&0xFFFF))
	}

	p := &winPTY{
		console:  console,
		in:       os.NewFile(uintptr(inW), "conpty-in"),
		out:      os.NewFile(uintptr(outR), "conpty-out"),
		waitDone: make(chan struct{}),
	}
	if err := p.spawn(o); err != nil {
		_ = p.Close()
		_ = p.out.Close()
		return nil, err
	}
	// Start background wait watcher so GracefulStop and Wait share one single handle close.
	go p.runWait()
	return p, nil
}

func (p *winPTY) spawn(o Options) error {
	var size uintptr
	_, _, _ = procInitializeProcThreadAttributeList.Call(0, 1, 0, uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return errors.New("pty: InitializeProcThreadAttributeList returned size 0")
	}
	list := make([]byte, size)
	if r, _, err := procInitializeProcThreadAttributeList.Call(uintptr(unsafe.Pointer(&list[0])), 1, 0, uintptr(unsafe.Pointer(&size))); r == 0 {
		return fmt.Errorf("pty: InitializeProcThreadAttributeList: %w", err)
	}
	defer procDeleteProcThreadAttributeList.Call(uintptr(unsafe.Pointer(&list[0])))

	if r, _, err := procUpdateProcThreadAttribute.Call(
		uintptr(unsafe.Pointer(&list[0])),
		0,
		attrPseudoConsole,
		p.console,
		unsafe.Sizeof(p.console),
		0,
		0,
	); r == 0 {
		return fmt.Errorf("pty: UpdateProcThreadAttribute: %w", err)
	}

	si := startupInfoEx{attributes: uintptr(unsafe.Pointer(&list[0]))}
	si.Cb = uint32(unsafe.Sizeof(si))
	// Launch the ConPTY child process tree inside StarHelm's isolated invisible Win32 desktop
	// ("StarHelmHeadless") so any grandchild console processes spawned by AI CLIs or MCP servers
	// (e.g. magpie -> powershell.exe / pwsh.exe / node.exe / cmd.exe / reg.exe / git.exe) can NEVER
	// flash black console windows on the user's visible desktop.
	if desk, ok := sysutil.EnsureHiddenDesktop(); ok {
		if dPtr, dErr := syscall.UTF16PtrFromString(desk); dErr == nil {
			si.Desktop = dPtr
		}
	}
	si.Flags = syscall.STARTF_USESTDHANDLES | syscall.STARTF_USESHOWWINDOW
	si.ShowWindow = syscall.SW_HIDE
	si.StdInput = syscall.InvalidHandle
	si.StdOutput = syscall.InvalidHandle
	si.StdErr = syscall.InvalidHandle

	cmdStr := buildWindowsCommandLine(o.Path, o.Args)
	cmdline, err := syscall.UTF16PtrFromString(cmdStr)
	if err != nil {
		return err
	}
	var dir *uint16
	if strings.TrimSpace(o.Dir) != "" {
		dir, err = syscall.UTF16PtrFromString(o.Dir)
		if err != nil {
			return err
		}
	}
	envSlice := ensureTerminalEnv(o.Env)
	block := encodeEnvironmentBlock(envSlice)
	envPtr := &block[0]

	var pi syscall.ProcessInformation
	err = syscall.CreateProcess(
		nil,
		cmdline,
		nil,
		nil,
		false,
		extendedStartupInfoPresent|createUnicodeEnvironment|windows.CREATE_SUSPENDED,
		envPtr,
		dir,
		&si.StartupInfo,
		&pi,
	)
	if err != nil {
		return fmt.Errorf("pty: start %s: %w", o.Path, err)
	}
	p.process = pi.Process
	p.pid = int(pi.ProcessId)

	// Assign the suspended process to a Job Object BEFORE resuming its main thread (without SILENT_BREAKAWAY_OK!)
	// so EVERY descendant process (node.exe, shell subcommands) stays inside the job and is terminated on Kill/Close.
	if job, jErr := windows.CreateJobObject(nil, nil); jErr == nil && job != 0 {
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, sErr := windows.SetInformationJobObject(
			job,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
		); sErr == nil {
			if aErr := windows.AssignProcessToJobObject(job, windows.Handle(pi.Process)); aErr == nil {
				p.job = job
			} else {
				_ = windows.CloseHandle(job)
			}
		} else {
			_ = windows.CloseHandle(job)
		}
	}
	_, _ = windows.ResumeThread(windows.Handle(pi.Thread))
	_ = syscall.CloseHandle(pi.Thread)
	return nil
}

func (p *winPTY) runWait() {
	defer close(p.waitDone)
	defer func() {
		p.mu.Lock()
		proc := p.process
		p.process = 0
		console := p.console
		p.console = 0
		p.mu.Unlock()
		if proc != 0 {
			_ = syscall.CloseHandle(proc)
		}
		// Close ONLY the ConPTY pseudo-console on natural child exit (NOT p.out) so conhost closes
		// the pipe write end and Read() drains all trailing output cleanly to io.EOF before p.Close() closes p.out!
		if console != 0 {
			go func() {
				_, _, _ = procClosePseudoConsole.Call(console)
			}()
		}
	}()
	p.mu.Lock()
	proc := p.process
	p.mu.Unlock()
	if proc == 0 {
		return
	}
	if _, err := syscall.WaitForSingleObject(proc, syscall.INFINITE); err != nil {
		p.waitErr = err
		return
	}
	var code uint32
	if err := syscall.GetExitCodeProcess(proc, &code); err != nil {
		p.waitErr = err
	} else {
		p.exitCode = int(code)
	}
}

func (p *winPTY) Read(b []byte) (int, error) {
	n, err := p.out.Read(b)
	if err != nil && (errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.ERROR_BROKEN_PIPE)) {
		return n, io.EOF
	}
	return n, err
}

func (p *winPTY) Write(b []byte) (int, error) {
	p.mu.Lock()
	closed := p.closed || p.console == 0
	in := p.in
	p.mu.Unlock()
	if closed || in == nil {
		return 0, ErrClosed
	}
	n, err := in.Write(b)
	if errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.ERROR_BROKEN_PIPE) {
		return n, ErrClosed
	}
	return n, err
}

func (p *winPTY) Resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.console == 0 || p.closed {
		return ErrClosed
	}
	hr, _, _ := procResizePseudoConsole.Call(p.console, packCoord(cols, rows))
	if hr != 0 {
		return fmt.Errorf("pty: ResizePseudoConsole: %w", syscall.Errno(hr&0xFFFF))
	}
	return nil
}

func (p *winPTY) Wait() (int, error) {
	<-p.waitDone
	return p.exitCode, p.waitErr
}

func (p *winPTY) GracefulStop(timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	// Send Ctrl+C twice (common CLI interrupt) then Ctrl+D (EOF) before escalating.
	_, _ = p.Write([]byte{0x03})
	select {
	case <-p.waitDone:
		_ = p.Close()
		return nil
	case <-time.After(min(timeout/3, 400*time.Millisecond)):
	}
	_, _ = p.Write([]byte{0x03, 0x04})
	select {
	case <-p.waitDone:
		_ = p.Close()
		return nil
	case <-time.After(timeout):
	}
	_ = p.Kill()
	_ = p.Close()
	return nil
}

func (p *winPTY) Kill() error {
	p.mu.Lock()
	job := p.job
	p.job = 0
	if p.process != 0 {
		// Terminate while holding p.mu so runWait() cannot CloseHandle(p.process) concurrently (zero handle recycling race!)
		_ = syscall.TerminateProcess(p.process, 1)
	}
	p.mu.Unlock()
	if job != 0 {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
	}
	return nil
}

func (p *winPTY) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		console := p.console
		p.console = 0
		job := p.job
		p.job = 0
		in := p.in
		out := p.out
		p.mu.Unlock()

		if in != nil {
			_ = in.Close()
		}
		if console != 0 {
			// ClosePseudoConsole in background prevents pre-24H2 deadlock while Read drains remaining bytes.
			go func() {
				_, _, _ = procClosePseudoConsole.Call(console)
				if out != nil {
					_ = out.Close()
				}
			}()
		} else if out != nil {
			_ = out.Close()
		}
		if job != 0 {
			_ = windows.CloseHandle(job)
		}
	})
	return nil
}

func (p *winPTY) PID() int { return p.pid }

func packCoord(cols, rows int) uintptr {
	c := uint16(max(1, min(cols, 0x7FFF)))
	r := uint16(max(1, min(rows, 0x7FFF)))
	return uintptr(c) | uintptr(r)<<16
}

func buildWindowsCommandLine(path string, args []string) string {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	if ext == ".cmd" || ext == ".bat" {
		innerParts := make([]string, 0, len(args)+1)
		innerParts = append(innerParts, quoteCmdArg(path))
		for _, a := range args {
			innerParts = append(innerParts, quoteCmdArg(a))
		}
		comspec := os.Getenv("ComSpec")
		if strings.TrimSpace(comspec) == "" {
			comspec = `C:\Windows\System32\cmd.exe`
		}
		// cmd /d /s /c "..." strips ONLY the outermost pair of quotes when /s is set.
		return syscall.EscapeArg(comspec) + ` /d /s /c "` + strings.Join(innerParts, " ") + `"`
	}
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, syscall.EscapeArg(path))
	for _, a := range args {
		parts = append(parts, syscall.EscapeArg(a))
	}
	return strings.Join(parts, " ")
}

func quoteCmdArg(s string) string {
	// Strip CR/LF so cmd.exe can never execute injected lines.
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")
	if s == "" {
		return `""`
	}
	// Escape CRT backslashes preceding quotes or end-of-string and neutralize cmd.exe metacharacters.
	var sb strings.Builder
	needsQuote := strings.ContainsAny(s, " \t\"%&()[]{}^=;!'+,`~|<>")
	if !needsQuote {
		return s
	}
	sb.WriteByte('"')
	bsCount := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' {
			bsCount++
			continue
		}
		if c == '"' {
			for j := 0; j < bsCount*2+1; j++ {
				sb.WriteByte('\\')
			}
			bsCount = 0
			sb.WriteByte('"')
			continue
		}
		for j := 0; j < bsCount; j++ {
			sb.WriteByte('\\')
		}
		bsCount = 0
		if c == '%' {
			sb.WriteString("%%")
		} else {
			sb.WriteByte(c)
		}
	}
	for j := 0; j < bsCount*2; j++ {
		sb.WriteByte('\\')
	}
	sb.WriteByte('"')
	return sb.String()
}

func ensureTerminalEnv(env []string) []string {
	var base []string
	if len(env) > 0 {
		base = append([]string(nil), env...)
	} else {
		base = os.Environ()
	}
	hasKey := func(k string) bool {
		prefix := strings.ToLower(k) + "="
		for _, kv := range base {
			if strings.HasPrefix(strings.ToLower(kv), prefix) {
				return true
			}
		}
		return false
	}
	if !hasKey("TERM") {
		base = append(base, "TERM=xterm-256color")
	}
	if !hasKey("COLORTERM") {
		base = append(base, "COLORTERM=truecolor")
	}
	if !hasKey("FORCE_COLOR") {
		base = append(base, "FORCE_COLOR=1")
	}
	// Prevent CLI background auto-updaters (e.g. `agy.exe --bg-updater` every 15 min) from
	// spawning detached console processes that flash Windows 11 Windows Terminal windows.
	if !hasKey("AGY_CLI_DISABLE_AUTO_UPDATE") {
		base = append(base, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	}
	if !hasKey("DISABLE_AUTOUPDATER") {
		base = append(base, "DISABLE_AUTOUPDATER=1")
	}
	if !hasKey("DISABLE_AUTO_UPDATE") {
		base = append(base, "DISABLE_AUTO_UPDATE=true")
	}
	return base
}

func encodeEnvironmentBlock(env []string) []uint16 {
	var b []uint16
	for _, kv := range env {
		b = append(b, utf16.Encode([]rune(kv))...)
		b = append(b, 0)
	}
	if len(b) == 0 {
		b = append(b, 0)
	}
	return append(b, 0)
}
