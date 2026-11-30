package vad

import (
	"math"
	"testing"

	"github.com/SamWang8891/agent-call/server/internal/audio"
)

const rate = audio.MicRate

// seg is one piece of a synthetic clip: a tone at db dBFS RMS, or only the
// background when db is 0.
type seg struct {
	ms int
	db float64
	hz float64
}

func gap(ms int) seg                  { return seg{ms: ms} }
func talk(ms int, db float64) seg     { return seg{ms: ms, db: db, hz: 250} }
func tone(ms int, db, hz float64) seg { return seg{ms: ms, db: db, hz: hz} }

func sineAmp(db float64) float64  { return math.Pow(10, db/20) * math.Sqrt2 }
func noiseAmp(db float64) float64 { return math.Pow(10, db/20) * math.Sqrt(3) }

// build renders segs and adds white noise at noiseDB dBFS RMS on top (no
// noise when noiseDB is 0).
func build(segs []seg, noiseDB float64) []int16 {
	var pcm []int16
	for _, s := range segs {
		if s.db == 0 {
			pcm = append(pcm, audio.BytesToInt16(audio.Silence(s.ms, rate))...)
			continue
		}
		pcm = append(pcm, audio.BytesToInt16(audio.Tone(s.hz, s.ms, rate, sineAmp(s.db)))...)
	}
	if noiseDB != 0 {
		ms := len(pcm) * 1000 / rate
		n := audio.BytesToInt16(audio.Noise(ms, rate, noiseAmp(noiseDB), 1234))
		for i := range pcm {
			v := int(pcm[i]) + int(n[i])
			pcm[i] = int16(max(math.MinInt16, min(math.MaxInt16, v)))
		}
	}
	return pcm
}

type fired struct {
	ev   Event
	atMs int // end of the frame that produced the event
}

func run(v VAD, pcm []int16, frameLen int) []fired {
	var out []fired
	for i := 0; i+frameLen <= len(pcm); i += frameLen {
		if ev := v.Process(pcm[i : i+frameLen]); ev != None {
			out = append(out, fired{ev, (i + frameLen) * 1000 / rate})
		}
	}
	return out
}

func TestEnergy(t *testing.T) {
	const none = -1
	tests := []struct {
		name        string
		segs        []seg
		noiseDB     float64
		frameMs     int
		wantStartMs int // when SpeechStart should fire, or none
		wantEndMs   int // when SpeechEnd should fire, or none
		wantVoiced  int // approximate VoicedMs, checked when > 0
	}{
		{
			name:        "pure digital silence",
			segs:        []seg{gap(3000)},
			wantStartMs: none, wantEndMs: none,
		},
		{
			name:        "low noise only",
			segs:        []seg{gap(4000)},
			noiseDB:     -55,
			wantStartMs: none, wantEndMs: none,
		},
		{
			name: "short phrase",
			segs: []seg{
				gap(300),
				tone(200, -12, 250), gap(40), tone(180, -12, 320), gap(40), tone(140, -12, 220),
				gap(1500),
			},
			noiseDB:     -55,
			wantStartMs: 300 + 3*20,
			wantEndMs:   900 + 900,
			wantVoiced:  520,
		},
		{
			name: "short phrase in 10 ms frames",
			segs: []seg{
				gap(300),
				tone(200, -12, 250), gap(40), tone(180, -12, 320), gap(40), tone(140, -12, 220),
				gap(1500),
			},
			noiseDB:     -55,
			frameMs:     10,
			wantStartMs: 300 + 3*10,
			wantEndMs:   900 + 900,
			wantVoiced:  520,
		},
		{
			name: "short phrase in digital silence",
			segs: []seg{
				gap(300),
				tone(200, -12, 250), gap(40), tone(180, -12, 320), gap(40), tone(140, -12, 220),
				gap(1500),
			},
			wantStartMs: 360,
			wantEndMs:   1800,
		},
		{
			name: "long sentence with pauses shorter than SilenceMs",
			segs: []seg{
				gap(300),
				talk(800, -14), gap(500),
				tone(1000, -18, 380), gap(700),
				talk(600, -14), gap(840),
				tone(400, -16, 210),
				gap(2000),
				// After SpeechEnd the detector stays quiet until Reset.
				talk(600, -10), gap(1500),
			},
			noiseDB:     -50,
			wantStartMs: 300 + 60,
			wantEndMs:   5140 + 900,
			wantVoiced:  2800,
		},
		{
			name: "steady background noise with louder speech",
			segs: []seg{
				gap(1500),
				tone(300, -15, 230), gap(60), tone(400, -15, 330), gap(60), tone(180, -15, 280),
				gap(1500),
			},
			noiseDB:     -40,
			wantStartMs: 1500 + 60,
			wantEndMs:   2500 + 900,
		},
		{
			name:        "single 40 ms click",
			segs:        []seg{gap(800), tone(40, -6, 1000), gap(2000)},
			noiseDB:     -55,
			wantStartMs: none, wantEndMs: none,
			wantVoiced: 0,
		},
		{
			name:        "speech that begins inside the calibration window",
			segs:        []seg{gap(200), talk(600, -12), gap(1500)},
			noiseDB:     -55,
			wantStartMs: 300, // reported when calibration ends
			wantEndMs:   800 + 900,
			wantVoiced:  600,
		},
		{
			name: "noise floor rises below the threshold, speech still found",
			segs: []seg{
				gap(300),
				tone(4000, -47, 60), // hum 8 dB above the calibrated floor
				talk(600, -15), gap(1200),
			},
			noiseDB:     -55,
			wantStartMs: 4300 + 60,
			wantEndMs:   4900 + 900,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frameMs := tt.frameMs
			if frameMs == 0 {
				frameMs = 20
			}
			v := NewEnergy(EnergyConfig{})
			pcm := build(tt.segs, tt.noiseDB)
			got := run(v, pcm, rate*frameMs/1000)

			var want []fired
			if tt.wantStartMs != none {
				want = append(want, fired{SpeechStart, tt.wantStartMs})
			}
			if tt.wantEndMs != none {
				want = append(want, fired{SpeechEnd, tt.wantEndMs})
			}
			if len(got) != len(want) {
				t.Fatalf("events = %v, want %v (floor %.1f dBFS)", got, want, v.NoiseFloorDB())
			}
			const tolMs = 40
			for i := range want {
				if got[i].ev != want[i].ev || abs(got[i].atMs-want[i].atMs) > tolMs {
					t.Fatalf("event %d = %v, want %v ± %d ms (all: %v)", i, got[i], want[i], tolMs, got)
				}
			}
			if tt.wantVoiced > 0 && abs(v.VoicedMs()-tt.wantVoiced) > 60 {
				t.Errorf("VoicedMs = %d, want about %d", v.VoicedMs(), tt.wantVoiced)
			}
			if tt.wantStartMs == none && v.VoicedMs() != 0 {
				t.Errorf("VoicedMs = %d without speech", v.VoicedMs())
			}
		})
	}
}

