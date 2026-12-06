package buildinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Build-time metadata injected via -ldflags "-X starhelm/internal/buildinfo.<Var>=..."
var (
	Version    = "0.1.35"
	Commit     = "dev"
	BuildDate  = ""
	GitHubRepo = "fengzhangxian/StarHelm"
	License    = "Apache-2.0"
)

// Info describes the running StarHelm binary, OS/arch, and distribution mode.
type Info struct {
	AppName     string `json:"appName"`
	Version     string `json:"version"`
	Commit      string `json:"commit"`
	BuildDate   string `json:"buildDate"`
	GOOS        string `json:"goos"`
	GOARCH      string `json:"goarch"`
	Mode        string `json:"mode"` // "portable" | "installed"
	Portable    bool   `json:"portable"`
	DataDir     string `json:"dataDir"`
	Repo        string `json:"repo"`
	RepoURL     string `json:"repoUrl"`
	ReleasesURL string `json:"releasesUrl"`
	License     string `json:"license"`
}

// ExeDir returns the directory containing the running StarHelm executable (or .app bundle parent on macOS).
func ExeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
		exe = resolved
	}
	dir := filepath.Dir(filepath.Clean(exe))
	// On macOS inside StarHelm.app/Contents/MacOS/StarHelm, treat the folder next to StarHelm.app as portable anchor.
	if runtime.GOOS == "darwin" {
		if filepath.Base(dir) == "MacOS" && filepath.Base(filepath.Dir(dir)) == "Contents" {
			appBundle := filepath.Dir(filepath.Dir(dir))
			if strings.HasSuffix(strings.ToLower(appBundle), ".app") {
				return filepath.Dir(appBundle)
			}
		}
	}
	return dir
}

// IsPortable reports whether StarHelm is running in zero-install portable mode
// (triggered by a StarHelm.portable marker file alongside the binary or STARHELM_PORTABLE=1).
func IsPortable() bool {
	if v := strings.TrimSpace(strings.ToLower(os.Getenv("STARHELM_PORTABLE"))); v == "1" || v == "true" {
		return true
	}
	dir := ExeDir()
	if dir == "" {
		return false
	}
	for _, marker := range []string{"StarHelm.portable", ".portable"} {
		if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
			return true
		}
	}
	return false
}

// ResolveDataRoot chooses the persistent SQLite/workspace data directory across Windows, macOS, Linux, and portable mode.
func ResolveDataRoot(override string) (string, error) {
	if strings.TrimSpace(override) != "" {
		return filepath.Abs(override)
	}
	if env := strings.TrimSpace(os.Getenv("STARHELM_DATA_DIR")); env != "" {
		return filepath.Abs(env)
	}
	if IsPortable() {
		if dir := ExeDir(); dir != "" {
			return filepath.Abs(filepath.Join(dir, "data"))
		}
	}
	switch runtime.GOOS {
	case "windows":
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return filepath.Abs(filepath.Join(local, "StarHelm", "Data"))
		}
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("无法定位 Windows 数据目录: %w", err)
		}
		return filepath.Abs(filepath.Join(cfgDir, "StarHelm", "Data"))
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("无法定位 macOS 用户目录: %w", err)
		}
		return filepath.Abs(filepath.Join(home, "Library", "Application Support", "StarHelm", "Data"))
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			return filepath.Abs(filepath.Join(xdg, "starhelm", "data"))
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("无法定位用户目录: %w", err)
		}
		return filepath.Abs(filepath.Join(home, ".local", "share", "starhelm", "data"))
	}
}

// Current builds the runtime metadata snapshot for Settings -> About & the auto-updater.
func Current(dataDir string) Info {
	portable := IsPortable()
	mode := "installed"
	if portable {
		mode = "portable"
	}
	repo := strings.TrimSpace(GitHubRepo)
	if repo == "" {
		repo = "fengzhangxian/StarHelm"
	}
	return Info{
		AppName:     "星舵 StarHelm",
		Version:     strings.TrimPrefix(strings.TrimSpace(Version), "v"),
		Commit:      strings.TrimSpace(Commit),
		BuildDate:   strings.TrimSpace(BuildDate),
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		Mode:        mode,
		Portable:    portable,
		DataDir:     dataDir,
		Repo:        repo,
		RepoURL:     "https://github.com/" + repo,
		ReleasesURL: "https://github.com/" + repo + "/releases",
		License:     License,
	}
}
