// Package call is the call engine: it rings the phone (with retries and
// escalation), then runs turns — play, listen, transcribe — and hands each
// result back to the caller. One goroutine owns each call; the HTTP layer
// talks to it through commands and reads state from the store and events.
package call

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/events"
	"github.com/SamWang8891/agent-call/server/internal/ids"
	"github.com/SamWang8891/agent-call/server/internal/media"
	"github.com/SamWang8891/agent-call/server/internal/metrics"
	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/push"
	"github.com/SamWang8891/agent-call/server/internal/store"
	"github.com/SamWang8891/agent-call/server/internal/stt"
	"github.com/SamWang8891/agent-call/server/internal/textproc"
	"github.com/SamWang8891/agent-call/server/internal/tts"
)

// Error is an API-visible failure with an HTTP status and a stable code.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func apiErr(status int, code, format string, a ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, a...)}
}

// Escalator is an out-of-band alert channel (Bark).
type Escalator interface {
	Name() string
	Send(ctx context.Context, title, body string) error
}

// Deps are the engine's collaborators.
type Deps struct {
	Config        *config.Config
	Store         *store.Store
	Pusher        push.Pusher
	Hub           *media.Hub
	Bus           *events.Bus
	Metrics       *metrics.Metrics
	Log           *slog.Logger
	TTS           map[string]tts.Synthesizer
	STT           map[string]stt.Transcriber
	Converter     *textproc.Converter
	Hallucination *textproc.HallucinationFilter
	Escalators    []Escalator
}

// Timing holds the engine's clocks. Every duration that the config or a
// request gives in seconds is multiplied by Unit, so tests can run a 45 s
// ring timeout in a fraction of a second. Listening is timed by received
// audio frames, not by Unit.
type Timing struct {
	Unit              time.Duration // 1 s in production
	RingGraceS        int           // seconds after ring timeout before the server gives up (5)
	ReconnectWait     time.Duration // how long a call survives without its socket (15 s, real time: the app's back-off is real time too)
	PlaybackLead      time.Duration // how far ahead of real time audio is sent (300 ms)
	PlaybackDoneSlack time.Duration // extra wait for playback_done after the audio's duration (5 s)
	TokenTTLAfterEnd  time.Duration // call_token lifetime after the call ends (60 s)
	TestCallMinGap    time.Duration // per device (30 s)
	NoAudioTimeout    time.Duration // listening with no audio frames at all (6 s)
}

func DefaultTiming() Timing {
	return Timing{
		Unit:              time.Second,
		RingGraceS:        5,
		ReconnectWait:     15 * time.Second,
		PlaybackLead:      300 * time.Millisecond,
		PlaybackDoneSlack: 5 * time.Second,
		TokenTTLAfterEnd:  60 * time.Second,
		TestCallMinGap:    30 * time.Second,
		NoAudioTimeout:    6 * time.Second,
	}
}

func (t Timing) secs(n int) time.Duration { return time.Duration(n) * t.Unit }

type Engine struct {
	d   Deps
	t   Timing
	cfg *config.Config
	log *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	calls    map[string]*callRun
	byDevice map[string]string
	lastTest map[string]time.Time
}

func New(d Deps, t Timing) *Engine {
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{
		d: d, t: t, cfg: d.Config, log: d.Log, ctx: ctx, cancel: cancel,
		calls: map[string]*callRun{}, byDevice: map[string]string{}, lastTest: map[string]time.Time{},
	}
}

