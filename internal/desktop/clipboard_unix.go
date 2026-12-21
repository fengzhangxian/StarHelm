//go:build !windows

package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"starhelm/internal/domain"
)

// CopyImageToClipboard writes an image as PNG to the macOS or Linux clipboard.
func CopyImageToClipboard(rawBytes []byte) error {
	if len(rawBytes) == 0 {
		return errors.New("图片内容为空")
	}
	img, _, err := image.Decode(bytes.NewReader(rawBytes))
	if err != nil {
		return fmt.Errorf("无法解析图片格式: %w", err)
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if runtime.GOOS == "darwin" {
		tmp, err := os.CreateTemp("", "starhelm-clip-*.png")
		if err != nil {
			return err
		}
		tmpPath := tmp.Name()
		_, wErr := tmp.Write(pngBuf.Bytes())
		_ = tmp.Close()
		defer os.Remove(tmpPath)
		if wErr != nil {
			return wErr
		}
		script := fmt.Sprintf(`set the clipboard to (read (POSIX file %q) as «class PNGf»)`, tmpPath)
		return exec.CommandContext(ctx, "osascript", "-e", script).Run()
	}
	var cmd *exec.Cmd
	if _, err := exec.LookPath("wl-copy"); err == nil {
		cmd = exec.CommandContext(ctx, "wl-copy", "-t", "image/png")
	} else if _, err := exec.LookPath("xclip"); err == nil {
		cmd = exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-t", "image/png", "-i")
	} else {
		return errors.New("未找到支持图片的系统剪贴板工具（wl-copy / xclip）")
	}
	cmd.Stdin = bytes.NewReader(pngBuf.Bytes())
	return cmd.Run()
}

// CopyTextToClipboard writes UTF-8 text to the macOS (pbcopy) or Linux clipboard.
func CopyTextToClipboard(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, "pbcopy")
		cmd.Env = append(os.Environ(), "LC_CTYPE=UTF-8", "LANG=en_US.UTF-8")
	} else if _, err := exec.LookPath("wl-copy"); err == nil {
		cmd = exec.CommandContext(ctx, "wl-copy")
	} else if _, err := exec.LookPath("xclip"); err == nil {
		cmd = exec.CommandContext(ctx, "xclip", "-selection", "clipboard")
	} else if _, err := exec.LookPath("xsel"); err == nil {
		cmd = exec.CommandContext(ctx, "xsel", "--clipboard", "--input")
	} else {
		return errors.New("未找到系统剪贴板工具")
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

// ReadClipboardText reads UTF-8 plain text from the macOS (pbpaste) or Linux clipboard.
func ReadClipboardText() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, "pbpaste")
		cmd.Env = append(os.Environ(), "LC_CTYPE=UTF-8", "LANG=en_US.UTF-8")
	} else if _, err := exec.LookPath("wl-paste"); err == nil {
		cmd = exec.CommandContext(ctx, "wl-paste", "--no-newline")
	} else if _, err := exec.LookPath("xclip"); err == nil {
		cmd = exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-o")
	} else if _, err := exec.LookPath("xsel"); err == nil {
		cmd = exec.CommandContext(ctx, "xsel", "--clipboard", "--output")
	} else {
		return "", errors.New("未找到系统剪贴板工具")
	}
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// OpenLocalFile opens any existing local file with the OS default handler (macOS `open` / Linux `xdg-open`).
func OpenLocalFile(filePath string) error {
	p := strings.TrimSpace(filePath)
	if p == "" {
		return errors.New("文件路径为空")
	}
	return startDetachedOpen(p)
}

