// Package fakedevice is a phone without a phone: it behaves like the agentcall
// iOS app (api/media-protocol.md, api/push-payload.md) so the server can be
// tested end to end. It subscribes to the server's fake push stream
// (apns.driver = fake), and for every call push it connects to the media
// WebSocket, rings, answers, declines or ignores the call as scripted, plays
// (collects) the downlink audio, and streams scripted microphone audio when
// the server listens.
//
// Typical test use:
//
//	d := fakedevice.New(fakedevice.Options{Server: url, DeviceID: id, DeviceSecret: secret,
//		Script: fakedevice.Always(fakedevice.Attempt{Action: fakedevice.Answer, Mic: [][]byte{pcm16k}})})
//	go d.Run(ctx)
//	<-d.Ready()
//	… start a call through the API …
//	log, err := d.WaitCall(ctx, callID, true)
package fakedevice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/client"
	"github.com/SamWang8891/agent-call/server/internal/push"
)

// Action is what the user does with an incoming call.
type Action int

const (
	// Answer picks up after Attempt.AnswerAfter.
	Answer Action = iota
	// Decline rejects the call after Attempt.AnswerAfter.
	Decline
	// Ignore lets it ring: the app's ring timer sends ended{ring_timeout}
	// after the payload's ring_timeout_s.
	Ignore
	// Offline receives the push but never connects (an undelivered push).
	Offline
)

func (a Action) String() string {
	switch a {
	case Answer:
		return "answer"
	case Decline:
		return "decline"
	case Ignore:
		return "ignore"
	case Offline:
		return "offline"
	}
	return fmt.Sprintf("Action(%d)", int(a))
}

// Attempt scripts the device for one call attempt (one push).
type Attempt struct {
	Action Action
	// AnswerAfter is how long the phone rings before Answer or Decline.
	AnswerAfter time.Duration
	// Mic holds one 16 kHz s16le mono clip per listen window, in order. A
	// missing clip means silence.
	Mic [][]byte
	// DTMFOnListen[n] is pressed at the n-th listen instead of speaking
	// ("" = speak Mic[n]). Silence is still streamed afterwards.
	DTMFOnListen []string
	// DTMFDuringPlay is pressed as soon as the first clip starts playing,
	// e.g. "#" to skip it.
	DTMFDuringPlay string
	// HangupAfter makes the user hang up this long after answering (0 = never).
	HangupAfter time.Duration
	// DropWSAfter closes the socket abruptly this long after answering, then
	// reconnects with hello{state:"active"} like the app (0 = never).
	DropWSAfter time.Duration
}

// Always returns a script that uses a for every attempt.
func Always(a Attempt) func(attempt int) Attempt {
	return func(int) Attempt { return a }
}

// Sequence returns a script that uses as[0] for attempt 1, as[1] for attempt
// 2 and so on; the last entry repeats.
func Sequence(as ...Attempt) func(attempt int) Attempt {
	return func(n int) Attempt {
		if len(as) == 0 {
			return Attempt{}
		}
		return as[min(max(n, 1), len(as))-1]
	}
}

// Options configure a Device.
type Options struct {
	Server, DeviceID, DeviceSecret string
	// Script picks the behavior per attempt number (nil = answer at once).
	Script func(attempt int) Attempt
	// Logger receives progress lines (nil = discard).
	Logger *slog.Logger
	// AppVersion is sent in hello (default "fake-1.0").
	AppVersion string
	// Realtime paces microphone frames at 20 ms like a phone. When false the
	// scripted clip and silence covering the window's max_seconds go out as
	// fast as possible, then silence follows at real-time pace.
	Realtime bool
	// OnCallEnd, when set, is called with the final log of every handled push
	// once its media socket is closed. It runs on the call's goroutine.
	OnCallEnd func(CallLog)
	// TimeUnit is the length of one second on the app's own clocks: the ring
	// timer (ring_timeout_s), the reconnect back-off (1, 2, 4 s), the
	// heartbeat (10 s) and the dead-socket limit (30 s). 0 = time.Second.
	// Tests that run the server with a scaled call.Timing.Unit pass the same
	// value. Audio timing (20 ms frames, the 150 ms beep, playback) is always
	// real time.
	TimeUnit time.Duration
}

