// Package vad decides when the caller starts and stops talking during a
// listening window.
//
// TODO(v2): silero — add a Silero VAD implementation behind a build tag (it
// needs onnxruntime); the energy detector stays the dependency-free default.
package vad

import (
	"math"
	"sort"

	"github.com/SamWang8891/agent-call/server/internal/audio"
)

// Event is what a VAD reports for one frame.
type Event int

const (
	// None means nothing changed.
	None Event = iota
	// SpeechStart means the caller started talking.
	SpeechStart
	// SpeechEnd means the caller stopped talking; it fires once per utterance.
	SpeechEnd
)

func (e Event) String() string {
	switch e {
	case None:
		return "none"
	case SpeechStart:
		return "speech_start"
	case SpeechEnd:
		return "speech_end"
	}
	return "unknown"
}

// VAD consumes 16-bit mono PCM frames one at a time.
type VAD interface {
	// Reset forgets everything; the next frame starts a new listening window.
	Reset()
	// Process classifies one frame and reports at most one event.
	Process(frame []int16) Event
}

// EnergyConfig tunes the energy detector. Zero fields take the defaults.
type EnergyConfig struct {
	SampleRate    int     // default 16000
	FrameMs       int     // default 20: nominal frame length; frames of any length are accepted
	CalibrationMs int     // default 300: the first frames after the listen beep seed the noise floor
	ThresholdDB   float64 // default 12: speech = frame RMS above noise floor + this
	StartFrames   int     // default 3 consecutive speech frames → SpeechStart
	SilenceMs     int     // default 900: below threshold this long after speech started → SpeechEnd
	MinFloorDB    float64 // default -60: the noise floor never goes below this
}

func (c EnergyConfig) withDefaults() EnergyConfig {
	if c.SampleRate <= 0 {
		c.SampleRate = audio.MicRate
	}
	if c.FrameMs <= 0 {
		c.FrameMs = 20
	}
	if c.CalibrationMs <= 0 {
		c.CalibrationMs = 300
	}
	if c.ThresholdDB == 0 {
		c.ThresholdDB = 12
	}
	if c.StartFrames <= 0 {
		c.StartFrames = 3
	}
	if c.SilenceMs <= 0 {
		c.SilenceMs = 900
	}
	if c.MinFloorDB == 0 {
		c.MinFloorDB = -60
	}
	return c
}

const (
	// floorWindowMs is how much recent non-speech audio the noise floor
	// tracker looks at.
	floorWindowMs = 1500
	// floorPercentile picks a robust minimum from the calibration window and
	// from the tracking window, so a few dropped (all-zero) frames do not drag
	// the floor down. A floor that is too low cannot recover (noise then reads
	// as speech and never enters the window), while one that is too high drops
	// at the first quiet frame, so the estimate errs high.
	floorPercentile = 0.2
	// floorRiseDBPerSec caps how fast the floor may rise; it may drop at once.
	floorRiseDBPerSec = 3.0
)

type phase int

const (
	calibrating phase = iota
	waiting           // calibrated, no speech yet
	speaking          // SpeechStart sent
	done              // SpeechEnd sent; quiet until Reset
)

type level struct {
	db float64
	ms float64
}

// Energy is a pure-Go VAD that compares each frame's RMS level with an
// adaptive noise floor. The floor is seeded from the calibration window and
// then follows a robust moving minimum of recent non-speech frames, dropping at
// once and rising slowly. It is not safe for concurrent use.
type Energy struct {
	cfg EnergyConfig

	phase     phase
	cal       []level
	calMs     float64
	floor     float64
	hist      []level // non-speech frames, oldest first
	histMs    float64
	run       int // consecutive above-threshold frames before SpeechStart
	runMs     float64
	silenceMs float64
	voicedMs  float64
	scratch   []float64
}

var _ VAD = (*Energy)(nil)

// NewEnergy returns an energy VAD; zero config fields take their defaults.
func NewEnergy(cfg EnergyConfig) *Energy {
	e := &Energy{cfg: cfg.withDefaults()}
	e.Reset()
	return e
}

// Config returns the effective configuration, defaults filled in.
func (e *Energy) Config() EnergyConfig { return e.cfg }