// Shutdown ends every live call (end_reason error) and waits for them.
func (e *Engine) Shutdown(ctx context.Context) {
	e.cancel()
	done := make(chan struct{})
	go func() { e.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// StartOptions are internal knobs not exposed in the public request.
type StartOptions struct {
	Delay      time.Duration // wait before the first push (test calls)
	SkipPolicy bool          // test calls skip quiet hours and the hourly limit
}

// StartCall validates the request, renders the first sentence and starts the
// call goroutine. It returns as soon as the call exists.
func (e *Engine) StartCall(ctx context.Context, keyName string, req model.CallRequest, opt StartOptions) (string, error) {
	if err := e.normalize(&req); err != nil {
		return "", err
	}
	dev, err := e.resolveDevice(ctx, req.Device)
	if err != nil {
		return "", err
	}
	now := time.Now()
	if !opt.SkipPolicy {
		if err := e.checkPolicy(ctx, keyName, req.Priority, now); err != nil {
			return "", err
		}
	}
	if len(e.cfg.ServerSecret) == 0 {
		return "", apiErr(500, "internal", "server secret is not configured")
	}

	callID := ids.New(ids.Call)
	e.mu.Lock()
	if busy, ok := e.byDevice[dev.ID]; ok {
		e.mu.Unlock()
		return "", apiErr(409, "device_busy", "device %s already has call %s", dev.Name, busy)
	}
	e.byDevice[dev.ID] = callID
	e.mu.Unlock()
	release := func() {
		e.mu.Lock()
		if e.byDevice[dev.ID] == callID {
			delete(e.byDevice, dev.ID)
		}
		e.mu.Unlock()
	}

	r := newRun(e, callID, dev, keyName, req)
	// Render the first sentence before ringing: the audio is ready the moment
	// the user answers, and a broken TTS fails the request instead of the call.
	pcm, err := r.renderAll(ctx, req.Say)
	if err != nil {
		release()
		return "", apiErr(502, "tts_failed", "%v", err)
	}
	r.firstPCM = pcm

	reqJSON, _ := json.Marshal(req)
	var metaJSON string
	if req.Metadata != nil {
		b, _ := json.Marshal(req.Metadata)
		metaJSON = string(b)
	}
	r.rec = &store.Call{
		ID: callID, DeviceID: dev.ID, APIKeyName: keyName, CallerName: req.CallerName, Mode: req.Mode,
		Priority: req.Priority, Status: model.StatusCreated, RequestJSON: string(reqJSON), MetadataJSON: metaJSON, CreatedAt: now,
	}
	if err := e.d.Store.InsertCall(ctx, r.rec); err != nil {
		release()
		return "", apiErr(500, "internal", "store call: %v", err)
	}
	e.d.Bus.SetWebhook(callID, req.Webhook)
	r.sess = e.d.Hub.Open(callID)

	e.mu.Lock()
	e.calls[callID] = r
	e.mu.Unlock()
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		r.run(opt.Delay)
	}()
	return callID, nil
}

// StartTestCall is the app's "call me in 5 seconds" button.
func (e *Engine) StartTestCall(ctx context.Context, deviceID string, delay time.Duration, mode string) (string, time.Time, error) {
	e.mu.Lock()
	if last, ok := e.lastTest[deviceID]; ok && time.Since(last) < e.t.TestCallMinGap {
		e.mu.Unlock()
		return "", time.Time{}, apiErr(429, "rate_limited", "one test call per %s", e.t.TestCallMinGap)
	}
	e.lastTest[deviceID] = time.Now()
	e.mu.Unlock()
	if mode == "" {
		mode = model.ModeAnnounce
	}
	req := model.CallRequest{
		Device:     deviceID,
		CallerName: e.cfg.Messages.TestCallName,
		Mode:       mode,
		Say:        &model.Say{Text: e.cfg.Messages.TestCall},
		Ring:       &model.RingOptions{Retries: model.Ptr(0)},
	}
	id, err := e.StartCall(ctx, "test-call", req, StartOptions{Delay: delay, SkipPolicy: true})
	return id, time.Now().Add(delay), err
}

// SubmitTurn hands the next turn to a converse call that is waiting for it.
func (e *Engine) SubmitTurn(ctx context.Context, callID string, t model.Turn) (int, error) {
	if err := t.Validate(); err != nil {
		return 0, apiErr(400, "invalid_request", "%v", err)
	}
	if t.Listen != nil {
		e.fillListen(t.Listen)
	}
	r := e.live(callID)
	if r == nil {
		return 0, e.notLive(ctx, callID)
	}
	cmd := &command{kind: cmdTurn, turn: t, reply: make(chan cmdReply, 1)}
	select {
	case r.cmds <- cmd:
	case <-r.done:
		return 0, apiErr(409, "call_ended", "call %s has ended", callID)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	select {
	case rep := <-cmd.reply:
		return rep.turn, rep.err
	case <-r.done:
		return 0, apiErr(409, "call_ended", "call %s has ended", callID)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// Hangup ends a call, optionally saying something first. It returns once the
// call has ended (or at once when it already had).
func (e *Engine) Hangup(ctx context.Context, callID string, say *model.Say) error {
	if err := say.Validate(); err != nil {
		return apiErr(400, "invalid_request", "%v", err)
	}
	r := e.live(callID)
	if r == nil {
		if _, err := e.d.Store.GetCall(ctx, callID); err != nil {
			return apiErr(404, "not_found", "call %s not found", callID)
		}
		return nil
	}
	cmd := &command{kind: cmdHangup, say: say, reply: make(chan cmdReply, 1)}
	select {
	case r.cmds <- cmd:
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) live(callID string) *callRun {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[callID]
}

func (e *Engine) notLive(ctx context.Context, callID string) error {
	c, err := e.d.Store.GetCall(ctx, callID)
	if err != nil {
		return apiErr(404, "not_found", "call %s not found", callID)
	}
	if c.Status == model.StatusEnded {
		return apiErr(409, "call_ended", "call %s has ended", callID)
	}
	return apiErr(409, "call_not_waiting", "call %s is not waiting for a turn", callID)
}

// IsDeviceBusy reports whether a call is running for the device.
func (e *Engine) IsDeviceBusy(deviceID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.byDevice[deviceID]
	return ok
}

// Session returns the media session of a live call (for the WS handler).
func (e *Engine) Session(callID string) *media.Session {
	if r := e.live(callID); r != nil {
		return r.sess
	}
	return nil
}

func (e *Engine) release(r *callRun) {
	e.mu.Lock()
	delete(e.calls, r.id)
	if e.byDevice[r.dev.ID] == r.id {
		delete(e.byDevice, r.dev.ID)
	}
	e.mu.Unlock()
}

func (e *Engine) resolveDevice(ctx context.Context, name string) (*store.Device, error) {
	if name == "" {
		name = e.cfg.DefaultDevice
	}
	if name == "" {
		devs, err := e.d.Store.ListDevices(ctx)
		if err != nil {
			return nil, apiErr(500, "internal", "%v", err)
		}
		if len(devs) == 1 {
			return devs[0], nil
		}
		return nil, apiErr(400, "invalid_request", "no device given and no default_device configured (%d devices paired)", len(devs))
	}
	d, err := e.d.Store.FindDevice(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, apiErr(404, "device_not_found", "device %q not found", name)
	}
	if err != nil {
		return nil, apiErr(500, "internal", "%v", err)
	}
	if d.PushToken == "" {
		return nil, apiErr(409, "device_busy", "device %q has no push token yet; open the app once", name)
	}
	return d, nil
}

// normalize fills defaults and validates a call request in place.
func (e *Engine) normalize(req *model.CallRequest) error {
	bad := func(format string, a ...any) error { return apiErr(400, "invalid_request", format, a...) }
	if req.Mode == "" {
		req.Mode = model.ModeText
	}
	switch req.Mode {
	case model.ModeAnnounce, model.ModeVoice, model.ModeText, model.ModeConverse:
	default:
		return bad("mode must be announce, voice, text or converse")
	}
	if req.Priority == "" {
		req.Priority = model.PriorityNormal
	}
	if req.Priority != model.PriorityNormal && req.Priority != model.PriorityUrgent {
		return bad("priority must be normal or urgent")
	}
	if req.Say == nil {
		return bad("say is required")
	}
	if err := req.Say.Validate(); err != nil {
		return bad("%v", err)
	}
	if err := req.Goodbye.Validate(); err != nil {
		return bad("goodbye: %v", err)
	}
	if err := req.Listen.Validate(); err != nil {
		return bad("%v", err)
	}
	if req.CallerName == "" {
		req.CallerName = e.cfg.Call.CallerName
	}
	if len([]rune(req.CallerName)) > 60 {
		return bad("caller_name is longer than 60 characters")
	}
	if req.Repeat == nil {
		req.Repeat = model.Ptr(2)
	}
	if *req.Repeat < 0 || *req.Repeat > 5 {
		return bad("repeat must be 0..5")
	}
	if req.Ring == nil {
		req.Ring = &model.RingOptions{}
	}
	rg := req.Ring
	if rg.TimeoutS == nil {
		rg.TimeoutS = model.Ptr(e.cfg.Ring.TimeoutS)
	} else if *rg.TimeoutS < 10 || *rg.TimeoutS > 55 {
		return bad("ring.timeout_s must be 10..55")
	}
	if rg.Retries == nil {
		rg.Retries = model.Ptr(e.cfg.Ring.Retries)
	} else if *rg.Retries < 0 || *rg.Retries > 10 {
		return bad("ring.retries must be 0..10")
	}
	if rg.RetryGapS == nil {
		rg.RetryGapS = model.Ptr(e.cfg.Ring.RetryGapS)
	} else if *rg.RetryGapS < 10 || *rg.RetryGapS > 179 {
		return bad("ring.retry_gap_s must be 10..179")
	}
	if rg.RetryOnDecline == nil {
		rg.RetryOnDecline = model.Ptr(e.cfg.Ring.RetryOnDecline)
	}
	if req.CallerTimeoutS == 0 {
		req.CallerTimeoutS = e.cfg.Converse.CallerTimeoutS
	} else if req.CallerTimeoutS < 10 || req.CallerTimeoutS > 600 {
		return bad("caller_timeout_s must be 10..600")
	}
	if req.Webhook != "" {
		u, err := url.Parse(req.Webhook)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return bad("webhook must be an http(s) URL")
		}
	}

	// The first turn's listen part depends on the mode.
	switch req.Mode {
	case model.ModeAnnounce:
		req.Listen = nil
		if req.Ack {
			req.Listen = &model.Listen{Return: []string{}, Reprompt: json.RawMessage("null")}
		}
	case model.ModeVoice:
		if req.Listen == nil {
			req.Listen = &model.Listen{}
		}
		if len(req.Listen.Return) == 0 {
			req.Listen.Return = []string{"audio"}
		}
	case model.ModeText, model.ModeConverse:
		if req.Listen == nil {
			req.Listen = &model.Listen{}
		}
	}
	if req.Listen != nil {
		e.fillListen(req.Listen)
		if req.Mode == model.ModeAnnounce {
			req.Listen.Return = nil // ack only needs speech detection
		}
	}
	return nil
}

func (e *Engine) fillListen(l *model.Listen) {
	d := e.cfg.ListenDefaults
	if len(l.Return) == 0 {
		l.Return = append([]string(nil), d.Return...)
	}
	if l.STT == "" {
		l.STT = e.cfg.STT.Default
	}
	if l.Language == "" {
		l.Language = e.cfg.STT.Language
	}
	if l.Prompt == "" {
		l.Prompt = e.cfg.STT.Prompt
	}
	if l.MaxSeconds == 0 {
		l.MaxSeconds = d.MaxSeconds
	}
	if l.SilenceMs == 0 {
		l.SilenceMs = d.SilenceMs
	}
	if l.NoSpeechTimeoutS == 0 {
		l.NoSpeechTimeoutS = d.NoSpeechTimeoutS
	}
}
