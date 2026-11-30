package call

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/auth"
	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/ids"
	"github.com/SamWang8891/agent-call/server/internal/media"
	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/push"
	"github.com/SamWang8891/agent-call/server/internal/store"
)

type cmdKind int

const (
	cmdTurn cmdKind = iota
	cmdHangup
)

type cmdReply struct {
	turn int
	err  error
}

type command struct {
	kind  cmdKind
	turn  model.Turn
	say   *model.Say
	reply chan cmdReply
}

// Abort reasons inside a turn.
var (
	errUserHangup   = errors.New("user hung up")
	errCallerHangup = errors.New("caller hung up")
	errDisconnected = errors.New("phone disconnected")
	errReconnected  = errors.New("phone reconnected")
	errShutdown     = errors.New("server shutting down")
)

// callRun is one call. Only its own goroutine touches its fields after start.
type callRun struct {
	e    *Engine
	id   string
	dev  *store.Device
	key  string
	req  model.CallRequest
	rec  *store.Call
	sess *media.Session
	cmds chan *command
	done chan struct{}
	log  *slog.Logger
	ctx  context.Context

	firstPCM []byte        // turn 1's say, rendered before ringing
	callback []*store.Call // missed calls to play (callback sessions only)
	agent    *config.Agent // the agent the user called (inbound sessions only)
	token    string        // call_token handed to the phone (phone-started sessions)

	attempt        int
	seq            int
	activeConn     uint64
	answered       bool
	ended          bool
	looping        bool // processing earcon is looping on the phone
	pendingDTMF    string
	callerHangup   *command
	alarmAt        int64
	speechEndAt    time.Time // for the turn-gap metric
	lastTurn       int
	curTurnID      string
	lastPushFailed bool
	pushAt         time.Time
	helloAt        time.Time
}

func newRun(e *Engine, id string, dev *store.Device, key string, req model.CallRequest) *callRun {
	return &callRun{
		e: e, id: id, dev: dev, key: key, req: req,
		cmds: make(chan *command, 8),
		done: make(chan struct{}),
		log:  e.log.With("call_id", id),
		ctx:  e.ctx,
	}
}

func (c *callRun) run(delay time.Duration) {
	defer close(c.done)
	defer func() {
		if p := recover(); p != nil {
			c.log.Error("call goroutine panic", "panic", p)
			c.finish(model.EndError)
		}
	}()
	switch c.req.Mode {
	case model.ModeCallback:
		c.runCallback()
		return
	case model.ModeInbound:
		c.runInbound()
		return
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-c.ctx.Done():
			c.finish(model.EndError)
			return
		}
	}
	if c.req.Priority == model.PriorityUrgent && c.e.cfg.Escalation.AlarmKit {
		c.alarmAt = time.Now().Add(c.ladderDuration()).Unix()
	}
	reason, answered := c.ring()
	if !answered {
		c.finish(reason)
		return
	}
	c.active()
}

// ---- small helpers ----

func (c *callRun) setStatus(s string) {
	c.rec.Status = s
	if err := c.e.d.Store.UpdateCallState(context.WithoutCancel(c.ctx), c.rec); err != nil {
		c.log.Error("update call", "err", err)
	}
}

func (c *callRun) emit(name string, fields map[string]any) {
	c.e.d.Bus.Publish(c.ctx, model.Event{Event: name, CallID: c.id, Attempt: c.attempt, Metadata: c.req.Metadata, Fields: fields})
}

func (c *callRun) send(m media.Msg) {
	switch m.Type {
	case media.TypePlayStart, media.TypeListen, media.TypeHangup, media.TypeEarconStop, media.TypeRingCancel:
		c.looping = false
	case media.TypeEarcon:
		if m.Loop {
			c.looping = true
		}
	}
	if err := c.sess.Send(context.WithoutCancel(c.ctx), m); err != nil {
		c.log.Debug("media send failed", "type", m.Type, "err", err)
	}
}

func (c *callRun) secs(n int) time.Duration { return c.e.t.secs(n) }

func (c *callRun) ringTimeout() time.Duration { return c.secs(*c.req.Ring.TimeoutS) }

