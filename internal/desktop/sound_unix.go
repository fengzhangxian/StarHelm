//go:build !windows

package desktop

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func startSoundWorker() {
	soundWorkerOn.Do(func() {
		go func() {
			cacheDir := filepath.Join(os.TempDir(), fmt.Sprintf("starhelm-sounds-%d", os.Getuid()))
			_ = os.MkdirAll(cacheDir, 0o700)
			for req := range soundQueue {
				if runtime.GOOS == "darwin" {
					if req.preset == "system" {
						vol := fmt.Sprintf("%.2f", float64(req.volume)/100.0)
						_ = exec.Command("afplay", "-v", vol, "/System/Library/Sounds/Glass.aiff").Run()
						continue
					}
					wav := getCachedPresetWAV(req.preset, req.volume)
					if len(wav) == 0 {
						continue
					}
					fp := filepath.Join(cacheDir, fmt.Sprintf("%s_%d.wav", req.preset, req.volume))
					if _, err := os.Stat(fp); err != nil {
						_ = os.WriteFile(fp, wav, 0o600)
					}
					_ = exec.Command("afplay", fp).Run()
					continue
				}
				// Best-effort Linux audio playback via PulseAudio/PipeWire (`paplay`) or ALSA (`aplay`).
				wav := getCachedPresetWAV(req.preset, req.volume)
				if len(wav) == 0 {
					continue
				}
				fp := filepath.Join(cacheDir, fmt.Sprintf("%s_%d.wav", req.preset, req.volume))
				if _, err := os.Stat(fp); err != nil {
					_ = os.WriteFile(fp, wav, 0o600)
				}
				if p, err := exec.LookPath("paplay"); err == nil {
					_ = exec.Command(p, fp).Run()
				} else if p, err := exec.LookPath("aplay"); err == nil {
					_ = exec.Command(p, "-q", fp).Run()
				}
			}
		}()
	})
}

// PlaySoundPreset plays a synthesized StarHelm notification sound on macOS via afplay.
func PlaySoundPreset(preset string, volume int) {
	p := strings.ToLower(strings.TrimSpace(preset))
	switch p {
	case "none":
		return
	case "duang", "pop", "success", "bell", "radar", "alert", "chime", "system":
	default:
		p = "chime"
	}
	if volume <= 0 {
		return
	}
	if volume > 100 {
		volume = 100
	}
	startSoundWorker()
	req := soundPlayReq{preset: p, volume: volume}
	select {
	case soundQueue <- req:
	default:
		select {
		case <-soundQueue:
		default:
		}
		select {
		case soundQueue <- req:
		default:
		}
	}
}