// How the device saw a call attempt end (CallLog.EndedBy).
const (
	EndRemote      = "remote"       // the server sent hangup or ring_cancel (see EndReason)
	EndDeclined    = "declined"     // the user declined
	EndRingTimeout = "ring_timeout" // nobody answered before ring_timeout_s
	EndUserHangup  = "user_hangup"  // the user hung up (Attempt.HangupAfter)
	EndCancelled   = "cancel_push"  // a cancel push ended the call
	EndOffline     = "offline"      // Action Offline: never connected
	EndRejected    = "rejected"     // the media socket upgrade was refused (401/404/409)
	EndLost        = "lost"         // the socket broke and reconnecting failed
	EndStopped     = "stopped"      // Run's context ended
	EndBadPush     = "bad_push"     // the push could not be handled
)

// Msg is one control message, in either direction (the flat union of every
// type in api/media-protocol.md).
type Msg struct {
	Type       string `json:"type"`
	CallID     string `json:"call_id,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
	State      string `json:"state,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Seq        int    `json:"seq,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Cue        string `json:"cue,omitempty"`
	MaxSeconds int    `json:"max_seconds,omitempty"`
	Name       string `json:"name,omitempty"`
	Loop       bool   `json:"loop,omitempty"`
	Digits     string `json:"digits,omitempty"`
	On         *bool  `json:"on,omitempty"`
	Level      string `json:"level,omitempty"`
	Text       string `json:"msg,omitempty"`
	// At is when the message was received or sent (not on the wire).
	At time.Time `json:"-"`
}

// CallLog is what the device saw for one push (one attempt of a call).
type CallLog struct {
	CallID   string
	Attempt  int
	Payload  push.Payload
	Action   Action
	PushedAt time.Time
	// Connects counts successful media socket connections (1 + reconnects).
	Connects   int
	Reconnects int
	AnsweredAt time.Time // zero when not answered
	// Received and Sent hold the control messages in order, without
	// ping/pong.
	Received []Msg
	Sent     []Msg
	// AudioBySeq is the downlink audio (24 kHz s16le mono) per play seq;
	// PlaySeqs lists the seqs in the order play_start arrived. Audio()
	// concatenates them.
	AudioBySeq map[int][]byte
	PlaySeqs   []int
	// MicFrames counts the 640-byte uplink frames sent.
	MicFrames int
	// EndReason is the reason of the server's hangup or ring_cancel.
	EndReason string
	// EndedBy says how the attempt ended (End* constants).
	EndedBy   string
	Cancelled bool // a cancel push arrived for this call
	// Errors lists protocol violations and connection problems seen.
	Errors  []string
	Ended   bool // the media socket is closed for good
	EndedAt time.Time
}

// Audio returns the downlink audio (24 kHz s16le mono) of every clip in
// play order.
func (l CallLog) Audio() []byte {
	var out []byte
	for _, seq := range l.PlaySeqs {
		out = append(out, l.AudioBySeq[seq]...)
	}
	return out
}

// Messages returns the control messages of both directions in time order.
func (l CallLog) Messages() []Msg {
	all := append(slices.Clone(l.Received), l.Sent...)
	slices.SortStableFunc(all, func(a, b Msg) int { return a.At.Compare(b.At) })
	return all
}

// Types lists the types of Messages(), e.g. for test failure output.
func (l CallLog) Types() []string { return types(l.Messages()) }

// Count counts the control messages of one type in both directions (the
// types of the two directions never overlap).
func (l CallLog) Count(typ string) int {
	n := 0
	for _, m := range l.Received {
		if m.Type == typ {
			n++
		}
	}
	for _, m := range l.Sent {
		if m.Type == typ {
			n++
		}
	}
	return n
}

// Saw reports whether a message of type typ went either way whose name
// (earcon), reason or digits equals name; "" matches any such message.
// Example: l.Saw("earcon", "processing_loop").
func (l CallLog) Saw(typ, name string) bool {
	for _, ms := range [][]Msg{l.Received, l.Sent} {
		for _, m := range ms {
			if m.Type == typ && (name == "" || m.Name == name || m.Reason == name || m.Digits == name) {
				return true
			}
		}
	}
	return false
}

// ReceivedTypes lists the types of Received.
func (l CallLog) ReceivedTypes() []string { return types(l.Received) }

// SentTypes lists the types of Sent.
func (l CallLog) SentTypes() []string { return types(l.Sent) }

// ReceivedOf returns the received messages of one type.
func (l CallLog) ReceivedOf(typ string) []Msg {
	var out []Msg
	for _, m := range l.Received {
		if m.Type == typ {
			out = append(out, m)
		}
	}
	return out
}

func types(ms []Msg) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Type
	}
	return out
}