// ladderDuration is how long all ring attempts take (for alarm_at).
func (c *callRun) ladderDuration() time.Duration {
	n := *c.req.Ring.Retries + 1
	per := c.secs(*c.req.Ring.TimeoutS + c.e.t.RingGraceS)
	return time.Duration(n)*per + time.Duration(n-1)*c.secs(*c.req.Ring.RetryGapS)
}

// ---- ringing ----

// blockedRetryGapS is the retry gap after the phone reports that Focus blocked
// the call.
const blockedRetryGapS = 20

type ringResult int

const (
	ringAnswered ringResult = iota
	ringDeclined
	ringNoAck
	ringNoAnswer
	ringBlocked
	ringPushFailed
	ringBadToken
	ringCallerHangup
	ringShutdown
)

// ring pushes and waits, retrying per the ladder. It returns the end reason
// when the call was not answered.
func (c *callRun) ring() (string, bool) {
	retries := *c.req.Ring.Retries
	for attempt := 1; ; attempt++ {
		c.attempt = attempt
		c.rec.Attempt = attempt
		c.setStatus(model.StatusPushing)
		c.emit(model.EvPushing, nil)

		res := c.ringOnce()
		switch res {
		case ringAnswered:
			return "", true
		case ringDeclined:
			c.emit(model.EvDeclined, nil)
			if !*c.req.Ring.RetryOnDecline {
				return model.EndDeclined, false
			}
		case ringBadToken:
			return model.EndPushFailed, false
		case ringCallerHangup:
			return model.EndHangupCaller, false
		case ringShutdown:
			return model.EndError, false
		}
		if attempt > retries {
			break
		}
		gap := *c.req.Ring.RetryGapS
		if res == ringBlocked && gap > blockedRetryGapS {
			// Focus blocked the call: ring again soon so the second call lands
			// well inside iOS's 3-minute repeated-calls window (M0 result).
			gap = blockedRetryGapS
		}
		next := time.Now().Add(c.secs(gap))
		c.setStatus(model.StatusRetryWait)
		c.emit(model.EvRetrying, map[string]any{"next_attempt_at": next.UTC().Format(time.RFC3339), "reason": ringReasonName(res)})
		if r := c.waitGap(next); r != "" {
			return r, false
		}
	}
	if c.req.Priority == model.PriorityUrgent {
		c.escalate()
	}
	if c.lastPushFailed {
		return model.EndPushFailed, false
	}
	c.emit(model.EvMissed, nil)
	return model.EndMissed, false
}

func ringReasonName(r ringResult) string {
	switch r {
	case ringDeclined:
		return "declined"
	case ringNoAck:
		return "no_ack"
	case ringNoAnswer:
		return "no_answer"
	case ringBlocked:
		return "blocked"
	case ringPushFailed:
		return "push_failed"
	}
	return "other"
}

func (c *callRun) payload() push.Payload {
	exp := time.Now().Add(c.ladderDuration() + 30*time.Minute)
	ws := c.e.wsURL(c.id)
	return push.Payload{
		V: 1, Type: "call", CallID: c.id, Attempt: c.attempt, CallerName: c.req.CallerName,
		Handle: c.e.cfg.Call.Handle, HandleType: c.e.cfg.Call.HandleType, Mode: c.req.Mode, Priority: c.req.Priority,
		RingTimeoutS: *c.req.Ring.TimeoutS, AlarmAt: c.alarmAt, WSURL: ws, Preview: preview(c.req.Say),
		CallToken: auth.MakeCallToken(c.e.cfg.ServerSecret, c.id, c.dev.ID, exp),
	}
}

// previewRunes caps the message preview sent in the push.
const previewRunes = 120

// preview is the start of the spoken text, for the phone's missed-call
// notification ("" for audio messages).
func preview(say *model.Say) string {
	if say == nil {
		return ""
	}
	r := []rune(strings.TrimSpace(say.Text))
	if len(r) > previewRunes {
		return string(r[:previewRunes-1]) + "…"
	}
	return string(r)
}

func (c *callRun) target() push.Target {
	// Re-read the device: the app may have sent a fresh token since the call started.
	if d, err := c.e.d.Store.GetDevice(context.WithoutCancel(c.ctx), c.dev.ID); err == nil {
		c.dev = d
	}
	return push.Target{DeviceID: c.dev.ID, Platform: c.dev.Platform, Token: c.dev.PushToken, Env: c.dev.PushEnv}
}

