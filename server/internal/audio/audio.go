// Package audio holds small PCM helpers shared by the media, STT, TTS and VAD
// code. PCM is always signed 16-bit little-endian mono unless a function says
// otherwise.
package audio

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
)

const (
	// MicRate is the sample rate of microphone audio sent phone → server.
	MicRate = 16000
	// PlayRate is the sample rate of playback audio sent server → phone.
	PlayRate = 24000
)

// BytesToInt16 decodes s16le bytes into samples. A trailing odd byte is
// ignored.
func BytesToInt16(b []byte) []int16 {
	out := make([]int16, len(b)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
	}
	return out
}

// Int16ToBytes encodes samples as s16le bytes.
func Int16ToBytes(s []int16) []byte {
	out := make([]byte, 2*len(s))
	for i, v := range s {
		binary.LittleEndian.PutUint16(out[2*i:], uint16(v))
	}
	return out
}

// DurationMs returns how many milliseconds pcmBytes of s16le mono audio last
// at sampleRate. It returns 0 for a non-positive sampleRate.
func DurationMs(pcmBytes int, sampleRate int) int {
	if sampleRate <= 0 || pcmBytes <= 0 {
		return 0
	}
	return int(int64(pcmBytes/2) * 1000 / int64(sampleRate))
}

// Resample converts s16le mono PCM from one sample rate to another with linear
// interpolation (no low-pass filter). When from == to, or either rate is not
// positive, it returns an unchanged copy.
func Resample(pcm []byte, from, to int) []byte {
	if from == to || from <= 0 || to <= 0 {
		return append([]byte(nil), pcm[:len(pcm)&^1]...)
	}
	in := BytesToInt16(pcm)
	if len(in) == 0 {
		return []byte{}
	}
	n := int((int64(len(in))*int64(to) + int64(from)/2) / int64(from))
	out := make([]int16, n)
	step := float64(from) / float64(to)
	last := len(in) - 1
	for i := range out {
		pos := float64(i) * step
		x0 := int(pos)
		if x0 >= last {
			out[i] = in[last]
			continue
		}
		frac := pos - float64(x0)
		v := float64(in[x0])*(1-frac) + float64(in[x0+1])*frac
		out[i] = clamp16(math.Round(v))
	}
	return Int16ToBytes(out)
}

// Tone returns a sine wave of freqHz lasting ms at sampleRate. amplitude is
// the peak level from 0 to 1 (clamped). The first and last 5 ms fade in and
// out linearly so the tone does not click.
func Tone(freqHz float64, ms int, sampleRate int, amplitude float64) []byte {
	n := samplesFor(ms, sampleRate)
	amplitude = clampUnit(amplitude)
	fade := sampleRate * 5 / 1000
	if fade > n/2 {
		fade = n / 2
	}
	out := make([]int16, n)
	for i := range out {
		g := amplitude
		if fade > 0 {
			if i < fade {
				g *= float64(i) / float64(fade)
			} else if n-1-i < fade {
				g *= float64(n-1-i) / float64(fade)
			}
		}
		v := g * 32767 * math.Sin(2*math.Pi*freqHz*float64(i)/float64(sampleRate))
		out[i] = clamp16(math.Round(v))
	}
	return Int16ToBytes(out)
}

// Silence returns ms of digital silence at sampleRate.
func Silence(ms int, sampleRate int) []byte {
	return make([]byte, 2*samplesFor(ms, sampleRate))
}

// Noise returns ms of uniform white noise at sampleRate. amplitude is the peak
// level from 0 to 1 (clamped); the RMS level is about amplitude/√3. The same
// seed always gives the same samples.
func Noise(ms int, sampleRate int, amplitude float64, seed int64) []byte {
	n := samplesFor(ms, sampleRate)
	amplitude = clampUnit(amplitude)
	r := rand.New(rand.NewPCG(uint64(seed), 0x9e3779b97f4a7c15))
	out := make([]int16, n)
	for i := range out {
		v := (r.Float64()*2 - 1) * amplitude * 32767
		out[i] = clamp16(math.Round(v))
	}
	return Int16ToBytes(out)
}

// RMSdBFS returns the RMS level of frame in dB relative to full scale
// (32768). An empty or all-zero frame returns -120, which is also the floor.
func RMSdBFS(frame []int16) float64 {
	if len(frame) == 0 {
		return -120
	}
	var sum float64
	for _, v := range frame {
		f := float64(v)
		sum += f * f
	}
	if sum == 0 {
		return -120
	}
	db := 20 * math.Log10(math.Sqrt(sum/float64(len(frame)))/32768)
	if db < -120 {
		return -120
	}
	return db
}

func samplesFor(ms, sampleRate int) int {
	if ms <= 0 || sampleRate <= 0 {
		return 0
	}
	return int(int64(ms) * int64(sampleRate) / 1000)
}

func clampUnit(v float64) float64 {
	if v < 0 || math.IsNaN(v) {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clamp16(v float64) int16 {
	if v > math.MaxInt16 {
		return math.MaxInt16
	}
	if v < math.MinInt16 {
		return math.MinInt16
	}
	return int16(v)
}
