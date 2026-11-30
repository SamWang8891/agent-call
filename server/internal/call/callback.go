package call

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/auth"
	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/ids"
	"github.com/SamWang8891/agent-call/server/internal/media"
	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/store"
)

// StartCallback creates a callback session: the user called back, so play
// the missed calls they have not heard yet. The phone connects to the
// returned ws_url itself (no push, no ringing).
func (e *Engine) StartCallback(ctx context.Context, deviceID string) (*model.CallbackResponse, error) {
	dev, err := e.d.Store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, apiErr(404, "device_not_found", "device %s not found", deviceID)
	}
	if len(e.cfg.ServerSecret) == 0 {
		return nil, apiErr(500, "internal", "server secret is not configured")
	}
	cb := e.cfg.Callback
	now := time.Now()
	missed, err := e.d.Store.MissedForCallback(ctx, dev.ID, now.Add(-time.Duration(cb.WindowHours)*time.Hour), cb.MaxCalls)
	if err != nil {
		return nil, apiErr(500, "internal", "%v", err)
	}

	callID := ids.New(ids.Call)
	e.mu.Lock()
	if busy, ok := e.byDevice[dev.ID]; ok {
		e.mu.Unlock()
		return nil, apiErr(409, "device_busy", "device %s already has call %s", dev.Name, busy)
	}
	e.byDevice[dev.ID] = callID
	e.mu.Unlock()

	of := make([]string, len(missed))
	for i, m := range missed {
		of[i] = m.ID
	}
	reqJSON, _ := json.Marshal(map[string]any{"callback_of": of})
	req := model.CallRequest{Mode: model.ModeCallback, Priority: model.PriorityNormal, CallerName: "callback"}
	r := newRun(e, callID, dev, "callback", req)
	r.callback = missed
	r.rec = &store.Call{
		ID: callID, DeviceID: dev.ID, APIKeyName: "callback", CallerName: "callback", Mode: model.ModeCallback,
		Priority: model.PriorityNormal, Status: model.StatusCreated, RequestJSON: string(reqJSON), CreatedAt: now,
	}
	if err := e.d.Store.InsertCall(ctx, r.rec); err != nil {
		e.mu.Lock()
		delete(e.byDevice, dev.ID)
		e.mu.Unlock()
		return nil, apiErr(500, "internal", "store call: %v", err)
	}
	r.sess = e.d.Hub.Open(callID)
	e.mu.Lock()
	e.calls[callID] = r
	e.mu.Unlock()
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		r.run(0)
	}()
	return &model.CallbackResponse{
		CallID:    callID,
		WSURL:     e.wsURL(callID),
		CallToken: auth.MakeCallToken(e.cfg.ServerSecret, callID, dev.ID, now.Add(2*time.Hour)),
		Missed:    len(missed),
	}, nil
}

func (e *Engine) wsURL(callID string) string {
	base := strings.TrimRight(e.cfg.PublicBaseURL, "/")
	base = strings.Replace(strings.Replace(base, "https://", "wss://", 1), "http://", "ws://", 1)
	return base + "/v1/media/" + callID
}

// callbackConnectWait is how long a callback session waits for the phone.
const callbackConnectWait = 20 * time.Second

func (c *callRun) runCallback() {
	c.attempt = 1
	c.rec.Attempt = 1
	switch reason := c.awaitCallbackConnect(); reason {
	case "":
	default:
		c.finish(reason)
		return
	}
	c.onAnswered()
	c.setStatus(model.StatusActive)
	cb := c.e.cfg.Callback

	if len(c.callback) == 0 {
		if cb.None != "" {
			_ = c.sayOnly(&model.Say{Text: cb.None})
		}
		c.finish(model.EndCompleted)
		return
	}
	for i, m := range c.callback {
		var orig model.CallRequest
		if err := json.Unmarshal([]byte(m.RequestJSON), &orig); err != nil || orig.Say == nil {
			c.log.Warn("missed call has no usable request, skipping", "missed_call_id", m.ID, "err", err)
			continue
		}
		tpl := cb.Intro
		if orig.CallbackIntro != "" {
			tpl = orig.CallbackIntro
		}
		intro := RenderCallbackText(tpl, cb, m.CallerName, m.CreatedAt, time.Now())
		say := orig.Say
		if intro != "" {
			if say.Text != "" {
				// One clip: no gap between the intro and the message.
				joined := *say
				joined.Text = intro + say.Text
				say = &joined
			} else if err := c.sayOnly(&model.Say{Text: intro}); err != nil && !isTTS(err) {
				c.afterTurnError(err)
				return
			}
		}
		listen := orig.Listen
		res, err := c.turn(i+1, model.Turn{Say: say, Listen: listen}, true)
		if c.afterTurnError(err) {
			return
		}
		c.deliverCallback(m, orig, res, listen != nil)
	}
	if cb.Outro != "" {
		_ = c.sayOnly(&model.Say{Text: cb.Outro})
	}
	c.finish(model.EndCompleted)
}