func (c *callRun) ringOnce() ringResult {
	c.helloAt = time.Time{}
	c.activeConn = 0
	c.lastPushFailed = false
	c.pushAt = time.Now()
	pctx, cancel := context.WithTimeout(c.ctx, 15*time.Second)
	err := c.e.d.Pusher.Push(pctx, c.target(), c.payload())
	cancel()
	if err != nil {
		c.log.Warn("push failed", "attempt", c.attempt, "err", err)
		c.lastPushFailed = true
		if errors.Is(err, push.ErrBadToken) {
			return ringBadToken
		}
		return ringPushFailed
	}

	ack := time.NewTimer(c.secs(c.e.cfg.APNs.AckTimeoutS))
	defer ack.Stop()
	var ringDeadline <-chan time.Time
	for {
		select {
		case <-c.ctx.Done():
			return ringShutdown
		case <-ack.C:
			if c.helloAt.IsZero() {
				c.log.Info("no hello before ack timeout", "attempt", c.attempt)
				return ringNoAck
			}
		case <-ringDeadline:
			c.log.Info("ring timeout", "attempt", c.attempt)
			c.send(media.Msg{Type: media.TypeRingCancel, Reason: "timeout"})
			return ringNoAnswer
		case cmd := <-c.cmds:
			if cmd.kind == cmdHangup {
				c.cancelRinging("caller_hangup")
				cmd.reply <- cmdReply{}
				return ringCallerHangup
			}
			cmd.reply <- cmdReply{err: apiErr(409, "call_not_waiting", "the call is still ringing")}
		case in := <-c.sess.Inbound():
			if in.Closed || in.Msg == nil {
				continue // a socket may drop while ringing; the phone keeps ringing
			}
			m := in.Msg
			switch m.Type {
			case media.TypeHello:
				if m.Attempt != c.attempt {
					_ = in.Conn.SendJSON(context.WithoutCancel(c.ctx), media.Msg{Type: media.TypeRingCancel, Reason: "stale_attempt"})
					continue
				}
				c.sess.SetActive(in.Conn)
				c.activeConn = in.Conn.ID()
				if c.helloAt.IsZero() {
					c.helloAt = time.Now()
					c.e.d.Metrics.PushSecs.Observe(c.helloAt.Sub(c.pushAt).Seconds())
					c.setStatus(model.StatusRinging)
					c.emit(model.EvRinging, nil)
					t := time.NewTimer(c.ringTimeout() + c.secs(c.e.t.RingGraceS))
					defer t.Stop()
					ringDeadline = t.C
				}
				if m.State == media.StateActive {
					// The app already answered and reconnected before we saw it.
					return c.onAnswered()
				}
			case media.TypeAnswered:
				if in.Conn.ID() != c.activeConn {
					_ = in.Conn.SendJSON(context.WithoutCancel(c.ctx), media.Msg{Type: media.TypeHangup, Reason: model.EndMissed})
					continue
				}
				return c.onAnswered()
			case media.TypeDeclined:
				if in.Conn.ID() == c.activeConn {
					return ringDeclined
				}
			case media.TypeEnded:
				if in.Conn.ID() != c.activeConn {
					continue
				}
				switch m.Reason {
				case "user_hangup":
					return ringDeclined
				case "blocked":
					c.log.Info("phone blocked the call (Focus / Do Not Disturb)", "attempt", c.attempt, "detail", m.Detail)
					return ringBlocked
				}
				return ringNoAnswer
			}
		}
	}
}

func (c *callRun) onAnswered() ringResult {
	now := time.Now()
	c.answered = true
	c.rec.AnsweredAt = &now
	if !c.helloAt.IsZero() {
		c.e.d.Metrics.AnswerSec.Observe(now.Sub(c.helloAt).Seconds())
	}
	c.setStatus(model.StatusAnswered)
	c.emit(model.EvAnswered, nil)
	return ringAnswered
}

