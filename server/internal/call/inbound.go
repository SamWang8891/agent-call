package call

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/agentlink"
	"github.com/SamWang8891/agent-call/server/internal/auth"
	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/ids"
	"github.com/SamWang8891/agent-call/server/internal/media"
	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/store"
)

// Agents lists the agents the user can call.
func (e *Engine) Agents() []config.Agent {
	out := make([]config.Agent, 0, len(e.cfg.Agents))
	for _, a := range e.cfg.Agents {
		if full, ok := e.cfg.Agent(a.ID); ok {
			out = append(out, full)
		}
	}
	return out
}

// StartDial creates an inbound session: the user called an agent from the
// phone. The phone connects to the returned ws_url itself.
func (e *Engine) StartDial(ctx context.Context, deviceID, agentRef string) (*model.DialResponse, error) {
	a, ok := e.cfg.Agent(agentRef)
	if !ok {
		return nil, apiErr(404, "agent_not_found", "no agent %q", agentRef)
	}
	reqJSON, _ := json.Marshal(map[string]any{"agent": a.ID})
	r, err := e.startPhoneSession(ctx, deviceID, model.ModeInbound, a.Name, string(reqJSON))
	if err != nil {
		return nil, err
	}
	r.agent = &a
	return &model.DialResponse{CallID: r.id, WSURL: e.wsURL(r.id), CallToken: r.token, Agent: a.Name}, r.start()
}

// startPhoneSession reserves the device and creates the call row and media
// session for a session the phone starts (callback, dial). The caller sets
// run fields and then calls start.
func (e *Engine) startPhoneSession(ctx context.Context, deviceID, mode, callerName, reqJSON string) (*callRun, error) {
	dev, err := e.d.Store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, apiErr(404, "device_not_found", "device %s not found", deviceID)
	}
	if len(e.cfg.ServerSecret) == 0 {
		return nil, apiErr(500, "internal", "server secret is not configured")
	}
	callID := ids.New(ids.Call)
	e.mu.Lock()
	if busy, ok := e.byDevice[dev.ID]; ok {
		e.mu.Unlock()
		return nil, apiErr(409, "device_busy", "device %s already has call %s", dev.Name, busy)
	}
	e.byDevice[dev.ID] = callID
	e.mu.Unlock()

	now := time.Now()
	req := model.CallRequest{Mode: mode, Priority: model.PriorityNormal, CallerName: callerName}
	r := newRun(e, callID, dev, mode, req)
	r.rec = &store.Call{
		ID: callID, DeviceID: dev.ID, APIKeyName: mode, CallerName: callerName, Mode: mode,
		Priority: model.PriorityNormal, Status: model.StatusCreated, RequestJSON: reqJSON, CreatedAt: now,
	}
	if err := e.d.Store.InsertCall(ctx, r.rec); err != nil {
		e.mu.Lock()
		delete(e.byDevice, dev.ID)
		e.mu.Unlock()
		return nil, apiErr(500, "internal", "store call: %v", err)
	}
	r.token = auth.MakeCallToken(e.cfg.ServerSecret, callID, dev.ID, now.Add(2*time.Hour))
	r.sess = e.d.Hub.Open(callID)
	return r, nil
}

// start registers the run and starts its goroutine.
func (r *callRun) start() error {
	e := r.e
	e.mu.Lock()
	e.calls[r.id] = r
	e.mu.Unlock()
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		r.run(0)
	}()
	return nil
}

func newAgentLink(a *config.Agent) agentlink.Agent {
	if a.Kind == "webhook" {
		return &agentlink.Webhook{URL: a.URL, APIKey: a.ResolvedAPIKey()}
	}
	return &agentlink.OpenAIChat{BaseURL: a.BaseURL, APIKey: a.ResolvedAPIKey(), Model: a.Model, SystemPrompt: a.SystemPrompt}
}

// runInbound is the conversation with an agent: greet, then listen → ask
// the agent → speak its answer, until someone ends it.
func (c *callRun) runInbound() {
	c.attempt = 1
	c.rec.Attempt = 1
	if reason := c.awaitCallbackConnect(); reason != "" {
		c.finish(reason)
		return
	}
	c.onAnswered()
	c.setStatus(model.StatusActive)

	a := c.agent
	d := c.e.cfg.AgentDefaults
	link := newAgentLink(a)
	fillName := func(s string) string { return strings.ReplaceAll(s, "{name}", a.Name) }
	listen := &model.Listen{Return: []string{"text"}, SilenceMs: a.SilenceMs, MaxSeconds: 60, Reprompt: json.RawMessage("null")}
	c.e.fillListen(listen)
	deadline := time.Now().Add(time.Duration(a.MaxCallMinutes) * time.Minute)

	// over handles an aborted step; true = the call is over.
	over := func(err error) bool {
		switch {
		case err == nil, isTTS(err), errors.Is(err, errReconnected):
			return false
		case errors.Is(err, errDisconnected):
			if c.waitReconnect() {
				return false
			}
			c.finish(model.EndError)
			return true
		}
		c.afterTurnError(err)
		return true
	}

	spoken := a.Greeting
	if over(c.speak(a, spoken)) {
		return
	}
	var history []agentlink.Message
	silent := 0
	for idx := 1; ; idx++ {
		if time.Now().After(deadline) {
			_ = c.speak(a, a.Farewell)
			c.finish(model.EndCompleted)
			return
		}
		c.lastTurn = idx
		c.curTurnID = c.insertTurn(idx, model.Turn{Say: &model.Say{Text: spoken}, Listen: listen})
		lr, err := c.listen(idx, listen)
		if over(err) {
			return
		}
		res := c.process(lr, listen)
		c.finishTurn(c.curTurnID, res)
		c.publishResult(idx, res, model.StatusProcessing)

		if res.Kind != model.KindSpeech || res.Text == nil || strings.TrimSpace(*res.Text) == "" {
			silent++
			if silent >= 2 {
				_ = c.speak(a, a.Farewell)
				c.finish(model.EndCompleted)
				return
			}
			spoken = fillName(d.NoSpeech)
			if over(c.speak(a, spoken)) {
				return
			}
			continue
		}
		silent = 0
		text := strings.TrimSpace(*res.Text)
		if isGoodbye(text, a.GoodbyePhrases) {
			_ = c.speak(a, a.Farewell)
			c.finish(model.EndHangupUser)
			return
		}
		reply, hangup, err := c.askAgent(link, a, idx, history, text)
		if over(err) {
			return
		}
		if reply == "" {
			spoken = fillName(d.TimeoutMessage)
			if over(c.speak(a, spoken)) {
				return
			}
			continue
		}
		history = append(history, agentlink.Message{Role: "user", Content: text}, agentlink.Message{Role: "assistant", Content: reply})
		spoken = reply
		if hangup {
			c.finish(model.EndCompleted)
			return
		}
	}
}