// awaitCallbackConnect waits for the phone's hello (and its answered, at most
// 5 s after the hello). It returns an end reason when the session fails.
func (c *callRun) awaitCallbackConnect() string {
	deadline := time.NewTimer(callbackConnectWait)
	defer deadline.Stop()
	var answerWait <-chan time.Time
	for {
		select {
		case <-c.ctx.Done():
			return model.EndError
		case <-deadline.C:
			c.log.Warn("phone never connected to the callback session")
			return model.EndError
		case <-answerWait:
			return "" // connected, no answered: play anyway
		case cmd := <-c.cmds:
			if cmd.kind == cmdHangup {
				cmd.reply <- cmdReply{}
				return model.EndHangupCaller
			}
			cmd.reply <- cmdReply{err: apiErr(409, "call_not_waiting", "callback sessions take no turns")}
		case in := <-c.sess.Inbound():
			if in.Msg == nil {
				if in.Closed && in.Conn.ID() == c.activeConn {
					c.activeConn = 0
				}
				continue
			}
			switch in.Msg.Type {
			case media.TypeHello:
				c.sess.SetActive(in.Conn)
				c.activeConn = in.Conn.ID()
				if c.helloAt.IsZero() {
					c.helloAt = time.Now()
					answerWait = time.After(5 * time.Second)
				}
			case media.TypeAnswered:
				if in.Conn.ID() == c.activeConn {
					return ""
				}
			case media.TypeEnded, media.TypeDeclined:
				if in.Conn.ID() == c.activeConn {
					return model.EndHangupUser
				}
			}
		}
	}
}

// deliverCallback marks a missed call as heard and tells its caller.
func (c *callRun) deliverCallback(m *store.Call, orig model.CallRequest, res model.TurnResult, listened bool) {
	now := time.Now()
	var resJSON string
	var result any
	if listened {
		b, _ := json.Marshal(res)
		resJSON, result = string(b), res
	}
	if err := c.e.d.Store.MarkCalledBack(context.WithoutCancel(c.ctx), m.ID, now, resJSON); err != nil {
		c.log.Error("mark called back", "missed_call_id", m.ID, "err", err)
	}
	var meta map[string]any
	if m.MetadataJSON != "" {
		_ = json.Unmarshal([]byte(m.MetadataJSON), &meta)
	}
	c.e.d.Bus.PublishWithWebhook(c.ctx, model.Event{
		Event: model.EvCallback, CallID: m.ID, Attempt: m.Attempt, Metadata: meta,
		Fields: map[string]any{"callback_call_id": c.id, "played_at": now.UTC().Format(time.RFC3339), "result": result},
	}, orig.Webhook)
}

// RenderCallbackText fills a callback template for a call made at `at`.
// Placeholders: {caller} {when} {month} {day} {weekday} {period} {time}
// {h12} {h24} {hh} {m} {mm} {hhmm} {ago}.
func RenderCallbackText(tpl string, cb config.Callback, caller string, at, now time.Time) string {
	if tpl == "" {
		return ""
	}
	loc := time.Local
	if cb.Timezone != "" {
		if l, err := time.LoadLocation(cb.Timezone); err == nil {
			loc = l
		}
	}
	t, n := at.In(loc), now.In(loc)
	h24 := t.Hour()
	h12 := h24 % 12
	if h12 == 0 {
		h12 = 12
	}
	weekday := ""
	if len(cb.Weekdays) == 7 {
		weekday = cb.Weekdays[t.Weekday()]
	}
	vals := map[string]string{
		"caller":  caller,
		"month":   strconv.Itoa(int(t.Month())),
		"day":     strconv.Itoa(t.Day()),
		"weekday": weekday,
		"period":  periodName(cb.Periods, t),
		"h12":     strconv.Itoa(h12),
		"h24":     strconv.Itoa(h24),
		"hh":      fmt.Sprintf("%02d", h24),
		"m":       strconv.Itoa(t.Minute()),
		"mm":      fmt.Sprintf("%02d", t.Minute()),
		"hhmm":    t.Format("15:04"),
		"ago":     ago(n.Sub(t)),
	}
	timeTpl := cb.Time
	if t.Minute() == 0 && cb.TimeOnHour != "" {
		timeTpl = cb.TimeOnHour
	}
	vals["time"] = fill(timeTpl, vals)
	when := cb.WhenOlder
	switch daysBetween(t, n) {
	case 0:
		when = cb.WhenToday
	case 1:
		when = cb.WhenYesterday
	}
	vals["when"] = fill(when, vals)
	return fill(tpl, vals)
}

func fill(tpl string, vals map[string]string) string {
	pairs := make([]string, 0, 2*len(vals))
	for k, v := range vals {
		pairs = append(pairs, "{"+k+"}", v)
	}
	return strings.NewReplacer(pairs...).Replace(tpl)
}

func periodName(ps []config.Period, t time.Time) string {
	m := t.Hour()*60 + t.Minute()
	name := ""
	for _, p := range ps {
		if pm, ok := minutes(p.From); ok && m >= pm {
			name = p.Name
		}
	}
	return name
}

// daysBetween counts calendar days from a to b in a's location.
func daysBetween(a, b time.Time) int {
	ay, am, ad := a.Date()
	by, bm, bd := b.In(a.Location()).Date()
	da := time.Date(ay, am, ad, 12, 0, 0, 0, time.UTC)
	db := time.Date(by, bm, bd, 12, 0, 0, 0, time.UTC)
	return int(db.Sub(da).Hours() / 24)
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "剛剛"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + " 分鐘前"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " 小時前"
	}
	return strconv.Itoa(int(d.Hours()/24)) + " 天前"
}
