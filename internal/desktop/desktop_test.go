//go:build windows

package desktop

import (
	"bytes"
	"image/png"
	"sync/atomic"
	"testing"
	"time"
)

func TestAppIconAndFrontendURLAllowlist(t *testing.T) {
	normal := AppIcon(false)
	badged := AppIcon(true)
	if len(normal) == 0 || len(badged) == 0 {
		t.Fatalf("expected non-empty icon PNGs")
	}
	if bytes.Equal(normal, badged) {
		t.Fatalf("expected attention badge icon to differ from normal icon")
	}
	img, err := png.Decode(bytes.NewReader(badged))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if img.Bounds().Dx() != 256 || img.Bounds().Dy() != 256 {
		t.Fatalf("expected 256x256 icon, got %v", img.Bounds())
	}

	if !isFrontendURL("mygo://localhost/") || !isFrontendURL("http://mygo.localhost/index.html") {
		t.Fatalf("expected embedded frontend URLs to be allowed")
	}
	for _, bad := range []string{"https://evil.example/", "file:///C:/Windows/win.ini", "mygo://user@localhost/"} {
		if isFrontendURL(bad) {
			t.Fatalf("expected URL %q to be rejected", bad)
		}
	}
}

func TestAcquireSingleInstanceWakeLoopback(t *testing.T) {
	root := t.TempDir()
	var woken atomic.Bool
	first, already, err := AcquireSingleInstance(root, func() {
		woken.Store(true)
	})
	if err != nil || already || first == nil {
		t.Fatalf("first AcquireSingleInstance: already=%v err=%v", already, err)
	}
	defer first.Close()

	// Second acquisition on the same dataRoot should detect alreadyRunning and trigger wake callback
	second, already2, err := AcquireSingleInstance(root, nil)
	if err != nil || !already2 || second != nil {
		t.Fatalf("second AcquireSingleInstance: already=%v err=%v", already2, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for !woken.Load() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !woken.Load() {
		t.Fatalf("expected second launch to invoke onWake callback")
	}
}

func TestSoundPresetWAVGeneration(t *testing.T) {
	for _, p := range []string{"duang", "chime", "pop", "success", "bell", "radar", "alert"} {
		wav := buildPresetWAV(p, 80)
		if len(wav) <= 44 {
			t.Fatalf("preset %q produced empty WAV (%d bytes)", p, len(wav))
		}
		if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[36:40]) != "data" {
			t.Fatalf("preset %q has invalid WAV header", p)
		}
	}
	if wav := buildPresetWAV("none", 80); wav != nil {
		t.Fatalf("expected nil WAV for preset=none")
	}
	if wav := buildPresetWAV("system", 80); wav != nil {
		t.Fatalf("expected nil WAV for preset=system")
	}
	if wav := buildPresetWAV("chime", 0); wav != nil {
		t.Fatalf("expected nil WAV for volume=0")
	}
	// Verify volume scaling lowers peak amplitude
	peak := func(wav []byte) int {
		maxV := 0
		for i := 44; i+1 < len(wav); i += 2 {
			v := int(int16(uint16(wav[i]) | uint16(wav[i+1])<<8))
			if v < 0 {
				v = -v
			}
			if v > maxV {
				maxV = v
			}
		}
		return maxV
	}
	pLow := peak(buildPresetWAV("success", 30))
	pHigh := peak(buildPresetWAV("success", 90))
	if pLow == 0 || pLow >= pHigh {
		t.Fatalf("expected higher volume to have larger peak: low=%d high=%d", pLow, pHigh)
	}
}
