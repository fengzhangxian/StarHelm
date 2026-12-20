package sysutil

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMergePATHLists(t *testing.T) {
	got := MergePATHLists(":", "/opt/homebrew/bin:/usr/bin", "/usr/bin:/bin", "/opt/homebrew/bin:/Users/me/.local/bin")
	want := "/opt/homebrew/bin:/usr/bin:/bin:/Users/me/.local/bin"
	if got != want {
		t.Fatalf("MergePATHLists mismatch:\n got: %q\nwant: %q", got, want)
	}
}

func TestDiscoverNvmNodeBinsSortsNewestFirst(t *testing.T) {
	home := t.TempDir()
	for _, ver := range []string{"v18.20.4", "v22.12.0", "v20.11.1", "v22.2.0"} {
		if err := os.MkdirAll(filepath.Join(home, ".nvm", "versions", "node", ver, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bins := discoverNvmNodeBins(home)
	if len(bins) != 4 {
		t.Fatalf("expected 4 nvm bins, got %v", bins)
	}
	if !strings.Contains(bins[0], "v22.12.0") || !strings.Contains(bins[1], "v22.2.0") || !strings.Contains(bins[2], "v20.11.1") || !strings.Contains(bins[3], "v18.20.4") {
		t.Fatalf("expected semver descending order, got %v", bins)
	}
}

func TestManagedDWSPathForOS(t *testing.T) {
	win := ManagedDWSPathForOS("windows", "", `C:\Users\me\AppData\Local`, "", `C:\Users\me`)
	if !strings.HasSuffix(filepath.ToSlash(win), "/StarHelm/bin/dws.exe") {
		t.Fatalf("unexpected windows managed dws path: %q", win)
	}
	mac := ManagedDWSPathForOS("darwin", "", "", "", "/Users/me")
	if !strings.HasSuffix(filepath.ToSlash(mac), "/Library/Application Support/StarHelm/bin/dws") {
		t.Fatalf("unexpected darwin managed dws path: %q", mac)
	}
	lin := ManagedDWSPathForOS("linux", "", "", "", "/home/me")
	if !strings.HasSuffix(filepath.ToSlash(lin), "/.local/share/starhelm/bin/dws") {
		t.Fatalf("unexpected linux managed dws path: %q", lin)
	}
}

func TestHydrateUserPATHFastAndWaitNonBlocking(t *testing.T) {
	HydrateUserPATHFast()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	WaitUserPATHHydrated(ctx)
}