// cancelRinging stops a ringing phone: over the socket when we have one,
// else with a cancel push.
func (c *callRun) cancelRinging(reason string) {
	if c.sess.Active() != nil {
		c.send(media.Msg{Type: media.TypeRingCancel, Reason: reason})
		return
	}
	if c.helloAt.IsZero() && c.pushAt.IsZero() {
		return
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), 10*time.Second)
	defer cancel()
	if err := c.e.d.Pusher.Push(pctx, c.target(), push.Payload{V: 1, Type: "cancel", CallID: c.id}); err != nil {
		c.log.Warn("cancel push failed", "err", err)
	}
}

// waitGap waits between attempts. A late answer from the previous attempt is
// hung up (plan §5.1: answers after the grace period are not accepted).
func (c *callRun) waitGap(until time.Time) string {
	t := time.NewTimer(time.Until(until))
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return model.EndError
		case <-t.C:
			return ""
		case cmd := <-c.cmds:
			if cmd.kind == cmdHangup {
				cmd.reply <- cmdReply{}
				return model.EndHangupCaller
			}
			cmd.reply <- cmdReply{err: apiErr(409, "call_not_waiting", "the call is between ring attempts")}
		case in := <-c.sess.Inbound():
			if in.Msg != nil && (in.Msg.Type == media.TypeAnswered || in.Msg.Type == media.TypeHello) {
				_ = in.Conn.SendJSON(context.WithoutCancel(c.ctx), media.Msg{Type: media.TypeHangup, Reason: model.EndMissed})
			}
		}
	}
}

func (c *callRun) escalate() {
	c.setStatus(model.StatusEscalating)
	if c.alarmAt != 0 {
		c.emit(model.EvEscalated, map[string]any{"channel": "alarmkit", "alarm_at": c.alarmAt})
	}
	msg := c.req.Say.Text
	for _, esc := range c.e.d.Escalators {
		title := c.e.cfg.Messages.BarkTitle
		body := strings.NewReplacer("{caller}", c.req.CallerName, "{message}", msg).Replace(c.e.cfg.Messages.BarkBody)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), 15*time.Second)
		err := esc.Send(ctx, title, body)
		cancel()
		fields := map[string]any{"channel": esc.Name()}
		if err != nil {
			c.log.Warn("escalation failed", "channel", esc.Name(), "err", err)
			fields["error"] = err.Error()
		}
		c.emit(model.EvEscalated, fields)
	}
}

// ---- answered ----

func (c *callRun) active() {
	c.setStatus(model.StatusActive)
	first := model.Turn{Say: c.req.Say, Listen: c.req.Listen}

	switch c.req.Mode {
	case model.ModeAnnounce:
		c.announce(first)
	case model.ModeVoice, model.ModeText:
		res, err := c.turn(1, first, true)
		if c.afterTurnError(err) {
			return
		}
		c.publishResult(1, res, model.StatusEnded)
		c.goodbyeAndEnd(model.EndCompleted)
	case model.ModeConverse:
		c.converse(first)
	}
}

func (c *callRun) announce(first model.Turn) {
	if !c.req.Ack {
		res, err := c.turn(1, first, true)
		if c.afterTurnError(err) {
			return
		}
		c.publishResult(1, res, model.StatusEnded)
		c.goodbyeAndEnd(model.EndCompleted)
		return
	}
	var res model.TurnResult
	var err error
	confirmed := false
	for i := 0; i <= *c.req.Repeat; i++ {
		res, err = c.turn(1, first, i == 0)
		if c.afterTurnError(err) {
			return
		}
		if res.Kind == model.KindSpeech || (res.Kind == model.KindDTMF && res.DTMF != nil && strings.Contains(*res.DTMF, "1")) {
			confirmed = true
			break
		}
	}
	if confirmed {
		c.send(media.Msg{Type: media.TypeEarcon, Name: media.EarconDone})
		if t := c.e.cfg.Messages.AckConfirmed; t != "" {
			_ = c.sayOnly(&model.Say{Text: t})
		} else if err := c.pause(600 * time.Millisecond); err != nil {
			c.publishResult(1, res, model.StatusEnded)
			c.finish(model.EndHangupUser)
			return
		}
	} else if t := c.e.cfg.Messages.Unconfirmed; t != "" {
		_ = c.sayOnly(&model.Say{Text: t})
	}
	c.publishResult(1, res, model.StatusEnded)
	c.goodbyeAndEnd(model.EndCompleted)
}

