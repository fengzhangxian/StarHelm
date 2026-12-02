//go:build (darwin && !ios) || (linux && !android)

package pty

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

type unixPTY struct {
	mu        sync.Mutex
	master    *os.File
	wakeR     *os.File
	wakeW     *os.File
	cmd       *exec.Cmd
	waitDone  chan struct{}
	exitCode  int
	waitErr   error
	closed    bool
	closeOnce sync.Once
}

func startPlatform(o Options) (Process, error) {
	master, slaveName, err := openMaster()
	if err != nil {
		return nil, err
	}
	slave, err := os.OpenFile(slaveName, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("pty: open slave %s: %w", slaveName, err)
	}
	defer slave.Close()

	if err := setWinSize(master, o.Cols, o.Rows); err != nil {
		_ = master.Close()
		return nil, err
	}

	argv := append([]string{o.Path}, o.Args...)
	cmd := &exec.Cmd{
		Path:   o.Path,
		Args:   argv,
		Dir:    o.Dir,
		Env:    ensureUnixTerminalEnv(o.Env),
		Stdin:  slave,
		Stdout: slave,
		Stderr: slave,
		SysProcAttr: &syscall.SysProcAttr{
			Setsid:  true,
			Setctty: true,
			Ctty:    0,
		},
	}
	if err := cmd.Start(); err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("pty: start %s: %w", o.Path, err)
	}

	wakeR, wakeW, pErr := os.Pipe()
	if pErr != nil {
		_ = master.Close()
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("pty: wakeup pipe: %w", pErr)
	}
	p := &unixPTY{
		master:   master,
		wakeR:    wakeR,
		wakeW:    wakeW,
		cmd:      cmd,
		waitDone: make(chan struct{}),
	}
	go p.runWait()
	return p, nil
}

func (p *unixPTY) runWait() {
	defer close(p.waitDone)
	err := p.cmd.Wait()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				p.exitCode = 128 + int(ws.Signal())
			} else {
				p.exitCode = exitErr.ExitCode()
			}
			return
		}
		p.waitErr = err
	}
}

func (p *unixPTY) Read(b []byte) (int, error) {
	for {
		n, err := p.master.Read(b)
		if n > 0 {
			return n, nil
		}
		if err == nil {
			return 0, nil
		}
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
			if werr := p.waitReadable(); werr != nil {
				return 0, werr
			}
			continue
		}
		if errors.Is(err, syscall.EIO) || errors.Is(err, os.ErrClosed) {
			return 0, io.EOF
		}
		return 0, err
	}
}

func (p *unixPTY) waitReadable() error {
	c, err := p.master.SyscallConn()
	if err != nil {
		return io.EOF
	}
	wc, wErr := p.wakeR.SyscallConn()
	if wErr != nil {
		return io.EOF
	}
	var masterFD, wakeFD int32 = -1, -1
	_ = c.Control(func(fd uintptr) { masterFD = int32(fd) })
	_ = wc.Control(func(fd uintptr) { wakeFD = int32(fd) })
	if masterFD < 0 || wakeFD < 0 {
		return io.EOF
	}
	for {
		p.mu.Lock()
		closed := p.closed
		p.mu.Unlock()
		if closed {
			return io.EOF
		}
		fds := []unix.PollFd{
			{Fd: masterFD, Events: unix.POLLIN},
			{Fd: wakeFD, Events: unix.POLLIN},
		}
		n, pErr := unix.Poll(fds, 250)
		if pErr == unix.EINTR {
			continue
		}
		if pErr != nil {
			return pErr
		}
		if n > 0 {
			if fds[1].Revents != 0 {
				return io.EOF
			}
			if fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
				return nil
			}
		}
	}
}

func (p *unixPTY) Write(b []byte) (int, error) {
	p.mu.Lock()
	closed := p.closed
	m := p.master
	p.mu.Unlock()
	if closed || m == nil {
		return 0, ErrClosed
	}
	n, err := m.Write(b)
	if errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EIO) {
		return n, ErrClosed
	}
	return n, err
}

func (p *unixPTY) Resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.master == nil {
		return ErrClosed
	}
	return setWinSize(p.master, cols, rows)
}

func (p *unixPTY) Wait() (int, error) {
	<-p.waitDone
	return p.exitCode, p.waitErr
}

func (p *unixPTY) GracefulStop(timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGINT)
	}
	select {
	case <-p.waitDone:
		_ = p.Close()
		return nil
	case <-time.After(min(timeout/2, 500*time.Millisecond)):
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
	}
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

func (p *unixPTY) Kill() error {
	if p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

func (p *unixPTY) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		m := p.master
		wr := p.wakeR
		ww := p.wakeW
		p.mu.Unlock()
		if ww != nil {
			_ = ww.Close()
		}
		if m != nil {
			_ = m.Close()
		}
		if wr != nil {
			_ = wr.Close()
		}
	})
	return nil
}

func (p *unixPTY) PID() int {
	if p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func setWinSize(f *os.File, cols, rows int) error {
	ws := struct {
		row, col, xpixel, ypixel uint16
	}{
		row: uint16(max(1, min(rows, 0xFFFF))),
		col: uint16(max(1, min(cols, 0xFFFF))),
	}
	return ioctl(f, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
}

func ioctl(f *os.File, req uintptr, arg unsafe.Pointer) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	err = c.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	})
	if err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

func ensureUnixTerminalEnv(env []string) []string {
	var base []string
	if len(env) > 0 {
		base = append([]string(nil), env...)
	} else {
		base = os.Environ()
	}
	hasKey := func(k string) bool {
		prefix := k + "="
		for _, kv := range base {
			if strings.HasPrefix(kv, prefix) {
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
	if !hasKey("LANG") {
		base = append(base, "LANG=en_US.UTF-8")
	}
	return base
}
