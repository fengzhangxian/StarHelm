package desktop

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"sync"
)

const soundRate = 44100

type soundPlayReq struct {
	preset string
	volume int
}

var (
	soundCacheMu  sync.Mutex
	wavCache      = map[string][]byte{}
	soundWorkerOn sync.Once
	soundQueue    = make(chan soundPlayReq, 4)
)

type synthNote struct {
	startSec   float64
	durSec     float64
	freqStart  float64
	freqEnd    float64
	gain       float64
	harmonic   float64
	vibratoHz  float64
	vibratoAmt float64
	decayRate  float64
}

// buildPresetWAV synthesizes a crisp, musical 16-bit 44.1kHz mono PCM WAV in memory.
// Shared across Windows and macOS so both platforms have the exact same bespoke StarHelm tones.
func buildPresetWAV(preset string, volume int) []byte {
	preset = strings.ToLower(strings.TrimSpace(preset))
	if preset == "" {
		preset = "chime"
	}
	if preset == "none" || preset == "system" {
		return nil
	}
	if volume < 0 {
		volume = 0
	} else if volume > 100 {
		volume = 100
	}
	if volume == 0 {
		return nil
	}

	var notes []synthNote
	var totalSec float64
	switch preset {
	case "duang":
		// Crisp, musical elastic impact ("Duang~"): warm marimba 4th-scoop body (G3->C4) + glassy C5 resonant bloom + airy G5 harmonic fifth (zero clipping, pleasant for daily use)
		totalSec = 0.46
		notes = []synthNote{
			{startSec: 0.000, durSec: 0.11, freqStart: 196.00, freqEnd: 261.63, gain: 0.38, harmonic: 0.14, decayRate: 5.8},
			{startSec: 0.028, durSec: 0.42, freqStart: 523.25, freqEnd: 518.00, gain: 0.34, harmonic: 0.16, vibratoHz: 9.5, vibratoAmt: 0.014, decayRate: 5.2},
			{startSec: 0.055, durSec: 0.34, freqStart: 783.99, freqEnd: 783.99, gain: 0.20, harmonic: 0.08, decayRate: 6.4},
		}
	case "pop":
		totalSec = 0.34
		notes = []synthNote{
			{startSec: 0.00, durSec: 0.13, freqStart: 480, freqEnd: 880, gain: 0.55, harmonic: 0.12},
			{startSec: 0.07, durSec: 0.24, freqStart: 1046.5, gain: 0.38, harmonic: 0.18},
		}
	case "success":
		totalSec = 0.68
		notes = []synthNote{
			{startSec: 0.00, durSec: 0.24, freqStart: 523.25, gain: 0.42, harmonic: 0.18},
			{startSec: 0.08, durSec: 0.26, freqStart: 659.25, gain: 0.44, harmonic: 0.18},
			{startSec: 0.16, durSec: 0.28, freqStart: 783.99, gain: 0.46, harmonic: 0.20},
			{startSec: 0.24, durSec: 0.42, freqStart: 1046.50, gain: 0.52, harmonic: 0.22},
		}
	case "bell":
		totalSec = 0.60
		notes = []synthNote{
			{startSec: 0.00, durSec: 0.34, freqStart: 739.99, gain: 0.48, harmonic: 0.25},
			{startSec: 0.11, durSec: 0.48, freqStart: 987.77, gain: 0.50, harmonic: 0.28},
		}
	case "radar":
		totalSec = 0.50
		notes = []synthNote{
			{startSec: 0.00, durSec: 0.18, freqStart: 880.0, gain: 0.44, harmonic: 0.10},
			{startSec: 0.13, durSec: 0.34, freqStart: 1174.66, gain: 0.48, harmonic: 0.14},
		}
	case "alert":
		totalSec = 0.56
		notes = []synthNote{
			{startSec: 0.00, durSec: 0.16, freqStart: 659.25, gain: 0.48, harmonic: 0.20},
			{startSec: 0.15, durSec: 0.15, freqStart: 783.99, gain: 0.44, harmonic: 0.20},
			{startSec: 0.29, durSec: 0.26, freqStart: 659.25, gain: 0.50, harmonic: 0.20},
		}
	default: // "chime"
		totalSec = 0.56
		notes = []synthNote{
			{startSec: 0.00, durSec: 0.30, freqStart: 1046.50, gain: 0.44, harmonic: 0.16},
			{startSec: 0.12, durSec: 0.42, freqStart: 1318.51, gain: 0.46, harmonic: 0.18},
		}
	}

	numSamples := int(totalSec * soundRate)
	mix := make([]float64, numSamples)
	volScale := float64(volume) / 100.0

	for _, n := range notes {
		startIdx := int(n.startSec * soundRate)
		lenSamples := int(n.durSec * soundRate)
		attack := int(math.Round(0.006 * float64(soundRate)))
		if attack < 1 {
			attack = 1
		}
		phase := 0.0
		decayRate := n.decayRate
		if decayRate <= 0 {
			decayRate = 4.2
		}
		for j := 0; j < lenSamples && startIdx+j < numSamples; j++ {
			t := float64(j) / float64(lenSamples)
			freq := n.freqStart
			if n.freqEnd > 0 {
				freq = n.freqStart * math.Pow(n.freqEnd/n.freqStart, t)
			}
			if n.vibratoHz > 0 && n.vibratoAmt > 0 {
				secLocal := float64(j) / float64(soundRate)
				freq *= 1.0 + n.vibratoAmt*math.Sin(2.0*math.Pi*n.vibratoHz*secLocal)*math.Exp(-2.0*t)
			}
			phase += 2.0 * math.Pi * freq / soundRate
			env := 1.0
			if j < attack {
				env = float64(j) / float64(attack)
			} else {
				env = math.Exp(-decayRate * t)
			}
			if t > 0.90 {
				env *= (1.0 - t) / 0.10
			}
			sample := math.Sin(phase) + n.harmonic*math.Sin(2.0*phase)
			mix[startIdx+j] += sample * n.gain * env * volScale
		}
	}

	dataSize := numSamples * 2
	wav := make([]byte, 44+dataSize)
	copy(wav[0:4], "RIFF")
	binary.LittleEndian.PutUint32(wav[4:8], uint32(36+dataSize))
	copy(wav[8:12], "WAVE")
	copy(wav[12:16], "fmt ")
	binary.LittleEndian.PutUint32(wav[16:20], 16)
	binary.LittleEndian.PutUint16(wav[20:22], 1)
	binary.LittleEndian.PutUint16(wav[22:24], 1)
	binary.LittleEndian.PutUint32(wav[24:28], soundRate)
	binary.LittleEndian.PutUint32(wav[28:32], soundRate*2)
	binary.LittleEndian.PutUint16(wav[32:34], 2)
	binary.LittleEndian.PutUint16(wav[34:36], 16)
	copy(wav[36:40], "data")
	binary.LittleEndian.PutUint32(wav[40:44], uint32(dataSize))

	for i, v := range mix {
		if av := math.Abs(v); av > 0.85 {
			lim := 0.85 + 0.15*math.Tanh((av-0.85)/0.15)
			if v < 0 {
				v = -lim
			} else {
				v = lim
			}
		}
		s16 := int16(math.Round(v * 30000.0))
		binary.LittleEndian.PutUint16(wav[44+i*2:44+i*2+2], uint16(s16))
	}
	return wav
}

func getCachedPresetWAV(preset string, volume int) []byte {
	key := fmt.Sprintf("%s:%d", preset, volume)
	soundCacheMu.Lock()
	if cached, ok := wavCache[key]; ok {
		soundCacheMu.Unlock()
		return cached
	}
	soundCacheMu.Unlock()

	wav := buildPresetWAV(preset, volume)
	if len(wav) == 0 {
		return nil
	}
	soundCacheMu.Lock()
	if len(wavCache) >= 32 {
		wavCache = map[string][]byte{}
	}
	wavCache[key] = wav
	soundCacheMu.Unlock()
	return wav
}