func (c *callRun) converse(first model.Turn) {
	idx := 1
	res, err := c.turn(idx, first, true)
	if c.afterTurnError(err) {
		return
	}
	for {
		// Status first: callers woken by turn.result read the status right away.
		c.setStatus(model.StatusWaitingCaller)
		c.publishResult(idx, res, model.StatusWaitingCaller)
		c.emit(model.EvWaitingCaller, map[string]any{"turn": idx})
		if !c.looping {
			c.send(media.Msg{Type: media.TypeEarcon, Name: media.EarconProcessing, Loop: true})
		}
		next, reason := c.waitCaller()
		if reason != "" {
			c.finish(reason)
			return
		}
		if next == nil { // caller hung up (said its line already)
			return
		}
		idx++
		next.reply <- cmdReply{turn: idx}
		res, err = c.turn(idx, next.turn, true)
		if c.afterTurnError(err) {
			return
		}
	}
}

// waitCaller waits in waiting_caller for the next turn. It returns the turn
// command, or an end reason, or (nil, "") when it already ended the call.
func (c *callRun) waitCaller() (*command, string) {
	t := time.NewTimer(c.secs(c.req.CallerTimeoutS))
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return nil, model.EndError
		case <-t.C:
			if msg := c.e.cfg.Converse.TimeoutMessage; msg != "" {
				_ = c.sayOnly(&model.Say{Text: msg})
			}
			return nil, model.EndCallerTimeout
		case cmd := <-c.cmds:
			if cmd.kind == cmdTurn {
				return cmd, ""
			}
			if cmd.say != nil {
				_ = c.sayOnly(cmd.say)
			}
			c.finish(model.EndHangupCaller)
			cmd.reply <- cmdReply{}
			return nil, ""
		case in := <-c.sess.Inbound():
			switch err := c.common(in); {
			case errors.Is(err, errUserHangup):
				return nil, model.EndHangupUser
			case errors.Is(err, errDisconnected):
				if !c.waitReconnect() {
					return nil, model.EndError
				}
			}
		}
	}
}

// afterTurnError ends the call for an aborted turn. It returns true when the
// call is over.
func (c *callRun) afterTurnError(err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, errUserHangup):
		c.publishResult(c.lastTurn, model.TurnResult{Kind: model.KindHangup}, model.StatusEnded)
		c.finish(model.EndHangupUser)
	case errors.Is(err, errCallerHangup):
		cmd := c.callerHangup
		if cmd != nil && cmd.say != nil {
			_ = c.sayOnly(cmd.say)
		}
		c.finish(model.EndHangupCaller)
		if cmd != nil {
			cmd.reply <- cmdReply{}
		}
	case errors.Is(err, errShutdown):
		c.finish(model.EndError)
	default:
		c.log.Error("turn failed", "err", err)
		if msg := c.e.cfg.Messages.ServerError; msg != "" && c.sess.Active() != nil {
			_ = c.sayOnly(&model.Say{Text: msg})
		}
		c.finish(model.EndError)
	}
	return true
}

func (c *callRun) publishResult(idx int, res model.TurnResult, callState string) {
	if idx == 0 {
		return
	}
	c.emit(model.EvResult, map[string]any{
		"turn": idx, "result": res, "call_state": callState,
	})
}

func (c *callRun) goodbyeAndEnd(reason string) {
	if c.req.Goodbye != nil {
		_ = c.sayOnly(c.req.Goodbye)
	}
	c.finish(reason)
}

// pause waits a little while still answering commands. It returns
// errUserHangup when the user hangs up meanwhile.
func (c *callRun) pause(d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			return nil
		case <-c.ctx.Done():
			return errShutdown
		case in := <-c.sess.Inbound():
			if err := c.common(in); errors.Is(err, errUserHangup) || errors.Is(err, errDisconnected) {
				return errUserHangup
			}
		case cmd := <-c.cmds:
			c.queueCmd(cmd)
		}
	}
}

