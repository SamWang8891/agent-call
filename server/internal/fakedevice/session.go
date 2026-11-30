package fakedevice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/SamWang8891/agent-call/server/internal/audio"
	"github.com/SamWang8891/agent-call/server/internal/push"
)

const (
	micFrameBytes        = 640 // 20 ms at 16 kHz s16le
	micFrameDur          = 20 * time.Millisecond
	maxPlayFrameBytes    = 4800 // 100 ms at 24 kHz s16le
	beepDelay            = 150 * time.Millisecond
	defaultListenSeconds = 30
	dialTimeout          = 10 * time.Second

	stateRinging = "ringing"
	stateActive  = "active"
)

// Clocks of the app in seconds (api/media-protocol.md), scaled by
// Options.TimeUnit.
const (
	defaultRingTimeoutS = 45
	pingEveryS          = 10
	deadAfterS          = 30
)

var reconnectBackoffS = []int{1, 2, 4}

var (
	errCancelPush = errors.New("cancel push")
	errDropped    = errors.New("socket dropped on purpose (DropWSAfter)")
	errDead       = errors.New("no frame received for too long")
)

// rejectedError is an upgrade the server refused; the app does not retry it.
type rejectedError struct {
	status int
	body   string
}

func (e *rejectedError) Error() string {
	return fmt.Sprintf("media socket refused: HTTP %d %s", e.status, e.body)
}

type frame struct {
	gen  int
	typ  websocket.MessageType
	data []byte
	err  error
}

type micStream struct {
	seq  int
	stop chan struct{}
}

// session is one call attempt: one push, one CallKit call, one media socket
// (reconnected as needed). Fields below the mutex-free line are owned by the
// run loop.
type session struct {
	d      *Device
	lg     *CallLog // guarded by d.mu
	p      push.Payload
	a      Attempt
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelCauseFunc
	wg     sync.WaitGroup
	pushed time.Time
	url    string
	frames chan frame
	doneCh chan int

	conn      *websocket.Conn
	gen       int
	state     string
	lastRecv  time.Time
	listens   int
	plays     int
	curPlay   int
	clipStart map[int]time.Time
	clipBytes map[int]int
	playhead  time.Time
	pending   map[int]*time.Timer
	dtmfSent  bool
	mic       *micStream
}

func (d *Device) newSession(ctx context.Context, p push.Payload, a Attempt, lg *slog.Logger) *session {
	sctx, cancel := context.WithCancelCause(ctx)
	now := time.Now()
	s := &session{
		d: d, p: p, a: a, log: lg, ctx: sctx, cancel: cancel, pushed: now,
		frames:    make(chan frame, 64),
		doneCh:    make(chan int, 16),
		state:     stateRinging,
		clipStart: map[int]time.Time{},
		clipBytes: map[int]int{},
		pending:   map[int]*time.Timer{},
	}
	s.lg = &CallLog{CallID: p.CallID, Attempt: p.Attempt, Payload: p, Action: a.Action, PushedAt: now, AudioBySeq: map[int][]byte{}}
	d.mu.Lock()
	d.logs = append(d.logs, s.lg)
	d.sessions[p.CallID] = s
	d.notifyLocked()
	d.mu.Unlock()
	return s
}

// update changes the log under the device lock and wakes waiters.
func (s *session) update(fn func(l *CallLog)) {
	s.d.mu.Lock()
	fn(s.lg)
	s.d.notifyLocked()
	s.d.mu.Unlock()
}

func (s *session) errorf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.log.Warn(msg)
	s.update(func(l *CallLog) { l.Errors = append(l.Errors, msg) })
}

func (s *session) setEnd(how string) {
	s.update(func(l *CallLog) {
		if l.EndedBy == "" {
			l.EndedBy = how
		}
	})
}