func TestEnergyResetRearms(t *testing.T) {
	pcm := build([]seg{gap(300), talk(500, -12), gap(1200)}, -55)
	v := NewEnergy(EnergyConfig{})
	first := run(v, pcm, 320)
	if len(first) != 2 {
		t.Fatalf("first pass events = %v", first)
	}
	if ev := v.Process(make([]int16, 320)); ev != None {
		t.Fatalf("after SpeechEnd got %v", ev)
	}
	v.Reset()
	if v.VoicedMs() != 0 {
		t.Fatalf("VoicedMs after Reset = %d", v.VoicedMs())
	}
	second := run(v, pcm, 320)
	if len(second) != len(first) {
		t.Fatalf("second pass events = %v, first %v", second, first)
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("second pass events = %v, first %v", second, first)
		}
	}
}

func TestEnergyDropoutInCalibration(t *testing.T) {
	// One all-zero frame right after the beep must not pull the floor down
	// so far that steady -40 dBFS noise reads as speech.
	pcm := append(make([]int16, 320), build([]seg{gap(3000)}, -40)...)
	v := NewEnergy(EnergyConfig{})
	if got := run(v, pcm, 320); len(got) != 0 {
		t.Fatalf("events = %v, want none (floor %.1f dBFS)", got, v.NoiseFloorDB())
	}
}

func TestEnergyFloorTracking(t *testing.T) {
	v := NewEnergy(EnergyConfig{})
	run(v, build([]seg{gap(1000)}, -60), 320)
	low := v.NoiseFloorDB()
	if low < -61.5 || low > -59.5 {
		t.Fatalf("floor after -60 dBFS noise = %.1f", low)
	}
	run(v, build([]seg{gap(5000)}, -52), 320)
	if high := v.NoiseFloorDB(); high < -53.5 || high > -51.5 {
		t.Fatalf("floor after -52 dBFS noise = %.1f, want about -52", high)
	}
	run(v, build([]seg{gap(1600)}, -58), 320)
	if back := v.NoiseFloorDB(); back > -57 {
		t.Fatalf("floor did not drop back: %.1f", back)
	}
}

func TestEnergyConfigDefaults(t *testing.T) {
	got := NewEnergy(EnergyConfig{}).Config()
	want := EnergyConfig{SampleRate: 16000, FrameMs: 20, CalibrationMs: 300, ThresholdDB: 12, StartFrames: 3, SilenceMs: 900, MinFloorDB: -60}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	custom := EnergyConfig{SampleRate: 8000, FrameMs: 10, CalibrationMs: 200, ThresholdDB: 9, StartFrames: 2, SilenceMs: 500, MinFloorDB: -70}
	if got := NewEnergy(custom).Config(); got != custom {
		t.Fatalf("custom config changed: %+v", got)
	}
}

func TestEnergyEmptyFrame(t *testing.T) {
	v := NewEnergy(EnergyConfig{})
	for range 100 {
		if ev := v.Process(nil); ev != None {
			t.Fatalf("empty frame gave %v", ev)
		}
	}
}

func TestEventString(t *testing.T) {
	for ev, want := range map[Event]string{None: "none", SpeechStart: "speech_start", SpeechEnd: "speech_end", Event(9): "unknown"} {
		if got := ev.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", int(ev), got, want)
		}
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func TestEnergyZeroValue(t *testing.T) {
	var v Energy
	got := run(&v, build([]seg{gap(300), talk(500, -12), gap(1200)}, -55), 320)
	if len(got) != 2 || got[0].ev != SpeechStart || got[1].ev != SpeechEnd {
		t.Fatalf("events = %v", got)
	}
}