// OpenTextScriptSafe safely reveals a text script file in Finder/file manager without executing it.
func OpenTextScriptSafe(filePath string) error {
	p := strings.TrimSpace(filePath)
	if p == "" {
		return errors.New("文件路径为空")
	}
	if runtime.GOOS == "darwin" {
		cmd := exec.Command("open", "-R", filepath.Clean(p))
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
	return startDetachedOpen(filepath.Dir(filepath.Clean(p)))
}

// OpenDingTalk opens the local DingTalk desktop client via its registered URI scheme.
func OpenDingTalk() error {
	return startDetachedOpen("dingtalk://dingtalkclient/action/open_im")
}

// OpenInExplorer reveals or opens a local directory in Finder (macOS) or file manager (Linux).
func OpenInExplorer(dir string) error {
	return startDetachedOpen(filepath.Clean(dir))
}

// RevealInExplorer highlights a local file in Finder (macOS) or opens its containing folder (Linux).
func RevealInExplorer(targetPath string) error {
	p := strings.TrimSpace(targetPath)
	if p == "" {
		return errors.New("文件路径为空")
	}
	clean := filepath.Clean(p)
	if runtime.GOOS == "darwin" {
		cmd := exec.Command("open", "-R", clean)
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
	if fi, err := os.Stat(clean); err == nil && fi.IsDir() {
		return startDetachedOpen(clean)
	}
	return startDetachedOpen(filepath.Dir(clean))
}

// OpenExternalURL opens a validated http/https link in the system default browser across macOS & Linux.
func OpenExternalURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" {
		return errors.New("仅允许打开 http/https 来源链接")
	}
	target := u.String()
	if runtime.GOOS == "darwin" {
		return openExternalURLDarwin(target)
	}
	return openExternalURLLinux(target)
}

func openExternalURLDarwin(target string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	openBin := "/usr/bin/open"
	if _, err := os.Stat(openBin); err != nil {
		openBin = "open"
	}
	if err := exec.CommandContext(ctx, openBin, target).Run(); err == nil {
		return nil
	}
	for _, app := range []string{"Google Chrome", "Microsoft Edge", "Safari", "Firefox", "Arc", "Brave Browser"} {
		c2, cancel2 := context.WithTimeout(context.Background(), 4*time.Second)
		err := exec.CommandContext(c2, openBin, "-a", app, target).Run()
		cancel2()
		if err == nil {
			return nil
		}
	}
	return errors.New("无法自动拉起 macOS 浏览器，请复制授权链接手动打开")
}

func openExternalURLLinux(target string) error {
	candidates := [][]string{
		{"xdg-open", target},
		{"gio", "open", target},
		{"sensible-browser", target},
		{"google-chrome", target},
		{"google-chrome-stable", target},
		{"chromium", target},
		{"chromium-browser", target},
		{"microsoft-edge", target},
		{"firefox", target},
		{"brave-browser", target},
	}
	var lastErr error
	for _, argv := range candidates {
		bin, err := exec.LookPath(argv[0])
		if err != nil {
			continue
		}
		cmd := exec.Command(bin, argv[1:]...)
		if err := cmd.Start(); err != nil {
			lastErr = err
			continue
		}
		go func(c *exec.Cmd) { _ = c.Wait() }(cmd)
		return nil
	}
	if lastErr != nil {
		return fmt.Errorf("无法自动拉起 Linux 浏览器（%v），请复制授权链接手动打开", lastErr)
	}
	return errors.New("未检测到可用的系统浏览器，请复制授权链接手动打开")
}

func startDetachedOpen(target string) error {
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	cmd := exec.Command(bin, target)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// IsDesktopUIPIBlocked is a no-op on macOS and Linux (Windows UIPI does not apply).
func IsDesktopUIPIBlocked() bool {
	return false
}

// CheckDesktopPrivilegeNotice is a no-op on macOS and Linux (Windows UIPI does not apply).
func CheckDesktopPrivilegeNotice() *domain.DesktopPrivilegeNotice {
	return nil
}

// MarkRelaunchDidNotElevate is a no-op on macOS and Linux.
func MarkRelaunchDidNotElevate() {}

// RelaunchElevated is only used on Windows for aligning with an elevated desktop/browser.
func RelaunchElevated(_ []string) error {
	return errors.New("当前系统无需提权重启")
}