func (s *session) run() {
	defer s.finish()
	if s.a.Action == Offline {
		s.log.Info("offline: ignoring the push")
		s.setEnd(EndOffline)
		return
	}
	u, err := s.wsURL()
	if err != nil {
		s.errorf("bad push: %v", err)
		s.setEnd(EndBadPush)
		return
	}
	s.url = u
	unit := s.d.opts.TimeUnit
	ringS := s.p.RingTimeoutS
	if ringS <= 0 {
		ringS = defaultRingTimeoutS
	}
	ringFor := time.Duration(ringS) * unit
	ring := time.NewTimer(time.Until(s.pushed.Add(ringFor)))
	var answer, hangup, drop *time.Timer
	defer func() {
		for _, t := range []*time.Timer{ring, answer, hangup, drop} {
			if t != nil {
				t.Stop()
			}
		}
	}()
	if err := s.connect(true); err != nil {
		s.fail(err)
		return
	}
	var answerC, hangupC, dropC <-chan time.Time
	if s.a.Action == Answer || s.a.Action == Decline {
		answer = time.NewTimer(s.a.AnswerAfter)
		answerC = answer.C
	}
	ringC := ring.C
	deadAfter := deadAfterS * unit
	ping := time.NewTicker(pingEveryS * unit)
	defer ping.Stop()

	for {
		select {
		case <-s.ctx.Done():
			s.stopped()
			return

		case f := <-s.frames:
			if f.gen != s.gen {
				continue
			}
			if f.err != nil {
				if !s.reconnect(f.err) {
					return
				}
				continue
			}
			s.lastRecv = time.Now()
			if s.onFrame(f) {
				return
			}

		case <-answerC:
			answerC = nil
			if s.a.Action == Decline {
				s.log.Info("declining")
				s.send(Msg{Type: "declined"})
				s.closeConn()
				s.setEnd(EndDeclined)
				return
			}
			s.log.Info("answering")
			s.send(Msg{Type: "answered"})
			s.state = stateActive
			ringC = nil
			s.update(func(l *CallLog) { l.AnsweredAt = time.Now() })
			if s.a.HangupAfter > 0 {
				hangup = time.NewTimer(s.a.HangupAfter)
				hangupC = hangup.C
			}
			if s.a.DropWSAfter > 0 {
				drop = time.NewTimer(s.a.DropWSAfter)
				dropC = drop.C
			}

		case <-ringC:
			ringC = nil
			s.log.Info("ring timeout")
			s.send(Msg{Type: "ended", Reason: "ring_timeout"})
			s.closeConn()
			s.setEnd(EndRingTimeout)
			return

		case <-hangupC:
			s.log.Info("user hangs up")
			s.send(Msg{Type: "ended", Reason: "user_hangup"})
			s.closeConn()
			s.setEnd(EndUserHangup)
			return

		case <-dropC:
			dropC = nil
			s.log.Info("dropping the media socket on purpose")
			if !s.reconnect(errDropped) {
				return
			}

		case seq := <-s.doneCh:
			if _, ok := s.pending[seq]; ok {
				delete(s.pending, seq)
				s.send(Msg{Type: "playback_done", Seq: seq})
			}

		case <-ping.C:
			if time.Since(s.lastRecv) > deadAfter {
				s.errorf("no frame for %s: connection is dead", deadAfter)
				if !s.reconnect(errDead) {
					return
				}
				continue
			}
			s.send(Msg{Type: "ping"})
		}
	}
}

// finish closes everything, waits for the session goroutines and marks the
// log ended.
func (s *session) finish() {
	if s.conn != nil {
		_ = s.conn.CloseNow()
		s.conn = nil
	}
	s.stopMic()
	s.cancelPlayback()
	s.cancel(nil)
	s.wg.Wait()

	d := s.d
	d.mu.Lock()
	l := s.lg
	if l.EndedBy == "" {
		l.EndedBy = EndStopped
	}
	l.Ended = true
	l.EndedAt = time.Now()
	if d.sessions[l.CallID] == s {
		delete(d.sessions, l.CallID)
	}
	snap := l.clone()
	d.notifyLocked()
	d.mu.Unlock()
	s.log.Info("call over", "ended_by", snap.EndedBy, "end_reason", snap.EndReason, "errors", len(snap.Errors))
	d.callEnded(snap)
}

// stopped handles the end of the session context (cancel push or Run ended).
func (s *session) stopped() {
	if errors.Is(context.Cause(s.ctx), errCancelPush) {
		s.setEnd(EndCancelled)
		return
	}
	s.setEnd(EndStopped)
}