// Reset starts a new listening window, including a new calibration.
func (e *Energy) Reset() {
	*e = Energy{cfg: e.cfg, floor: e.cfg.MinFloorDB, cal: e.cal[:0], hist: e.hist[:0], scratch: e.scratch[:0]}
}

// VoicedMs is the total length of frames classified as speech since Reset:
// the run that triggered SpeechStart and every later frame above the
// threshold, up to SpeechEnd. Short bursts that never reached SpeechStart do
// not count.
func (e *Energy) VoicedMs() int { return int(math.Round(e.voicedMs)) }

// NoiseFloorDB returns the current noise floor estimate in dBFS.
func (e *Energy) NoiseFloorDB() float64 { return e.floor }

// Process classifies one frame (any length; each call is one frame).
func (e *Energy) Process(frame []int16) Event {
	if len(frame) == 0 || e.phase == done {
		return None
	}
	if e.cfg.SampleRate <= 0 { // zero Energy{} value: behave like NewEnergy
		e.cfg = e.cfg.withDefaults()
	}
	l := level{db: audio.RMSdBFS(frame), ms: float64(len(frame)) * 1000 / float64(e.cfg.SampleRate)}
	if e.phase == calibrating {
		e.cal = append(e.cal, l)
		e.calMs += l.ms
		if e.calMs+1e-9 < float64(e.cfg.CalibrationMs) {
			return None
		}
		return e.finishCalibration()
	}
	return e.step(l)
}

// finishCalibration seeds the floor from the calibration frames, puts the
// quiet ones into the tracking window, and replays the loud frames at the end
// of the window so speech that began during calibration is not lost.
func (e *Energy) finishCalibration() Event {
	dbs := e.scratch[:0]
	for _, c := range e.cal {
		dbs = append(dbs, c.db)
	}
	e.floor = math.Max(e.percentile(dbs), e.cfg.MinFloorDB)
	e.phase = waiting

	thr := e.floor + e.cfg.ThresholdDB
	tail := len(e.cal)
	for tail > 0 && e.cal[tail-1].db > thr {
		tail--
	}
	for _, c := range e.cal[:tail] {
		if c.db <= thr {
			e.hist = append(e.hist, c)
			e.histMs += c.ms
		}
	}
	ev := None
	for _, c := range e.cal[tail:] {
		if e.step(c) == SpeechStart {
			ev = SpeechStart
		}
	}
	e.cal = e.cal[:0]
	return ev
}

func (e *Energy) step(l level) Event {
	speech := l.db > e.floor+e.cfg.ThresholdDB
	switch e.phase {
	case waiting:
		if speech {
			e.run++
			e.runMs += l.ms
			if e.run < e.cfg.StartFrames {
				return None
			}
			e.phase = speaking
			e.voicedMs += e.runMs
			e.run, e.runMs, e.silenceMs = 0, 0, 0
			return SpeechStart
		}
		e.run, e.runMs = 0, 0
		e.track(l)
	case speaking:
		if speech {
			e.voicedMs += l.ms
			e.silenceMs = 0
			return None
		}
		e.track(l)
		e.silenceMs += l.ms
		if e.silenceMs+1e-9 >= float64(e.cfg.SilenceMs) {
			e.phase = done
			return SpeechEnd
		}
	}
	return None
}

// track adds a non-speech frame to the floor window and updates the floor.
func (e *Energy) track(l level) {
	e.hist = append(e.hist, l)
	e.histMs += l.ms
	for len(e.hist) > 1 && e.histMs-e.hist[0].ms >= floorWindowMs {
		e.histMs -= e.hist[0].ms
		e.hist = e.hist[1:]
	}

	dbs := e.scratch[:0]
	for _, h := range e.hist {
		dbs = append(dbs, h.db)
	}
	target := e.percentile(dbs)

	if target < e.floor {
		e.floor = target
	} else {
		e.floor = math.Min(target, e.floor+floorRiseDBPerSec*l.ms/1000)
	}
	e.floor = math.Max(e.floor, e.cfg.MinFloorDB)
}

// percentile sorts dbs in place and returns its floorPercentile value. It
// keeps the sorted slice as scratch space for the next call.
func (e *Energy) percentile(dbs []float64) float64 {
	sort.Float64s(dbs)
	e.scratch = dbs
	return dbs[int(floorPercentile*float64(len(dbs)))]
}
