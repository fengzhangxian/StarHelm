//go:build windows

package desktop

import (
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	sndSync      = 0x0000
	sndAsync     = 0x0001
	sndNoDefault = 0x0002
	sndMemory    = 0x0004
	mbIconInfo   = 0x00000040
)

var (
	winmmDLL      = syscall.NewLazyDLL("winmm.dll")
	procPlaySound = winmmDLL.NewProc("PlaySoundW")
	user32SndDLL  = syscall.NewLazyDLL("user32.dll")
	procMsgBeep   = user32SndDLL.NewProc("MessageBeep")

	activeWAVBuf []byte
	activePinner *runtime.Pinner
)

func startSoundWorker() {
	soundWorkerOn.Do(func() {
		go func() {
			for req := range soundQueue {
				if req.preset == "system" {
					_, _, _ = procMsgBeep.Call(uintptr(mbIconInfo))
					continue
				}
				wav := getCachedPresetWAV(req.preset, req.volume)
				if len(wav) == 0 {
					continue
				}
				// Stop any currently playing async buffer before releasing previous pinned buffer
				_, _, _ = procPlaySound.Call(0, 0, 0)
				if activePinner != nil {
					activePinner.Unpin()
				}
				var p runtime.Pinner
				p.Pin(&wav[0])
				activePinner = &p
				activeWAVBuf = wav
				_, _, _ = procPlaySound.Call(uintptr(unsafe.Pointer(&activeWAVBuf[0])), 0, uintptr(sndMemory|sndAsync|sndNoDefault))
			}
		}()
	})
}

// PlaySoundPreset asynchronously plays a built-in StarHelm notification sound using native Windows audio.
func PlaySoundPreset(preset string, volume int) {
	p := strings.ToLower(strings.TrimSpace(preset))
	if p == "" {
		p = "chime"
	}
	if p == "none" || volume <= 0 {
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