// speak plays one text with the agent's voice.
func (c *callRun) speak(a *config.Agent, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	c.setStatus(model.StatusPlaying)
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	return c.play(c.renderStream(ctx, &model.Say{Text: text, TTS: a.TTS, Voice: a.Voice}), true)
}

// askAgent sends the user's words to the agent and speaks the answer while it
// streams in. It returns the spoken answer ("" when the agent failed or timed
// out; the timeout message is then up to the caller) and whether the agent
// asked to hang up.
func (c *callRun) askAgent(link agentlink.Agent, a *config.Agent, idx int, history []agentlink.Message, text string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(c.ctx, time.Duration(a.TimeoutS)*time.Second)
	defer cancel()
	pieces, errc := link.Reply(ctx, agentlink.Request{CallID: c.id, Turn: idx, History: history, Text: text})
	sents := agentlink.Sentences(ctx, pieces)
	hangup := false
	clean := func(s string) string {
		if strings.Contains(s, agentlink.HangupMarker) {
			hangup = true
			s = strings.TrimSpace(strings.ReplaceAll(s, agentlink.HangupMarker, ""))
		}
		return s
	}

	// Wait for the first sentence; the processing sound is already looping.
	thinking := time.NewTimer(time.Duration(a.ThinkingAfterS) * time.Second)
	defer thinking.Stop()
	var first string
	for first == "" {
		select {
		case s, ok := <-sents:
			if !ok {
				select {
				case err := <-errc:
					c.log.Warn("agent failed", "agent", a.ID, "err", err)
				default:
					if ctx.Err() != nil {
						c.log.Warn("agent timed out", "agent", a.ID)
					}
				}
				return "", hangup, nil
			}
			first = clean(s)
			if first == "" && hangup {
				return "", true, nil
			}
		case <-thinking.C:
			if a.Thinking != "" {
				if err := c.speak(a, a.Thinking); err != nil && !isTTS(err) {
					return "", false, err
				}
				c.send(media.Msg{Type: media.TypeEarcon, Name: media.EarconProcessing, Loop: true})
			}
		case in := <-c.sess.Inbound():
			if err := c.common(in); err != nil {
				return "", false, err
			}
		case cmd := <-c.cmds:
			c.queueCmd(cmd)
			if c.callerHangup != nil {
				return "", false, errCallerHangup
			}
		case <-c.ctx.Done():
			return "", false, errShutdown
		}
	}

	// Speak the first sentence now and the rest as they arrive.
	synth, name, err := c.synth(a.TTS)
	if err != nil {
		return "", hangup, &ttsError{err: err}
	}
	chunks := make(chan chunk, 4)
	spokenc := make(chan []string, 1)
	go func() {
		defer close(chunks)
		var spoken []string
		say := func(s string) bool {
			if s == "" {
				return true
			}
			t0 := time.Now()
			pcm, err := synth.Synthesize(ctx, s, a.Voice)
			c.e.d.Metrics.TTSSecs.WithLabelValues(name).Observe(time.Since(t0).Seconds())
			if err != nil {
				select {
				case chunks <- chunk{err: err}:
				case <-ctx.Done():
				}
				return false
			}
			spoken = append(spoken, s)
			select {
			case chunks <- chunk{pcm: pcm}:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if say(first) {
			for s := range sents {
				if !say(clean(s)) {
					break
				}
			}
		}
		spokenc <- spoken
	}()
	c.setStatus(model.StatusPlaying)
	perr := c.play(chunks, true)
	cancel() // stop the agent stream and synthesis if playback ended early
	spoken := <-spokenc
	if perr != nil && !isTTS(perr) {
		return strings.Join(spoken, ""), hangup, perr
	}
	return strings.Join(spoken, ""), hangup, nil
}

// isGoodbye reports whether a short utterance is a goodbye.
func isGoodbye(text string, phrases []string) bool {
	t := strings.ToLower(strings.TrimRight(strings.TrimSpace(text), "。！!.~～ "))
	if len([]rune(t)) > 10 {
		return false
	}
	for _, p := range phrases {
		if p != "" && strings.Contains(t, strings.ToLower(p)) {
			return true
		}
	}
	return false
}