func (s *session) fail(err error) {
	if s.ctx.Err() != nil {
		s.stopped()
		return
	}
	var rej *rejectedError
	if errors.As(err, &rej) {
		s.errorf("%v", rej)
		s.setEnd(EndRejected)
		return
	}
	s.errorf("media socket lost: %v", err)
	s.setEnd(EndLost)
}

func (s *session) wsURL() (string, error) {
	if s.p.WSURL == "" {
		return "", errors.New("push has no ws_url")
	}
	u, err := url.Parse(s.p.WSURL)
	if err != nil {
		return "", fmt.Errorf("bad ws_url: %w", err)
	}
	q := u.Query()
	q.Set("token", s.p.CallToken)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// connect dials the media socket and sends hello with the current state. The
// first connect tries at once and then like a reconnect: up to 3 more times
// after 1 s, 2 s and 4 s.
func (s *session) connect(first bool) error {
	var delays []time.Duration
	if first {
		delays = append(delays, 0)
	}
	for _, n := range reconnectBackoffS {
		delays = append(delays, time.Duration(n)*s.d.opts.TimeUnit)
	}
	var last error
	for _, delay := range delays {
		if delay > 0 && !sleep(s.ctx, delay) {
			return context.Cause(s.ctx)
		}
		dctx, cancel := context.WithTimeout(s.ctx, dialTimeout)
		conn, resp, err := websocket.Dial(dctx, s.url, nil)
		cancel()
		if err != nil {
			if s.ctx.Err() != nil {
				return context.Cause(s.ctx)
			}
			if resp != nil && resp.StatusCode >= 400 && resp.StatusCode < 500 {
				var body []byte
				if resp.Body != nil {
					body, _ = io.ReadAll(resp.Body)
				}
				return &rejectedError{status: resp.StatusCode, body: strings.TrimSpace(string(body))}
			}
			last = err
			s.log.Warn("media connect failed", "err", err)
			continue
		}
		conn.SetReadLimit(1 << 20)
		s.install(conn)
		s.update(func(l *CallLog) { l.Connects++ })
		hello := Msg{Type: "hello", CallID: s.p.CallID, Attempt: s.p.Attempt, AppVersion: s.d.opts.AppVersion, State: s.state}
		if err := s.send(hello); err != nil {
			last = err
			s.dropConn()
			continue
		}
		s.log.Info("media socket connected", "state", s.state)
		return nil
	}
	return last
}

// install makes conn the current socket and starts its reader.
func (s *session) install(conn *websocket.Conn) {
	s.gen++
	s.conn = conn
	s.lastRecv = time.Now()
	gen := s.gen
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			typ, data, err := conn.Read(s.ctx)
			select {
			case s.frames <- frame{gen: gen, typ: typ, data: data, err: err}:
			case <-s.ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
}

// reconnect replaces a broken or dropped socket like the app does.
func (s *session) reconnect(cause error) bool {
	if s.ctx.Err() != nil {
		s.stopped()
		return false
	}
	s.log.Info("reconnecting", "cause", cause)
	s.dropConn()
	s.update(func(l *CallLog) { l.Reconnects++ })
	if err := s.connect(false); err != nil {
		s.fail(err)
		return false
	}
	return true
}

// dropConn closes the socket without a handshake and forgets what was in
// flight on it.
func (s *session) dropConn() {
	s.stopMic()
	s.cancelPlayback()
	s.curPlay = 0
	if s.conn != nil {
		_ = s.conn.CloseNow()
		s.conn = nil
	}
}

// closeConn closes the socket with a normal close handshake.
func (s *session) closeConn() {
	s.stopMic()
	s.cancelPlayback()
	if s.conn != nil {
		_ = s.conn.Close(websocket.StatusNormalClosure, "")
		s.conn = nil
	}
}

func (s *session) send(m Msg) error { return s.sendOn(s.conn, m) }

func (s *session) sendOn(conn *websocket.Conn, m Msg) error {
	if conn == nil {
		s.errorf("cannot send %s: not connected", m.Type)
		return errors.New("not connected")
	}
	m.At = time.Now()
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := conn.Write(s.ctx, websocket.MessageText, b); err != nil {
		if s.ctx.Err() == nil {
			s.errorf("send %s: %v", m.Type, err)
		}
		return err
	}
	if m.Type != "ping" && m.Type != "pong" {
		s.update(func(l *CallLog) { l.Sent = append(l.Sent, m) })
	}
	return nil
}

// onFrame handles one frame; it returns true when the call is over.
func (s *session) onFrame(f frame) bool {
	if f.typ == websocket.MessageBinary {
		s.onAudio(f.data)
		return false
	}
	var m Msg
	if err := json.Unmarshal(f.data, &m); err != nil || m.Type == "" {
		s.errorf("bad control message %q", truncate(f.data))
		return false
	}
	m.At = time.Now()
	if m.Type != "ping" && m.Type != "pong" {
		s.update(func(l *CallLog) { l.Received = append(l.Received, m) })
	}
	switch m.Type {
	case "ping":
		s.send(Msg{Type: "pong"})
	case "play_start":
		s.onPlayStart(m)
	case "play_end":
		s.onPlayEnd(m)
	case "listen":
		s.onListen(m)
	case "stop_listening":
		if s.mic == nil {
			s.errorf("stop_listening seq %d while not listening", m.Seq)
			return false
		}
		if s.mic.seq != m.Seq {
			s.errorf("stop_listening seq %d, but listening for seq %d", m.Seq, s.mic.seq)
		}
		s.stopMic()
	case "hangup", "ring_cancel":
		s.log.Info("remote end", "type", m.Type, "reason", m.Reason)
		s.update(func(l *CallLog) { l.EndReason = m.Reason })
		s.closeConn()
		s.setEnd(EndRemote)
		return true
	}
	// earcon, earcon_stop, pong and unknown types need no action.
	return false
}

func (s *session) onAudio(b []byte) {
	if s.curPlay == 0 {
		s.errorf("%d-byte audio frame outside play_start/play_end", len(b))
		return
	}
	if len(b) == 0 || len(b) > maxPlayFrameBytes || len(b)%2 != 0 {
		s.errorf("audio frame of %d bytes (want an even count up to %d)", len(b), maxPlayFrameBytes)
	}
	if s.mic != nil {
		s.errorf("audio frame while listening (half duplex)")
	}
	seq := s.curPlay
	s.clipBytes[seq] += len(b)
	s.update(func(l *CallLog) { l.AudioBySeq[seq] = append(l.AudioBySeq[seq], b...) })
	if s.a.DTMFDuringPlay != "" && !s.dtmfSent && s.plays == 1 {
		s.dtmfSent = true
		s.send(Msg{Type: "dtmf", Digits: s.a.DTMFDuringPlay})
	}
}

func (s *session) onPlayStart(m Msg) {
	if s.curPlay != 0 {
		s.errorf("play_start seq %d before play_end of seq %d", m.Seq, s.curPlay)
	}
	if m.SampleRate != audio.PlayRate {
		s.errorf("play_start sample_rate %d, want %d", m.SampleRate, audio.PlayRate)
	}
	if s.mic != nil {
		s.errorf("play_start seq %d while listening for seq %d (half duplex)", m.Seq, s.mic.seq)
	}
	s.plays++
	s.curPlay = m.Seq
	// Queued audio plays after what is already queued.
	start := time.Now()
	if s.playhead.After(start) {
		start = s.playhead
	}
	s.clipStart[m.Seq] = start
	s.update(func(l *CallLog) {
		if _, ok := l.AudioBySeq[m.Seq]; !ok {
			l.AudioBySeq[m.Seq] = []byte{}
			l.PlaySeqs = append(l.PlaySeqs, m.Seq)
		}
	})
}

// onPlayEnd schedules playback_done for when the clip has really played.
func (s *session) onPlayEnd(m Msg) {
	if m.Seq != s.curPlay {
		s.errorf("play_end seq %d, but the playing clip is seq %d", m.Seq, s.curPlay)
	}
	s.curPlay = 0
	start, ok := s.clipStart[m.Seq]
	if !ok {
		return
	}
	dur := time.Duration(int64(s.clipBytes[m.Seq]/2) * int64(time.Second) / audio.PlayRate)
	finish := start.Add(dur)
	s.playhead = finish
	seq := m.Seq
	if old := s.pending[seq]; old != nil && old.Stop() {
		s.wg.Done()
	}
	s.wg.Add(1)
	s.pending[seq] = time.AfterFunc(time.Until(finish), func() {
		defer s.wg.Done()
		select {
		case s.doneCh <- seq:
		case <-s.ctx.Done():
		}
	})
}

// cancelPlayback flushes queued audio: no playback_done for unfinished clips.
func (s *session) cancelPlayback() {
	for seq, t := range s.pending {
		if t.Stop() {
			s.wg.Done()
		}
		delete(s.pending, seq)
	}
	s.playhead = time.Time{}
}

func (s *session) onListen(m Msg) {
	// The app stops and flushes playback and looping earcons.
	s.cancelPlayback()
	s.curPlay = 0
	s.stopMic()
	n := s.listens
	s.listens++
	var clip []byte
	if n < len(s.a.Mic) {
		clip = s.a.Mic[n]
	}
	var digits string
	if n < len(s.a.DTMFOnListen) {
		digits = s.a.DTMFOnListen[n]
	}
	st := &micStream{seq: m.Seq, stop: make(chan struct{})}
	s.mic = st
	conn := s.conn
	if conn == nil {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.streamMic(conn, st, m.Cue, m.MaxSeconds, clip, digits)
	}()
}

func (s *session) stopMic() {
	if s.mic != nil {
		close(s.mic.stop)
		s.mic = nil
	}
}

// streamMic sends one listen window: the beep wait, then DTMF or the clip,
// then silence until stop_listening.
func (s *session) streamMic(conn *websocket.Conn, st *micStream, cue string, maxSeconds int, clip []byte, digits string) {
	// wait sleeps d (0 = only check) and reports whether streaming goes on.
	wait := func(d time.Duration) bool {
		if d <= 0 {
			select {
			case <-st.stop:
				return false
			case <-s.ctx.Done():
				return false
			default:
				return true
			}
		}
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return true
		case <-st.stop:
			return false
		case <-s.ctx.Done():
			return false
		}
	}
	if cue == "beep" && !wait(beepDelay) {
		return
	}
	if digits != "" {
		if !wait(0) || s.sendOn(conn, Msg{Type: "dtmf", Digits: digits}) != nil {
			return
		}
		clip = nil
	}
	frames := splitFrames(clip)
	if maxSeconds <= 0 {
		maxSeconds = defaultListenSeconds
	}
	flood := 0
	if !s.d.opts.Realtime {
		flood = maxSeconds * int(time.Second/micFrameDur)
	}
	silence := make([]byte, micFrameBytes)
	var anchor time.Time
	for i := 0; ; i++ {
		fr := silence
		if i < len(frames) {
			fr = frames[i]
		}
		if i < flood {
			if !wait(0) {
				return
			}
		} else {
			if anchor.IsZero() {
				anchor = time.Now()
			}
			if !wait(time.Until(anchor.Add(time.Duration(i-flood) * micFrameDur))) {
				return
			}
		}
		// The session context, never the window's: cancelling a context
		// passed to Write closes the whole socket.
		if err := conn.Write(s.ctx, websocket.MessageBinary, fr); err != nil {
			return
		}
		s.d.mu.Lock()
		s.lg.MicFrames++
		s.d.mu.Unlock()
	}
}

// splitFrames cuts 16 kHz PCM into 640-byte frames, zero-padding the last.
func splitFrames(pcm []byte) [][]byte {
	pcm = pcm[:len(pcm)&^1]
	var out [][]byte
	for len(pcm) > 0 {
		f := make([]byte, micFrameBytes)
		n := copy(f, pcm)
		pcm = pcm[n:]
		out = append(out, f)
	}
	return out
}

func truncate(b []byte) string {
	if len(b) > 200 {
		return string(b[:200]) + "…"
	}
	return string(b)
}
