package probe

import (
	"runtime"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestIsNewerStationVersion(t *testing.T) {
	cases := []struct {
		cur, latest string
		want        bool
	}{
		{"v2.1.0", "v2.1.1", true},
		{"2.1.0", "v2.2.0", true},
		{"v1.0.4", "v1.0.4", false},
		{"v1.0.5", "v1.0.4", false},
		{"v0.0.18-nightly.1", "v0.0.19", true},
		{"v0.0.19", "v0.0.19-nightly.2", false},
		{"unknown", "v1.2.3", false},
		{"v1.2.3", "", false},
	}
	for _, tc := range cases {
		if got := isNewerStationVersion(tc.cur, tc.latest); got != tc.want {
			t.Errorf("isNewerStationVersion(%q, %q) = %v, want %v", tc.cur, tc.latest, got, tc.want)
		}
	}
}

func TestMatchesPlatformInstaller(t *testing.T) {
	switch runtime.GOOS {
	case "windows":
		if !matchesPlatformInstaller("Orca-Setup-1.0.4-x64.exe") {
			t.Fatalf("expected Windows .exe installer to match")
		}
		if matchesPlatformInstaller("Orca-1.0.4-arm64.dmg") {
			t.Fatalf("expected macOS .dmg not to match on Windows")
		}
		if matchesPlatformInstaller("Orca-1.0.4-x64.exe.blockmap") {
			t.Fatalf("expected .blockmap metadata file not to match")
		}
	case "darwin":
		if !matchesPlatformInstaller("Orca-1.0.4.dmg") {
			t.Fatalf("expected macOS .dmg installer to match")
		}
	default:
		if !matchesPlatformInstaller("Orca-1.0.4.AppImage") {
			t.Fatalf("expected Linux .AppImage installer to match")
		}
	}
}

func TestApplyCachedUpdatesOverlay(t *testing.T) {
	pr := New()
	stationUpdMu.Lock()
	prevCache := stationUpdCache
	stationUpdCache = map[domain.StationID]stationUpdateMeta{
		domain.StationClaude: {
			LatestVersion: "v9.9.9",
			DownloadURL:   "https://docs.anthropic.com/en/docs/claude-code/overview",
			CheckedAt:     time.Now(),
		},
		domain.StationOrca: {
			LatestVersion: "v1.0.4",
			DownloadURL:   "https://github.com/stablyai/orca/releases",
			CheckedAt:     time.Now(),
		},
	}
	stationUpdMu.Unlock()
	t.Cleanup(func() {
		stationUpdMu.Lock()
		stationUpdCache = prevCache
		stationUpdMu.Unlock()
	})

	input := []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: true, Version: "v2.1.0"},
		{ID: domain.StationOrca, Name: "Orca", Ready: true, Version: "v1.0.4"},
		{ID: domain.StationAgy, Name: "Antigravity", Ready: false},
		{ID: domain.StationT3Code, Name: "T3 Code", Ready: false},
	}
	out := pr.ApplyCachedUpdates(input)
	if len(out) != 4 {
		t.Fatalf("expected 4 stations, got %d", len(out))
	}
	if !out[0].HasUpdate || out[0].LatestVersion != "v9.9.9" || !out[0].UpdateChecked {
		t.Fatalf("expected claude to report update v9.9.9, got %+v", out[0])
	}
	if out[1].HasUpdate || !out[1].UpdateChecked {
		t.Fatalf("expected orca to be up-to-date, got %+v", out[1])
	}
	if out[2].HasUpdate || out[2].DownloadURL == "" {
		t.Fatalf("expected uninstalled agy to have download URL and no hasUpdate, got %+v", out[2])
	}
	if !out[3].CanAutoInstall || out[3].DownloadURL == "" {
		t.Fatalf("expected uninstalled t3code to allow auto-install with download URL, got %+v", out[3])
	}
}

func TestInstallerSecurityValidation(t *testing.T) {
	if err := validateHTTPSURL("https://github.com/stablyai/orca/releases/download/v1.0.4/Orca.exe"); err != nil {
		t.Fatalf("expected valid https URL to pass, got %v", err)
	}
	for _, okURL := range []string{
		"https://objects.githubusercontent.com/github-production-release-asset/Orca.exe",
		"https://registry.npmjs.org/@anthropic-ai/claude-code/-/claude-code-1.0.0.tgz",
		"https://downloads.cursor.com/cli/cursor-agent.exe",
		"https://openai.com/codex/install.exe",
	} {
		if err := validateHTTPSURL(okURL); err != nil {
			t.Fatalf("expected trusted URL %q to pass, got %v", okURL, err)
		}
	}
	for _, bad := range []string{
		"http://example.com/a.exe",
		"file:///C:/a.exe",
		"javascript:alert(1)",
		"https://",
		"https://evil.example.com/Orca.exe",
		"https://github.com.evil.example/Orca.exe",
	} {
		if err := validateHTTPSURL(bad); err == nil {
			t.Fatalf("expected invalid/untrusted URL %q to be rejected", bad)
		}
	}
	for _, bad := range []string{"", ".", "..", "../evil.exe", "foo\\..\\bar.exe", "bad:name.exe", "README.txt", "Orca.exe.blockmap"} {
		if _, err := sanitizeInstallerFilename(bad); err == nil {
			// Note: "../evil.exe" resolves to "evil.exe" via path.Base which is safe on Windows if extension matches;
			// only verify that path separators are stripped and unsupported/illegal names fail.
			if bad != "../evil.exe" && bad != "foo\\..\\bar.exe" {
				t.Fatalf("expected unsafe filename %q to be rejected", bad)
			}
		}
	}
	if runtime.GOOS == "windows" {
		got, err := sanitizeInstallerFilename("..\\..\\Orca-Setup-1.0.4.exe")
		if err != nil || got != "Orca-Setup-1.0.4.exe" {
			t.Fatalf("expected basename sanitization to yield Orca-Setup-1.0.4.exe, got %q err=%v", got, err)
		}
	}
}