func (l *CallLog) clone() CallLog {
	c := *l
	c.Received = slices.Clone(l.Received)
	c.Sent = slices.Clone(l.Sent)
	c.PlaySeqs = slices.Clone(l.PlaySeqs)
	c.Errors = slices.Clone(l.Errors)
	c.AudioBySeq = make(map[int][]byte, len(l.AudioBySeq))
	for k, v := range l.AudioBySeq {
		c.AudioBySeq[k] = bytes.Clone(v)
	}
	return c
}

// Device is one fake phone. Its methods are safe for concurrent use.
type Device struct {
	opts    Options
	log     *slog.Logger
	cl      *client.Client
	running atomic.Bool

	ready     chan struct{}
	readyOnce sync.Once

	mu       sync.Mutex
	logs     []*CallLog
	sessions map[string]*session // live session per call id
	changed  chan struct{}       // closed and replaced on every log change
}

// New returns a device; call Run to start it.
func New(opts Options) *Device {
	if opts.AppVersion == "" {
		opts.AppVersion = "fake-1.0"
	}
	if opts.TimeUnit <= 0 {
		opts.TimeUnit = time.Second
	}
	lg := opts.Logger
	if lg == nil {
		lg = slog.New(slog.DiscardHandler)
	}
	return &Device{
		opts:     opts,
		log:      lg.With("device_id", opts.DeviceID),
		cl:       client.NewDevice(opts.Server, opts.DeviceID, opts.DeviceSecret),
		ready:    make(chan struct{}),
		sessions: map[string]*session{},
		changed:  make(chan struct{}),
	}
}

// Ready is closed once the device is subscribed to the fake push stream.
func (d *Device) Ready() <-chan struct{} { return d.ready }

// Run subscribes to the fake push stream and handles every push until ctx
// ends; then it closes every call and returns nil once all its goroutines are
// done. It resubscribes when the stream breaks and returns an error only when
// the server refuses the subscription (bad device id or secret, or the server
// does not run the fake push driver).
func (d *Device) Run(ctx context.Context) error {
	if !d.running.CompareAndSwap(false, true) {
		return errors.New("fakedevice: Run called twice")
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	delay := time.Second
	for {
		pushes, errc := d.cl.FakePush(ctx, "")
		select {
		case err := <-errc:
			if ctx.Err() != nil {
				return nil
			}
			var ae *client.APIError
			if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != 408 && ae.Status != 429 {
				return fmt.Errorf("fakedevice: fake push subscription refused: %w", err)
			}
			d.log.Warn("fake push subscription failed; retrying", "err", err, "in", delay)
			if !sleep(ctx, delay) {
				return nil
			}
			delay = min(2*delay, 10*time.Second)
			continue
		default:
		}
		d.readyOnce.Do(func() { close(d.ready) })
		d.log.Info("waiting for pushes")
		delay = time.Second
		for p := range pushes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				d.handlePush(ctx, p)
			}()
		}
		err := <-errc
		if ctx.Err() != nil {
			return nil
		}
		d.log.Warn("fake push stream ended; resubscribing", "err", err)
		if !sleep(ctx, delay) {
			return nil
		}
	}
}

// Calls returns a copy of every call log, one per handled push, in arrival
// order.
func (d *Device) Calls() []CallLog {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]CallLog, len(d.logs))
	for i, l := range d.logs {
		out[i] = l.clone()
	}
	return out
}

// WaitCall blocks until a log for callID exists and returns the latest
// attempt's log. With ended it also waits until that attempt's media socket
// is closed for good. With retries, an earlier attempt may be returned before
// the next push arrives: use WaitAttempt to wait for a given attempt.
func (d *Device) WaitCall(ctx context.Context, callID string, ended bool) (CallLog, error) {
	return d.waitFor(ctx, func() *CallLog {
		var latest *CallLog
		for _, l := range d.logs {
			if l.CallID == callID {
				latest = l
			}
		}
		if latest == nil || ended && !latest.Ended {
			return nil
		}
		return latest
	})
}

// WaitAttempt is WaitCall for one attempt number.
func (d *Device) WaitAttempt(ctx context.Context, callID string, attempt int, ended bool) (CallLog, error) {
	return d.waitFor(ctx, func() *CallLog {
		for _, l := range d.logs {
			if l.CallID == callID && l.Attempt == attempt && (!ended || l.Ended) {
				return l
			}
		}
		return nil
	})
}