// finish ends the call exactly once.
func (c *callRun) finish(reason string) {
	if c.ended {
		return
	}
	c.ended = true
	if c.answered && c.sess.Active() != nil {
		c.send(media.Msg{Type: media.TypeHangup, Reason: reason})
	}
	now := time.Now()
	c.rec.EndReason = reason
	c.rec.EndedAt = &now
	c.setStatus(model.StatusEnded)
	c.emit(model.EvEnded, map[string]any{"end_reason": reason})
	c.e.d.Metrics.Calls.WithLabelValues(c.req.Mode, c.req.Priority, reason).Inc()
	c.e.release(c)
	// Let the hangup frame reach the phone before the sockets close.
	go func() {
		time.Sleep(2 * time.Second)
		c.e.d.Hub.Close(c.id, "call ended")
	}()
	// Answer anything still queued.
	for {
		select {
		case cmd := <-c.cmds:
			cmd.reply <- cmdReply{err: apiErr(409, "call_ended", "call %s has ended", c.id)}
		default:
			return
		}
	}
}

// queueCmd handles a command that arrives mid-turn.
func (c *callRun) queueCmd(cmd *command) {
	if cmd.kind == cmdHangup {
		if c.callerHangup == nil {
			c.callerHangup = cmd
		} else {
			cmd.reply <- cmdReply{}
		}
		return
	}
	cmd.reply <- cmdReply{err: apiErr(409, "call_not_waiting", "a turn is still running")}
}

// common handles inbound events every active phase reacts to the same way.
// It returns errUserHangup, errDisconnected, errReconnected or nil.
func (c *callRun) common(in media.Inbound) error {
	if in.Closed {
		if in.Conn.ID() == c.activeConn {
			c.activeConn = 0
			return errDisconnected
		}
		return nil
	}
	if in.Msg == nil {
		return nil
	}
	m := in.Msg
	switch m.Type {
	case media.TypeHello:
		if m.Attempt != c.attempt {
			_ = in.Conn.SendJSON(context.WithoutCancel(c.ctx), media.Msg{Type: media.TypeHangup, Reason: "stale_attempt"})
			return nil
		}
		if in.Conn.ID() == c.activeConn {
			return nil
		}
		c.log.Info("phone reconnected", "conn", in.Conn.ID())
		c.sess.SetActive(in.Conn)
		c.activeConn = in.Conn.ID()
		c.looping = false
		return errReconnected
	case media.TypeEnded, media.TypeDeclined:
		if in.Conn.ID() == c.activeConn {
			return errUserHangup
		}
	case media.TypeMuted:
		c.log.Info("mute", "on", m.On != nil && *m.On)
	}
	return nil
}

// waitReconnect gives the phone ReconnectWaitS to come back.
func (c *callRun) waitReconnect() bool {
	c.log.Warn("phone socket lost, waiting for reconnect")
	t := time.NewTimer(c.e.t.ReconnectWait)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return false
		case <-t.C:
			c.log.Warn("phone did not reconnect")
			return false
		case cmd := <-c.cmds:
			c.queueCmd(cmd)
		case in := <-c.sess.Inbound():
			if err := c.common(in); errors.Is(err, errReconnected) {
				return true
			} else if errors.Is(err, errUserHangup) {
				return false
			}
		}
	}
}

// ---- turn persistence ----

func (c *callRun) insertTurn(idx int, t model.Turn) string {
	id := ids.New(ids.Turn)
	rec := &store.Turn{ID: id, CallID: c.id, Idx: idx, StartedAt: time.Now()}
	if t.Say != nil {
		say := *t.Say
		if len(say.AudioBase64) > 64 {
			say.AudioBase64 = fmt.Sprintf("<%d base64 chars>", len(say.AudioBase64))
		}
		b, _ := json.Marshal(say)
		rec.SayJSON = string(b)
	}
	if t.Listen != nil {
		b, _ := json.Marshal(t.Listen)
		rec.ListenJSON = string(b)
	}
	if err := c.e.d.Store.InsertTurn(context.WithoutCancel(c.ctx), rec); err != nil {
		c.log.Error("insert turn", "err", err)
	}
	return id
}

func (c *callRun) finishTurn(id string, res model.TurnResult) {
	b, _ := json.Marshal(res)
	if err := c.e.d.Store.FinishTurn(context.WithoutCancel(c.ctx), id, string(b), time.Now()); err != nil {
		c.log.Error("finish turn", "err", err)
	}
}