func (d *Device) waitFor(ctx context.Context, match func() *CallLog) (CallLog, error) {
	for {
		d.mu.Lock()
		if l := match(); l != nil {
			c := l.clone()
			d.mu.Unlock()
			return c, nil
		}
		ch := d.changed
		d.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return CallLog{}, ctx.Err()
		}
	}
}

// notifyLocked wakes every waiter. d.mu must be held.
func (d *Device) notifyLocked() {
	close(d.changed)
	d.changed = make(chan struct{})
}

func (d *Device) handlePush(ctx context.Context, p push.Payload) {
	lg := d.log.With("call_id", p.CallID, "attempt", p.Attempt)
	switch p.Type {
	case "call":
		a := Attempt{Action: Answer}
		if d.opts.Script != nil {
			a = d.opts.Script(p.Attempt)
		}
		lg.Info("incoming call", "action", a.Action, "mode", p.Mode, "caller", p.CallerName)
		s := d.newSession(ctx, p, a, lg)
		s.run()
	case "cancel":
		lg.Info("cancel push")
		d.cancelPush(p)
	default:
		lg.Warn("push of unknown type", "type", p.Type)
		d.mu.Lock()
		now := time.Now()
		l := &CallLog{CallID: p.CallID, Attempt: p.Attempt, Payload: p, PushedAt: now, AudioBySeq: map[int][]byte{},
			EndedBy: EndBadPush, Errors: []string{fmt.Sprintf("push of unknown type %q", p.Type)}, Ended: true, EndedAt: now}
		d.logs = append(d.logs, l)
		snap := l.clone()
		d.notifyLocked()
		d.mu.Unlock()
		d.callEnded(snap)
	}
}

// cancelPush ends the live session of the call, or records a cancel for a
// call that is not ringing (the app reports and ends such a call at once).
func (d *Device) cancelPush(p push.Payload) {
	d.mu.Lock()
	s := d.sessions[p.CallID]
	var latest *CallLog
	for _, l := range d.logs {
		if l.CallID == p.CallID {
			latest = l
		}
	}
	var snap *CallLog
	if latest != nil {
		latest.Cancelled = true
	} else {
		now := time.Now()
		l := &CallLog{CallID: p.CallID, Attempt: p.Attempt, Payload: p, PushedAt: now, AudioBySeq: map[int][]byte{},
			Cancelled: true, EndedBy: EndCancelled, Ended: true, EndedAt: now}
		d.logs = append(d.logs, l)
		c := l.clone()
		snap = &c
	}
	d.notifyLocked()
	d.mu.Unlock()
	if s != nil {
		s.cancel(errCancelPush)
	}
	if snap != nil {
		d.callEnded(*snap)
	}
}

func (d *Device) callEnded(l CallLog) {
	if d.opts.OnCallEnd != nil {
		d.opts.OnCallEnd(l)
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// Callback presses the app's 「回撥未接來電」: it asks the server for a
// callback session and runs it like an answered call (hello with state
// "active", then answered after a.AnswerAfter). It returns the session's call
// id; use WaitCall to wait for its end. ctx bounds the session.
func (d *Device) Callback(ctx context.Context, a Attempt) (string, error) {
	cl := client.NewDevice(d.opts.Server, d.opts.DeviceID, d.opts.DeviceSecret)
	r, err := cl.Callback(ctx, "")
	if err != nil {
		return "", err
	}
	d.phoneSession(ctx, a, r.CallID, r.WSURL, r.CallToken, "callback")
	return r.CallID, nil
}

// Dial presses 「打給 <agent>」: like Callback, for a conversation with an agent.
func (d *Device) Dial(ctx context.Context, agent string, a Attempt) (string, error) {
	cl := client.NewDevice(d.opts.Server, d.opts.DeviceID, d.opts.DeviceSecret)
	r, err := cl.Dial(ctx, "", agent)
	if err != nil {
		return "", err
	}
	d.phoneSession(ctx, a, r.CallID, r.WSURL, r.CallToken, "inbound")
	return r.CallID, nil
}

func (d *Device) phoneSession(ctx context.Context, a Attempt, callID, wsURL, token, mode string) {
	a.Action = Answer
	p := push.Payload{
		V: 1, Type: "call", CallID: callID, Attempt: 1, CallerName: mode, Mode: mode,
		RingTimeoutS: 3600, WSURL: wsURL, CallToken: token,
	}
	s := d.newSession(ctx, p, a, d.log.With("call_id", callID, "mode", mode))
	s.state = stateActive
	go s.run()
}
